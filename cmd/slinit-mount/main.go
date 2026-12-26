// slinit-mount — autofs lazy mount daemon for slinit.
// Sets up autofs mount points so that filesystems are mounted on-demand
// when accessed, and optionally unmounted after an idle timeout.
//
// Usage:
//
//	slinit-mount [options]
//	slinit-mount -d /etc/slinit.d/mount.d --foreground
package main

import (
	"fmt"
	"log"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/autofs"
	"golang.org/x/sys/unix"
)

const (
	defaultSystemMountDir = "/etc/slinit.d/mount.d"
	defaultExpireInterval = 60 // seconds between expiry sweeps
)

type daemonConfig struct {
	mountDirs      []string
	foreground     bool
	verbose        bool
	expireInterval int    // seconds
	socketPath     string // -p override of the control socket
}

type mountInfo struct {
	am   *autofs.AutofsMount
	unit *autofs.MountUnit
}

// daemon is the state owned by the main event loop. Only the waiter
// goroutines of deferred units run elsewhere, and they touch nothing but
// ready (under readyMu) and readyFD.
type daemon struct {
	cfg          *daemonConfig
	logger       *log.Logger
	epfd         int
	fdMap        map[int]*mountInfo // pipe fd → mount info
	activeMounts []*autofs.AutofsMount
	pending      map[string]*pendingUnit // key → unit waiting for after:
	readyMu      sync.Mutex
	ready        []*pendingUnit // units whose after: services all started
	readyFD      int            // eventfd that wakes the loop for ready; -1 if none
	dial         dialFunc
	retry        time.Duration
	expire       func(*autofs.AutofsMount) (int, error)               // ExpireMulti; a field for tests
	abandon      func(*autofs.AutofsMount)                            // Abandon; a field for tests
	setup        func(*autofs.MountUnit) (*autofs.AutofsMount, error) // Setup; a field for tests
	closeMount   func(*autofs.AutofsMount) error                      // Close; a field for tests
	sweeping     sync.Map                                             // *autofs.AutofsMount being swept
}

// startExpirySweep runs one expiry sweep over the active mounts in its
// own goroutine. AUTOFS_IOC_EXPIRE_MULTI does not return until the
// daemon has answered the EXPIRE packet it queues, and the event loop
// is what reads that packet: run on the loop, a sweep would wait on
// itself. One sweep at a time for each mount; a tick that finds one
// running leaves that mount out, and no other: with one sweep for them
// all, a hung umount(2) ended expiry everywhere. A mount closed under a
// running sweep is safe: Close goes
// catatonic first, which fails the kernel's wait, then waits for
// ExpireMulti to let go of the fd.
func (d *daemon) startExpirySweep() {
	for _, am := range d.activeMounts {
		if _, running := d.sweeping.LoadOrStore(am, true); running {
			continue
		}
		go func() {
			defer d.sweeping.Delete(am)
			expired, err := d.expire(am)
			if err != nil {
				d.logger.Printf("expire sweep on %s: %v", am.Mountpoint(), err)
			}
			if expired > 0 && d.cfg.verbose {
				d.logger.Printf("expired %d entries on %s", expired, am.Mountpoint())
			}
		}()
	}
}

// mountUnitKey returns the identity key for a mount unit (its Where path).
func mountUnitKey(mu *autofs.MountUnit) string {
	return mu.Where
}

// mountUnitChanged returns true if the unit config differs in a way that
// requires tearing down and re-establishing the autofs mount.
func mountUnitChanged(old, new *autofs.MountUnit) bool {
	return old.What != new.What ||
		old.Type != new.Type ||
		old.Options != new.Options ||
		old.Timeout != new.Timeout ||
		old.AutofsType != new.AutofsType ||
		old.DirMode != new.DirMode ||
		!slices.Equal(old.After, new.After)
}

// loadUnits reads the mount units, one for each mount point: of two
// files that name the same one the later is used, with a warning. It is
// the one that was on top while both were mounted, and a reload then told
// the two apart only by chance.
//
// A file that is no usable unit is named and skipped; bad is their number.
// If one of the units in use came from it, that is kept as it was: a slip in
// an edit, or a reload in the middle of one, is no reason to unmount.
func loadUnits(dirs []string, inUse []*autofs.MountUnit, logger *log.Logger) (units []*autofs.MountUnit, bad int, err error) {
	all, badUnits, err := autofs.LoadMountUnits(dirs)
	if err != nil {
		return nil, 0, err
	}
	for _, b := range badUnits {
		i := slices.IndexFunc(inUse, func(mu *autofs.MountUnit) bool { return mu.File == b.File })
		if i < 0 {
			logger.Printf("WARNING: %v; skipped", b.Err)
			continue
		}
		logger.Printf("WARNING: %v; %s stays as it was", b.Err, inUse[i].Where)
		if !slices.ContainsFunc(all, func(mu *autofs.MountUnit) bool { return mu.Where == inUse[i].Where }) {
			all = append(all, inUse[i])
		}
	}
	slices.SortStableFunc(all, func(a, b *autofs.MountUnit) int { return strings.Compare(a.Where, b.Where) })
	for _, mu := range all { // sorted by mount point
		if n := len(units); n > 0 && mountUnitKey(units[n-1]) == mountUnitKey(mu) {
			logger.Printf("WARNING: %s and %s are both for %s; using %s",
				units[n-1].Name, mu.Name, mu.Where, mu.Name)
			units[n-1] = mu
			continue
		}
		units = append(units, mu)
	}
	return units, len(badUnits), nil
}

// below reports whether path lies under the directory dir.
func below(path, dir string) bool {
	return strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/") && path != dir
}

// unitsToTakeDown returns the mount points of active that a change to the
// units in next takes down, the inner ones first: those gone or changed,
// and any below one that is taken down or set up, which would be
// unmounted along with it or hidden under it. next holds those that wait
// for their services too; what they cover later is not counted.
func unitsToTakeDown(active, next map[string]*autofs.MountUnit) []string {
	var touched []string
	for key, mu := range active {
		if nu := next[key]; nu == nil || mountUnitChanged(mu, nu) {
			touched = append(touched, key)
		}
	}
	for key, nu := range next {
		if active[key] == nil && len(nu.After) == 0 {
			touched = append(touched, key)
		}
	}
	var down []string
	for key := range active {
		if slices.ContainsFunc(touched, func(t string) bool { return t == key || below(key, t) }) {
			down = append(down, key)
		}
	}
	slices.Sort(down)
	slices.Reverse(down)
	return down
}

// takeDown closes the mount of the pipe fd and forgets it.
func (d *daemon) takeDown(fd int) {
	mi := d.fdMap[fd]
	d.logger.Printf("removing autofs mount: %s (%s)", mi.unit.Name, mi.unit.Where)
	unix.EpollCtl(d.epfd, unix.EPOLL_CTL_DEL, fd, nil)
	if err := d.closeMount(mi.am); err != nil {
		d.logger.Printf("close %s: %v", mi.unit.Where, err)
	}
	delete(d.fdMap, fd)
	d.activeMounts = slices.DeleteFunc(d.activeMounts, func(am *autofs.AutofsMount) bool { return am == mi.am })
}

// setupOver sets mu up with mount points below it set up already, as a
// unit that waited for its services may find: they would be hidden, so
// they are taken down and set up again on it.
func (d *daemon) setupOver(mu *autofs.MountUnit) {
	inner := make(map[string]int) // mount point → pipe fd
	for fd, mi := range d.fdMap {
		if below(mi.unit.Where, mu.Where) {
			inner[mi.unit.Where] = fd
		}
	}
	paths := slices.Sorted(maps.Keys(inner))
	units := make([]*autofs.MountUnit, len(paths))
	for i, p := range slices.Backward(paths) {
		units[i] = d.fdMap[inner[p]].unit
		d.takeDown(inner[p])
	}
	d.setupUnit(mu, "")
	for _, u := range units {
		d.setupUnit(u, "")
	}
}

// closeAll closes the mounts, one below another before it: the outer one
// takes what is below it along, and the inner one then failed to close.
func (d *daemon) closeAll() {
	byPath := slices.SortedFunc(maps.Values(d.fdMap), func(a, b *mountInfo) int {
		return strings.Compare(b.unit.Where, a.unit.Where)
	})
	for _, mi := range byPath {
		if err := d.closeMount(mi.am); err != nil {
			d.logger.Printf("close %s: %v", mi.unit.Where, err)
		}
	}
}

// addUnit sets mu up now, or defers it until its after: services are
// STARTED.
func (d *daemon) addUnit(mu *autofs.MountUnit, how string) {
	if len(mu.After) > 0 {
		d.deferUnit(mu)
		return
	}
	d.setupUnit(mu, how)
}

// setupUnit establishes the autofs mount for mu and registers its pipe
// with epoll. how is "" or a tag for the log line (e.g. "reload").
func (d *daemon) setupUnit(mu *autofs.MountUnit, how string) bool {
	prefix := ""
	if how != "" {
		prefix = how + ": "
	}
	am, err := d.setup(mu)
	if err != nil {
		d.logger.Printf("WARNING: %sfailed to set up autofs for %s (%s): %v",
			prefix, mu.Name, mu.Where, err)
		return false
	}
	fd := am.PipeFD()
	event := unix.EpollEvent{
		Events: unix.EPOLLIN,
		Fd:     int32(fd),
	}
	if err := unix.EpollCtl(d.epfd, unix.EPOLL_CTL_ADD, fd, &event); err != nil {
		d.logger.Printf("%sepoll_ctl add fd %d: %v", prefix, fd, err)
		am.Close()
		return false
	}
	d.fdMap[fd] = &mountInfo{am: am, unit: mu}
	d.activeMounts = append(d.activeMounts, am)
	if how != "" {
		d.logger.Printf("autofs mounted (%s): %s → %s (%s)", how, mu.Name, mu.Where, mu.Type)
	} else {
		d.logger.Printf("autofs mounted: %s → %s (%s)", mu.Name, mu.Where, mu.Type)
	}
	return true
}

// idle reports that nothing is mounted and nothing is waiting to be.
func (d *daemon) idle() bool {
	return len(d.fdMap) == 0 && len(d.pending) == 0
}

// reloadConfig re-reads mount unit files and reconciles the running state:
// - new units → setup autofs + register with epoll (or wait for after:)
// - removed units → tear down + deregister from epoll (or stop waiting)
// - changed units → tear down old + setup new
// - unchanged → keep as-is, set up or still waiting
func (d *daemon) reloadConfig() {
	logger := d.logger
	logger.Println("reloading mount unit configuration...")

	var inUse []*autofs.MountUnit
	for _, mi := range d.fdMap {
		inUse = append(inUse, mi.unit)
	}
	for _, pu := range d.pending {
		inUse = append(inUse, pu.unit)
	}
	newUnits, _, err := loadUnits(d.cfg.mountDirs, inUse, logger)
	if err != nil {
		logger.Printf("reload failed: load mount units: %v", err)
		return
	}

	// Index new units by Where path
	newByKey := make(map[string]*autofs.MountUnit, len(newUnits))
	for _, u := range newUnits {
		newByKey[mountUnitKey(u)] = u
	}

	// Units still waiting for after: are dropped if gone or changed.
	for key, pu := range d.pending {
		nu, exists := newByKey[key]
		if !exists || mountUnitChanged(pu.unit, nu) {
			logger.Printf("dropping pending mount unit: %s (%s)", pu.unit.Name, pu.unit.Where)
			d.cancelPending(key)
		}
	}

	// Index current mounts by Where path (fd → key mapping for removal)
	oldByKey := make(map[string]int) // key → pipe fd
	for fd, mi := range d.fdMap {
		oldByKey[mountUnitKey(mi.unit)] = fd
	}

	// A unit that stays may have moved to another file.
	for _, mu := range inUse {
		if nu := newByKey[mountUnitKey(mu)]; nu != nil {
			mu.File = nu.File
		}
	}

	// Phase 1: remove units that are gone or changed
	active := make(map[string]*autofs.MountUnit, len(oldByKey))
	for key, fd := range oldByKey {
		active[key] = d.fdMap[fd].unit
	}
	removed := 0
	for _, key := range unitsToTakeDown(active, newByKey) {
		d.takeDown(oldByKey[key])
		delete(oldByKey, key)
		removed++
	}

	// Phase 2: add new units and re-add changed units
	var added, deferred int
	for _, nu := range newUnits {
		key := mountUnitKey(nu)
		if _, stillActive := oldByKey[key]; stillActive {
			continue // unchanged, already running
		}
		if _, stillPending := d.pending[key]; stillPending {
			continue // unchanged, still waiting
		}
		if len(nu.After) > 0 {
			d.deferUnit(nu)
			deferred++
			continue
		}
		if d.setupUnit(nu, "reload") {
			added++
		}
	}

	logger.Printf("reload complete: %d removed/changed, %d added, %d deferred, %d total active, %d pending",
		removed, added, deferred, len(d.activeMounts), len(d.pending))
}

// readPacket reads the packet waiting on mi's pipe, fd; nil when there is
// none to handle. A pipe the kernel has closed stays readable, with
// nothing in it: kept, it had the loop read and log without end.
func (d *daemon) readPacket(fd int, mi *mountInfo, buf []byte) *autofs.V5Packet {
	n, err := unix.Read(fd, buf)
	if err == unix.EINTR || err == unix.EAGAIN {
		return nil
	}
	if err != nil || n == 0 {
		d.logger.Printf("%s (%s): the kernel no longer serves this mount point (read: %d, %v); reload to set it up again",
			mi.unit.Name, mi.unit.Where, n, err)
		unix.EpollCtl(d.epfd, unix.EPOLL_CTL_DEL, fd, nil)
		delete(d.fdMap, fd)
		d.activeMounts = slices.DeleteFunc(d.activeMounts, func(am *autofs.AutofsMount) bool { return am == mi.am })
		d.abandon(mi.am)
		return nil
	}
	if n < autofs.V5PacketSize {
		d.logger.Printf("short read from pipe fd %d: %d bytes", fd, n)
		return nil
	}
	pkt, err := autofs.ParseV5Packet(buf[:n])
	if err != nil {
		d.logger.Printf("parse packet: %v", err)
		return nil
	}
	return pkt
}

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-mount version %s\n", version)
		return
	}
	if err, ok := oneshot(os.Args[1:]); ok {
		if err != nil {
			fatal("%v", err)
		}
		return
	}
	var cfg daemonConfig
	var single *automountOptions // slinit-mount automount
	if len(os.Args) > 1 && os.Args[1] == "automount" {
		var err error
		if single, err = parseAutomount(os.Args[2:]); err == nil {
			err = single.claimMountPoint()
		}
		if err != nil {
			fatal("%v", err)
		}
		cfg.expireInterval = single.expire
	} else {
		cfg = parseArgs()
	}

	if len(cfg.mountDirs) == 0 {
		cfg.mountDirs = []string{defaultSystemMountDir}
	}

	// Set up logging
	logger := log.New(os.Stderr, "slinit-mount: ", log.LstdFlags)

	// Load mount units
	var units []*autofs.MountUnit
	bad := 0
	if single != nil {
		units = []*autofs.MountUnit{single.unit}
	} else {
		var err error
		if units, bad, err = loadUnits(cfg.mountDirs, nil, logger); err != nil {
			fatal("load mount units: %v", err)
		}
	}
	if len(units) == 0 && bad > 0 {
		fatal("none of the mount units can be used")
	}

	if len(units) == 0 {
		logger.Println("no mount units found, exiting")
		os.Exit(0)
	}

	logger.Printf("loaded %d mount unit(s)", len(units))

	// Create mount handler
	handler := autofs.NewMountHandler(logger)

	// Create epoll instance
	epfd, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		fatal("epoll_create1: %v", err)
	}
	defer unix.Close(epfd)

	// eventfd through which waiter goroutines wake the loop when a
	// deferred unit's after: services have all started
	readyFD, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		fatal("eventfd: %v", err)
	}
	defer unix.Close(readyFD)
	readyEvent := unix.EpollEvent{
		Events: unix.EPOLLIN,
		Fd:     int32(readyFD),
	}
	if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, readyFD, &readyEvent); err != nil {
		fatal("epoll_ctl add eventfd: %v", err)
	}

	d := &daemon{
		cfg:     &cfg,
		logger:  logger,
		epfd:    epfd,
		fdMap:   make(map[int]*mountInfo),
		pending: make(map[string]*pendingUnit),
		readyFD: readyFD,
		dial:    dialControl(resolveSocketPath(cfg.socketPath)),
		retry:   controlRetryInterval,
		expire:  (*autofs.AutofsMount).ExpireMulti,
		abandon: (*autofs.AutofsMount).Abandon,

		setup:      autofs.Setup,
		closeMount: (*autofs.AutofsMount).Close,
	}

	// Claimed before the first mount: a signal that ended the daemon
	// while it was setting them up left those already made behind, with
	// nobody to answer them. The loop acts on it.
	notifyCh := make(chan os.Signal, 4)
	signal.Notify(notifyCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

	// Set up autofs mounts (or start waiting) and register pipe fds
	for _, unit := range units {
		d.addUnit(unit, "")
	}

	if d.idle() {
		fatal("no autofs mounts could be established")
	}

	// Create timerfd for periodic expiry sweeps
	timerFD, err := unix.TimerfdCreate(unix.CLOCK_MONOTONIC, unix.TFD_CLOEXEC|unix.TFD_NONBLOCK)
	if err != nil {
		fatal("timerfd_create: %v", err)
	}
	defer unix.Close(timerFD)

	interval := cfg.expireInterval
	if interval <= 0 {
		interval = defaultExpireInterval
	}
	timerSpec := unix.ItimerSpec{
		Interval: unix.NsecToTimespec(int64(interval) * 1e9),
		Value:    unix.NsecToTimespec(int64(interval) * 1e9),
	}
	if err := unix.TimerfdSettime(timerFD, 0, &timerSpec, nil); err != nil {
		fatal("timerfd_settime: %v", err)
	}

	timerEvent := unix.EpollEvent{
		Events: unix.EPOLLIN,
		Fd:     int32(timerFD),
	}
	if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, timerFD, &timerEvent); err != nil {
		fatal("epoll_ctl add timerfd: %v", err)
	}

	// Signal handling. The loop sleeps in epoll_wait, and a signal does
	// not end that: Go's handler runs on whichever thread the kernel
	// picks, and only by chance the one waiting there. So each signal
	// also makes sigFD readable, which does wake the loop.
	sigFD, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		fatal("eventfd: %v", err)
	}
	defer unix.Close(sigFD)
	sigEvent := unix.EpollEvent{
		Events: unix.EPOLLIN,
		Fd:     int32(sigFD),
	}
	if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, sigFD, &sigEvent); err != nil {
		fatal("epoll_ctl add eventfd: %v", err)
	}
	sigCh := make(chan os.Signal, 2)
	go func() {
		one := []byte{1, 0, 0, 0, 0, 0, 0, 0}
		for sig := range notifyCh {
			sigCh <- sig // queued before the wake-up, so the loop finds it
			unix.Write(sigFD, one)
		}
	}()

	if single != nil {
		if err := single.ready(); err != nil {
			logger.Printf("tell slinit that the mount point is ready: %v", err)
		}
	}

	// Main event loop
	logger.Println("daemon ready, entering event loop")
	buf := make([]byte, autofs.V5PacketSize)
	const otherFDs = 4 // timer, ready, signal, and one to spare
	events := make([]unix.EpollEvent, len(d.fdMap)+otherFDs)

	running := true
	for running {
		n, err := unix.EpollWait(epfd, events, -1)
		if err != nil && err != unix.EINTR {
			fatal("epoll_wait: %v", err)
		}

		for i := 0; i < n; i++ {
			fd := int(events[i].Fd)

			if fd == timerFD {
				// Timer expired — drain timerfd and run expiry sweep
				var tbuf [8]byte
				unix.Read(timerFD, tbuf[:])

				d.startExpirySweep()
				continue
			}

			if fd == readyFD {
				// Deferred unit(s) ready — drain eventfd and set them up
				var ebuf [8]byte
				unix.Read(readyFD, ebuf[:])
				d.takeReady()
				continue
			}

			if fd == sigFD {
				// Signal(s) queued on sigCh — handled below
				var ebuf [8]byte
				unix.Read(sigFD, ebuf[:])
				continue
			}

			mi, ok := d.fdMap[fd]
			if !ok {
				continue
			}

			if pkt := d.readPacket(fd, mi, buf); pkt != nil {
				handler.Dispatch(mi.am, pkt)
			}
		}

		// Every signal queued so far: one wake-up may stand for several.
	signals:
		for running {
			select {
			case sig := <-sigCh:
				if sig == syscall.SIGHUP && single != nil {
					logger.Println("SIGHUP ignored: the mount point is from the command line")
				} else if sig == syscall.SIGHUP {
					d.reloadConfig()
				} else {
					logger.Printf("signal %v received, shutting down", sig)
					running = false
				}
			default:
				break signals
			}
		}
		// Resize events slice in case mount count changed
		if cap(events) < len(d.fdMap)+otherFDs {
			events = make([]unix.EpollEvent, len(d.fdMap)+otherFDs)
		}
	}

	// Graceful shutdown: stop waiters, close all autofs mounts
	logger.Println("shutting down, unmounting all autofs entries...")
	for key := range d.pending {
		d.cancelPending(key)
	}
	stopping := false
	if single != nil {
		var err error
		if stopping, err = shuttingDown(); err != nil {
			logger.Printf("%v; what is mounted stays", err)
			stopping = true
		}
	}
	if stopping {
		// Services may still use what is mounted there: slinit unmounts
		// it once they are gone (cmdUmount).
		for _, mi := range d.fdMap {
			d.abandon(mi.am)
		}
	} else {
		d.closeAll()
	}
	logger.Println("shutdown complete")
}

func parseArgs() daemonConfig {
	cfg := daemonConfig{
		expireInterval: defaultExpireInterval,
	}

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-d", "--mount-dir":
			if i+1 >= len(args) {
				fatal("--mount-dir requires an argument")
			}
			i++
			cfg.mountDirs = append(cfg.mountDirs, args[i])
		case "-f", "--foreground":
			cfg.foreground = true
		case "-v", "--verbose":
			cfg.verbose = true
		case "-p", "--socket-path":
			if i+1 >= len(args) {
				fatal("--socket-path requires an argument")
			}
			i++
			cfg.socketPath = args[i]
		case "--expire-interval":
			if i+1 >= len(args) {
				fatal("--expire-interval requires an argument")
			}
			i++
			fmt.Sscanf(args[i], "%d", &cfg.expireInterval)
		case "-h", "--help":
			printUsage()
			os.Exit(0)
		default:
			fatal("unknown option: %s", args[i])
		}
	}

	return cfg
}

func printUsage() {
	exe := filepath.Base(os.Args[0])
	fmt.Fprintf(os.Stderr, `Usage: %s [options]

Autofs lazy mount daemon for slinit. Sets up on-demand mount points
that are automatically mounted when accessed and unmounted after idle timeout.

Options:
  -d, --mount-dir DIR      Mount unit directory (default: %s)
                            Can be specified multiple times
  -f, --foreground         Run in foreground (don't daemonize)
  -v, --verbose            Verbose logging
  -p, --socket-path PATH   slinit control socket, for after: (default:
                            /run/slinit.socket as root, else the user socket)
      --expire-interval N  Seconds between expiry sweeps (default: %d)
  -h, --help               Show this help

Commands (what a service read from a
systemd .mount, .automount or .swap unit runs):
  mount [-t TYPE] [-o OPTIONS] [-s] [-w] [-m MODE] [--device-timeout SEC]
        [--remount] WHAT WHERE
  umount [-l] [-f] WHERE
  swapon [-o OPTIONS] [--device-timeout SEC] WHAT
  swapoff WHAT
  automount [-t TYPE] [-o OPTIONS] [-m MODE] [--idle SEC] WHAT WHERE
                            The daemon, for this one mount point

Mount unit files (*.mount) use key=value format:
  what = /dev/sda1          Source device or path
  where = /mnt/data         Mount point (required, absolute)
  type = ext4               Filesystem type (required)
  options = rw,noatime      Mount options
  timeout = 300             Idle timeout in seconds (0 = never unmount)
  autofs-type = indirect    "indirect" (default) or "direct"
  directory-mode = 0755     Permissions for auto-created directories
  after: network-online     Set up only once these slinit services are started

`, exe, defaultSystemMountDir, defaultExpireInterval)
}

func fatal(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "slinit-mount: "+format+"\n", args...)
	os.Exit(1)
}
