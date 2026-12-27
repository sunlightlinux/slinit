package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/autofs"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/fstab"
	"github.com/sunlightlinux/slinit/pkg/mounts"
	"github.com/sunlightlinux/slinit/pkg/service"
	"golang.org/x/sys/unix"
)

// The one-shot commands: what a service read from a systemd .mount or
// .swap unit runs to start and to stop (pkg/config/systemd_mount.go).
//
//	slinit-mount mount [options] WHAT WHERE
//	slinit-mount umount [options] WHERE
//	slinit-mount swapon [options] WHAT
//	slinit-mount swapoff WHAT
//
// The work is mount(8)'s, umount(8)'s, swapon(8)'s and swapoff(8)'s, as in
// systemd. What is done here is what systemd's src/core/mount.c and swap.c
// do round them: nothing where the thing is mounted already, the mount
// point made, the device waited for.

// oneshot runs the one-shot command args names; ok is false when it names
// none, and args are the daemon's.
func oneshot(args []string) (err error, ok bool) {
	if len(args) == 0 {
		return nil, false
	}
	switch args[0] {
	case "mount":
		return cmdMount(args[1:]), true
	case "umount":
		return cmdUmount(args[1:]), true
	case "swapon":
		return cmdSwapon(args[1:]), true
	case "swapoff":
		return cmdSwapoff(args[1:]), true
	}
	return nil, false
}

// Seams for the tests: no test runs mount(8) and the others.
var (
	execTool = func(argv []string) error {
		path, err := findTool(argv[0])
		if err != nil {
			return err
		}
		return fmt.Errorf("%s: %w", path, syscall.Exec(path, argv, os.Environ()))
	}
	runTool = func(argv []string) error {
		path, err := findTool(argv[0])
		if err != nil {
			return err
		}
		cmd := exec.Command(path, argv[1:]...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	fromBusybox = func(tool string) bool {
		path, err := findTool(tool)
		if err != nil {
			return false
		}
		real, err := filepath.EvalSymlinks(path)
		return err == nil && strings.HasPrefix(filepath.Base(real), "busybox")
	}
	optionSupported = fsTakesOption
	swapsPath       = "/proc/swaps"
	udevRunDir      = "/run/udev"
	devicePoll      = 100 * time.Millisecond
	shuttingDown    = systemStopping
)

// findTool finds one of util-linux's (or busybox's) programs. PID 1 often
// has no PATH to look in.
func findTool(name string) (string, error) {
	for _, dir := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s(8) is not installed", name)
}

// oneshotFlags splits args into flags and operands. with names the flags
// that take a value, bare those that do not.
func oneshotFlags(args []string, with, bare string) (flags map[string]string, rest []string, err error) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return flags, append(rest, args[i+1:]...), nil
		case !strings.HasPrefix(a, "-") || a == "-":
			rest = append(rest, a)
		case slices.Contains(strings.Fields(bare), a):
			flags[a] = "yes"
		case slices.Contains(strings.Fields(with), a):
			if i++; i == len(args) {
				return nil, nil, fmt.Errorf("%s requires an argument", a)
			}
			flags[a] = args[i]
		default:
			return nil, nil, fmt.Errorf("unknown option: %s", a)
		}
	}
	return flags, rest, nil
}

// deviceTimeout is the value of --device-timeout, 0 for none given.
func deviceTimeout(flags map[string]string) (time.Duration, error) {
	v, ok := flags["--device-timeout"]
	if !ok {
		return 0, nil
	}
	n, err := strconv.ParseUint(v, 10, 31)
	if err != nil {
		return 0, fmt.Errorf("--device-timeout %q: not a number of seconds", v)
	}
	return time.Duration(n) * time.Second, nil
}

func cmdMount(args []string) error {
	flags, rest, err := oneshotFlags(args, "-t -o -m --device-timeout", "-s -w --remount")
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return errors.New("usage: slinit-mount mount [-t TYPE] [-o OPTIONS] [-s] [-w] [-m MODE] [--device-timeout SEC] [--remount] WHAT WHERE")
	}
	what, where := rest[0], filepath.Clean(rest[1])
	if !filepath.IsAbs(where) {
		return fmt.Errorf("%s: the mount point must be an absolute path", where)
	}
	mode := uint64(0o755)
	if m, ok := flags["-m"]; ok {
		if mode, err = strconv.ParseUint(m, 8, 12); err != nil {
			return fmt.Errorf("-m %q: not an octal mode", m)
		}
	}
	timeout, err := deviceTimeout(flags)
	if err != nil {
		return err
	}
	fstype, options := flags["-t"], mountOptions8(flags["-t"], flags["-o"])
	remount := flags["--remount"] != ""

	if !remount {
		if on, err := mountedOn(where); err != nil {
			return err
		} else if on != nil {
			// systemd's unit is active in this case, whoever mounted it.
			fmt.Printf("slinit-mount: %s is mounted already (%s, %s)\n", where, on.Spec, on.VFSType)
			return nil
		}
		if err := waitDevice(what, isBind(fstype, options), timeout); err != nil {
			return err
		}
		if err := makeMountPoint(what, where, fstype, options, os.FileMode(mode)); err != nil {
			return err
		}
	}

	argv := []string{"mount"}
	if flags["-s"] != "" && !fromBusybox("mount") {
		argv = append(argv, "-s")
	}
	if flags["-w"] != "" {
		argv = append(argv, "-w")
	}
	if fstype != "" {
		argv = append(argv, "-t", fstype)
	}
	if remount {
		options = strings.TrimSuffix("remount,"+options, ",")
	}
	if options != "" {
		argv = append(argv, "-o", options)
	}
	return execTool(append(argv, "--", what, where))
}

// mountOptions8 is what mount(8) is given of a unit's Options=: without
// the words that are for the boot, and with an x-systemd.graceful-option=
// the filesystem has in its place (mount_set_mount_command).
func mountOptions8(fstype, options string) string {
	var out, graceful []string
	for _, o := range splitOptions(options) {
		if g, ok := strings.CutPrefix(o, "x-systemd.graceful-option="); ok {
			graceful = append(graceful, g)
			continue
		}
		switch o {
		case "nofail", "fail", "noauto", "auto":
		default:
			out = append(out, o)
		}
	}
	for _, g := range graceful {
		if optionSupported(fstype, g) {
			out = append(out, g)
		} else {
			fmt.Printf("slinit-mount: option %s left out: the filesystem %q does not take it here\n", g, fstype)
		}
	}
	return strings.Join(out, ",")
}

// splitOptions splits at the commas that no quotes hold
// (context="system_u:object_r:tmp_t:s0:c1,c2") and drops empty words.
func splitOptions(options string) []string {
	quoted := false
	return strings.FieldsFunc(options, func(r rune) bool {
		if r == '"' {
			quoted = !quoted
		}
		return r == ',' && !quoted
	})
}

func hasOption(options string, names ...string) bool {
	return slices.ContainsFunc(splitOptions(options), func(o string) bool {
		name, _, _ := strings.Cut(o, "=")
		return slices.Contains(names, name)
	})
}

func isBind(fstype, options string) bool {
	return fstype == "bind" || fstype == "rbind" || hasOption(options, "bind", "rbind")
}

// fsTakesOption asks the kernel whether fstype knows the option.
func fsTakesOption(fstype, option string) bool {
	fd, err := unix.Fsopen(fstype, unix.FSOPEN_CLOEXEC)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	if key, value, ok := strings.Cut(option, "="); ok {
		return unix.FsconfigSetString(fd, key, value) == nil
	}
	return unix.FsconfigSetFlag(fd, option) == nil
}

// mountedOn is the filesystem on top at where, nil when there is none or
// only the autofs that waits for one.
func mountedOn(where string) (*fstab.Entry, error) {
	if e, err := topMount(where); err != nil || e == nil || e.VFSType != "autofs" {
		return e, err
	}
	return nil, nil
}

// staleAutofs reports an autofs of slinit-mount's on top at where.
func staleAutofs(where string) (bool, error) {
	e, err := topMount(where)
	return err == nil && e != nil && e.VFSType == "autofs" && e.Spec == "slinit-mount", err
}

func topMount(where string) (*fstab.Entry, error) {
	entries, err := mounts.Read()
	if err != nil {
		return nil, err
	}
	for _, e := range slices.Backward(entries) {
		if e.File == where {
			return &e, nil
		}
	}
	return nil, nil
}

// waitDevice waits for the device node a mount or a swap is on: systemd
// orders the unit after the device's. A name like UUID= is a link udev
// makes; without udev mount(8) finds the device by itself.
func waitDevice(what string, bind bool, timeout time.Duration) error {
	if timeout == 0 || bind {
		return nil
	}
	there := func() bool {
		dev, err := autofs.ResolveSource(what)
		if err == nil {
			_, err = os.Stat(dev)
		}
		return err == nil
	}
	if !strings.HasPrefix(what, "/") {
		if dev, err := autofs.ResolveSource(what); err == nil && dev == what {
			return nil // a server, a pool, "tmpfs"
		}
		if _, err := os.Stat(udevRunDir); err != nil {
			return nil
		}
	} else if !strings.HasPrefix(what, "/dev/") || what == "/dev/root" || what == "/dev/nfs" {
		return nil
	}
	if there() {
		return nil
	}
	fmt.Printf("slinit-mount: waiting for the device %s\n", what)
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		time.Sleep(devicePoll)
		if there() {
			return nil
		}
	}
	return fmt.Errorf("%s: no such device after %v", what, timeout)
}

// makeMountPoint makes what the mount needs to be there, as systemd does
// before it runs mount(8): the mount point, a file for a bind mount of
// one, the source of a bind mount, and the directories of an overlay.
func makeMountPoint(what, where, fstype, options string, mode os.FileMode) error {
	// A symbolic link on the way leaves the mount under another path than
	// the unit's, where neither the check above nor umount finds it.
	parent := filepath.Dir(where)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(parent); err != nil {
		return err
	} else if real != parent {
		return fmt.Errorf("mount path %s is not canonical (it contains a symbolic link)", where)
	}
	if fi, err := os.Lstat(where); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("mount path %s is not canonical (it is a symbolic link)", where)
	}
	dir := true
	if isBind(fstype, options) {
		if fi, err := os.Stat(what); err == nil {
			dir = fi.IsDir()
		} else if errors.Is(err, fs.ErrNotExist) {
			tryMkdir(what, mode)
		}
	}
	if dir {
		tryMkdir(where, mode)
	} else if f, err := os.OpenFile(where, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode&0o666); err == nil {
		f.Close()
	} else if !errors.Is(err, fs.ErrExist) {
		fmt.Fprintf(os.Stderr, "slinit-mount: %v\n", err)
	}
	if fstype == "overlay" {
		for _, o := range splitOptions(options) {
			if k, d, _ := strings.Cut(o, "="); (k == "upperdir" || k == "workdir") && filepath.IsAbs(d) {
				tryMkdir(d, mode)
			}
		}
	}
	return nil
}

// tryMkdir makes a directory that is not there. mount(8) says what is wrong
// where it cannot be made.
func tryMkdir(dir string, mode os.FileMode) {
	if _, err := os.Stat(dir); err == nil {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-mount: %v\n", err)
		return
	}
	// mkdir(2) goes by the umask, and FileMode has other bits for 01777.
	if err := unix.Chmod(dir, uint32(mode)); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-mount: chmod %s: %v\n", dir, err)
	}
}

// sayLeft says that a stop has left what it is for, and why: the service is
// STOPPED all the same, and it need not be a shutdown (systemStopping).
func sayLeft(what, how, tool string) {
	fmt.Fprintf(os.Stderr, "slinit-mount: WARNING: %s is left %s: slinit's boot service is not up, which is taken for a shutdown, "+
		"at the end of which slinit sees to it; in a system that goes on, run %s %s\n", what, how, tool, what)
}

// maxUmount is systemd's RETRY_UMOUNT_MAX: how many mounts one above the
// other are taken off a mount point.
const maxUmount = 32

func cmdUmount(args []string) error {
	flags, rest, err := oneshotFlags(args, "", "-l -f")
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: slinit-mount umount [-l] [-f] WHERE")
	}
	where := filepath.Clean(rest[0])
	on, err := mountedOn(where)
	if err != nil || on == nil {
		return err // unmounted by hand: nothing left to do
	}
	// At shutdown the services that use the mount without naming it may
	// still run. slinit unmounts every filesystem once no process is left;
	// one that needs the network has to go before that is taken down.
	// Without an answer it stays too: an unmount under running services
	// loses them their files, a mount left behind only stays.
	if !mounts.IsNetwork(on.VFSType) && !hasOption(on.MntOps, "_netdev") {
		if stopping, err := shuttingDown(); err != nil {
			return fmt.Errorf("%s is left mounted: %w", where, err)
		} else if stopping {
			sayLeft(where, "mounted", "umount")
			return nil
		}
	}
	argv := []string{"umount"}
	if !fromBusybox("umount") {
		argv = append(argv, "-c") // ask no server that is gone about the path
	}
	for _, f := range []string{"-l", "-f"} {
		if flags[f] != "" {
			argv = append(argv, f)
		}
	}
	argv = append(argv, "--", where)
	for range maxUmount {
		if err := runTool(argv); err != nil {
			return fmt.Errorf("umount %s: %w", where, err)
		}
		if on, err := mountedOn(where); err != nil || on == nil {
			return err
		}
	}
	return fmt.Errorf("%s is still mounted after %d unmounts", where, maxUmount)
}

func cmdSwapon(args []string) error {
	flags, rest, err := oneshotFlags(args, "-o --device-timeout", "")
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: slinit-mount swapon [-o OPTIONS] [--device-timeout SEC] WHAT")
	}
	what := rest[0]
	timeout, err := deviceTimeout(flags)
	if err != nil {
		return err
	}
	if err := waitDevice(what, false, timeout); err != nil {
		return err
	}
	if on, err := swapIsOn(what); err != nil {
		return err
	} else if on {
		fmt.Printf("slinit-mount: %s is in use as swap already\n", what)
		return nil
	}
	argv := []string{"swapon"}
	if !fromBusybox("swapon") {
		argv = append(argv, "--fixpgsz")
		if o := flags["-o"]; o != "" {
			argv = append(argv, "-o", o)
		}
		return execTool(append(argv, "--", what))
	}
	// busybox's has no -o.
	for _, o := range splitOptions(flags["-o"]) {
		switch k, v, _ := strings.Cut(o, "="); k {
		case "pri":
			argv = append(argv, "-p", v)
		case "discard":
			argv = append(argv, "-d"+v)
		}
	}
	return execTool(append(argv, "--", what))
}

func cmdSwapoff(args []string) error {
	_, rest, err := oneshotFlags(args, "", "")
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: slinit-mount swapoff WHAT")
	}
	if on, err := swapIsOn(rest[0]); err != nil || !on {
		return err
	}
	if stopping, err := shuttingDown(); err != nil {
		return fmt.Errorf("%s is left in use as swap: %w", rest[0], err)
	} else if stopping {
		// Reading it all back takes memory the running services use.
		sayLeft(rest[0], "in use as swap", "swapoff")
		return nil
	}
	return execTool([]string{"swapoff", "--", rest[0]})
}

// swapIsOn reports whether what is in /proc/swaps, under any name.
func swapIsOn(what string) (bool, error) {
	data, err := os.ReadFile(swapsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // a kernel without swap; swapon(8) says so
	}
	if err != nil {
		return false, err
	}
	dev, err := autofs.ResolveSource(what)
	if err != nil {
		dev = what
	}
	st, statErr := os.Stat(dev)
	for i, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) == 0 {
			continue
		}
		name := fstab.Unescape(f[0])
		if name == dev {
			return true, nil
		}
		if other, err := os.Stat(name); err == nil && statErr == nil && sameNode(st, other) {
			return true, nil
		}
	}
	return false, nil
}

// sameNode reports two names of one file, or two nodes of one device.
func sameNode(a, b os.FileInfo) bool {
	if os.SameFile(a, b) {
		return true
	}
	x, ok1 := a.Sys().(*syscall.Stat_t)
	y, ok2 := b.Sys().(*syscall.Stat_t)
	return ok1 && ok2 && a.Mode().Type() == os.ModeDevice && b.Mode().Type() == os.ModeDevice && x.Rdev == y.Rdev
}

// systemStopping asks slinit whether a shutdown is under way, by reading the
// state of its boot service: a shutdown wants that one stopped from its
// first moment on. A boot service stopped by hand, or one that failed, looks
// the same and counts as a shutdown: what stays mounted then can be unmounted
// with umount(8). An error means no answer.
func systemStopping() (bool, error) {
	stopping, err := bootServiceDown(resolveSocketPath(""), shutdownAnswer)
	if err != nil {
		return false, fmt.Errorf("slinit does not say whether the system is shutting down: %w", err)
	}
	return stopping, nil
}

// shutdownAnswer is how long slinit may take to answer.
const shutdownAnswer = 5 * time.Second

func bootServiceDown(socket string, limit time.Duration) (bool, error) {
	conn, err := net.DialTimeout("unix", socket, limit)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(limit))
	s := &controlSession{conn: conn}
	if err := s.handshake(); err != nil {
		return false, err
	}
	if err := control.WritePacket(conn, control.CmdBootTime, nil); err != nil {
		return false, err
	}
	boot, err := control.ReadBootTime(s.readReply)
	if err != nil {
		return false, err
	}
	// Of a service that is loaded: this command loads none.
	if err := control.WritePacket(conn, control.CmdFindService, control.EncodeServiceName(boot.BootSvcName)); err != nil {
		return false, err
	}
	rply, data, err := s.readReply()
	if err != nil {
		return false, err
	}
	if rply != control.RplyServiceRecord || len(data) < 5 {
		return false, fmt.Errorf("boot service %q: %s", boot.BootSvcName, control.ReplyWord(rply))
	}
	if err := control.WritePacket(conn, control.CmdServiceStatus5, data[1:5]); err != nil {
		return false, err
	}
	if rply, data, err = s.readReply(); err != nil {
		return false, err
	}
	if rply != control.RplyServiceStatus {
		return false, fmt.Errorf("status of the boot service: %s", control.ReplyWord(rply))
	}
	st, err := control.DecodeServiceStatus5(data)
	if err != nil {
		return false, err
	}
	return st.State == service.StateStopping || st.TargetState == service.StateStopped, nil
}
