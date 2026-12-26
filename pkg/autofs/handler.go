package autofs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/util"
)

// The system calls that touch the mount table, swappable for tests.
var (
	mountFunc   = mountWithOptions
	unmountFunc = unix.Unmount
)

// maxRequests bounds the requests handled at once for one mount point.
// Each may sit in mount(2) for as long as a server does not answer, and
// takes a thread for that time.
const maxRequests = 8

// MountHandler processes autofs kernel notifications and performs real mounts.
type MountHandler struct {
	logger *log.Logger
}

// NewMountHandler creates a handler with the given logger.
func NewMountHandler(logger *log.Logger) *MountHandler {
	return &MountHandler{logger: logger}
}

// logf logs a message with the control characters in it escaped. A name
// that was looked up is whatever some user asked for, and is in the paths
// and errors as well: a line break in one began a new line in the log.
func (mh *MountHandler) logf(format string, args ...any) {
	mh.logger.Print(util.EscapeLine(fmt.Sprintf(format, args...)))
}

// HandleMissing is called when a path lookup occurs under an autofs mount point.
// It performs the real mount and notifies the kernel.
func (mh *MountHandler) HandleMissing(am *AutofsMount, pkt *V5Packet) {
	name := pkt.NameString()
	unit := am.Unit()

	mh.logf("[%s] mount request: %s (pid=%d uid=%d)",
		unit.Name, name, pkt.PID, pkt.UID)

	// Build source and target paths
	source, target := unit.What, am.target(name)
	if unit.AutofsType == TypeIndirect {
		// Indirect: kernel sends the subdirectory name
		source = unit.What + "/" + name
	}

	if len(unit.Command) > 0 {
		if err := runMountCommand(unit); err != nil {
			mh.logf("[%s] mount %s → %s (%s) failed: %v", unit.Name, source, target, unit.Type, err)
			am.Fail(pkt.WaitQueueToken)
			return
		}
		mh.mounted(am, pkt, source, target)
		return
	}

	// What takes time comes first, a server's address for one. The mount
	// point may be closed meanwhile, by a reload or at the end, and what is
	// mounted on its path then lands on whatever is there by now.
	source, options, err := prepareMount(source, unit.Type, unit.Options)
	if am.closed() {
		mh.logf("[%s] %s is not mounted, its mount point is gone", unit.Name, target)
		return
	}
	if err != nil {
		mh.logf("[%s] mount %s → %s (%s) failed: %v", unit.Name, source, target, unit.Type, err)
		am.Fail(pkt.WaitQueueToken)
		return
	}

	// Create target directory if needed
	created := false
	if unit.AutofsType == TypeIndirect {
		err := os.Mkdir(target, unit.DirMode)
		created = err == nil
		if err != nil && !errors.Is(err, os.ErrExist) {
			mh.logf("[%s] mkdir %s failed: %v", unit.Name, target, err)
			am.Fail(pkt.WaitQueueToken)
			return
		}
	}

	// Perform the real mount, from the first address that answers. Once
	// mount(2) has begun, it keeps to the mount point it found.
	for _, o := range options {
		if am.closed() {
			mh.logf("[%s] %s is not mounted, its mount point is gone", unit.Name, target)
			return
		}
		if err = mountFunc(source, target, unit.Type, o); err == nil {
			break
		}
	}
	if err != nil {
		mh.logf("[%s] mount %s → %s (%s) failed: %v",
			unit.Name, source, target, unit.Type, err)
		// Before the answer, as automount(8): every name somebody looked
		// up in vain stayed in the listing otherwise. rmdir(2), so that
		// nothing but an empty directory can go.
		if created {
			_ = unix.Rmdir(target)
		}
		am.Fail(pkt.WaitQueueToken)
		return
	}

	mh.mounted(am, pkt, source, target)
}

// runMountCommand runs the unit's Command. It is no session or process
// group of its own: the kernel serves the group the autofs was mounted from
// and holds every other one until the request is answered.
var runMountCommand = func(unit *MountUnit) error {
	ctx, cancel := context.Background(), context.CancelFunc(func() {})
	if unit.CommandTimeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, unit.CommandTimeout)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, unit.Command[0], unit.Command[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("no end after %v", unit.CommandTimeout)
	}
	return err
}

// mounted notes the mount made for pkt and answers the kernel.
func (mh *MountHandler) mounted(am *AutofsMount, pkt *V5Packet, source, target string) {
	name, unit := pkt.NameString(), am.Unit()
	if !am.TrackMount(name) {
		// Closed meanwhile: what was mounted went with the mount point,
		// and the kernel has given up on the request.
		mh.logf("[%s] %s is mounted too late, its mount point is gone", unit.Name, target)
		return
	}
	mh.logf("[%s] mounted %s → %s (%s)", unit.Name, source, target, unit.Type)

	// Notify kernel that mount succeeded
	if err := am.Ready(pkt.WaitQueueToken); err != nil {
		mh.logf("[%s] ready notification failed: %v", unit.Name, err)
	}
}

// HandleExpire is called when the kernel expires an idle sub-mount.
// It unmounts the filesystem and notifies the kernel.
func (mh *MountHandler) HandleExpire(am *AutofsMount, pkt *V5Packet) {
	name := pkt.NameString()
	unit := am.Unit()
	target := am.target(name)

	mh.logf("[%s] expire request: %s", unit.Name, name)

	if err := unmountFunc(target, 0); err != nil {
		mh.logf("[%s] unmount %s failed: %v", unit.Name, target, err)
		// In use again since the kernel looked: it stays mounted, and
		// the kernel asks again once it has been idle.
		if errors.Is(err, unix.EBUSY) {
			am.Fail(pkt.WaitQueueToken)
			return
		}
		// Try lazy unmount as fallback
		if err2 := unmountFunc(target, unix.MNT_DETACH); err2 != nil {
			mh.logf("[%s] lazy unmount %s also failed: %v", unit.Name, target, err2)
			am.Fail(pkt.WaitQueueToken)
			return
		}
	}

	am.TrackUnmount(name)
	mh.logf("[%s] unmounted %s", unit.Name, target)

	if err := am.Ready(pkt.WaitQueueToken); err != nil {
		mh.logf("[%s] expire ready notification failed: %v", unit.Name, err)
	}
}

// Dispatch handles a packet on a goroutine of its own: mount(2) may hang,
// and the caller reads the packets of every mount point. At most
// maxRequests of one mount point are handled at a time; the rest wait.
// Not to be called from two goroutines at once.
func (mh *MountHandler) Dispatch(am *AutofsMount, pkt *V5Packet) {
	if am.slots == nil {
		am.slots = make(chan struct{}, maxRequests)
	}
	slots := am.slots
	crashguard.Go("autofs.Dispatch", func() {
		slots <- struct{}{}
		defer func() { <-slots }()
		if err := mh.HandlePacket(am, pkt); err != nil {
			mh.logf("handle packet: %v", err)
		}
	})
}

// HandlePacket dispatches a packet to the appropriate handler.
func (mh *MountHandler) HandlePacket(am *AutofsMount, pkt *V5Packet) error {
	if pkt.IsMissing() {
		mh.HandleMissing(am, pkt)
		return nil
	}
	if pkt.IsExpire() {
		mh.HandleExpire(am, pkt)
		return nil
	}
	return fmt.Errorf("unknown packet type %d", pkt.Type)
}

// stNoSymfollow is ST_NOSYMFOLLOW (statfs f_flags), which x/sys/unix
// does not define.
const stNoSymfollow = 0x2000

// perMountFlags are the flags that belong to a mount rather than to its
// superblock: the only ones a bind mount can carry, and only through a
// second, MS_REMOUNT|MS_BIND call.
const perMountFlags = unix.MS_RDONLY | unix.MS_NOSUID | unix.MS_NODEV |
	unix.MS_NOEXEC | unix.MS_NOATIME | unix.MS_NODIRATIME |
	unix.MS_RELATIME | unix.MS_STRICTATIME | unix.MS_NOSYMFOLLOW

// atimeFlags are the mutually exclusive access-time modes.
const atimeFlags = unix.MS_NOATIME | unix.MS_RELATIME | unix.MS_STRICTATIME

// parsedOptions is an options= string split the way mount(8) splits it.
type parsedOptions struct {
	flags uintptr // MS_* bits to pass
	// named are the per-mount bits the options named either way (ro and
	// rw both name MS_RDONLY): a bind remount carries the source's value
	// of every bit not named.
	named uintptr
	data  string // what is left, for the filesystem
}

// flagOption is one option that sets or clears MS_* bits.
type flagOption struct {
	set   uintptr // bits it sets
	clear uintptr // bits it clears
}

var flagOptions = map[string]flagOption{
	"defaults":      {},
	"ro":            {set: unix.MS_RDONLY},
	"rw":            {clear: unix.MS_RDONLY},
	"nosuid":        {set: unix.MS_NOSUID},
	"suid":          {clear: unix.MS_NOSUID},
	"nodev":         {set: unix.MS_NODEV},
	"dev":           {clear: unix.MS_NODEV},
	"noexec":        {set: unix.MS_NOEXEC},
	"exec":          {clear: unix.MS_NOEXEC},
	"sync":          {set: unix.MS_SYNCHRONOUS},
	"async":         {clear: unix.MS_SYNCHRONOUS},
	"dirsync":       {set: unix.MS_DIRSYNC},
	"mand":          {set: unix.MS_MANDLOCK},
	"nomand":        {clear: unix.MS_MANDLOCK},
	"noatime":       {set: unix.MS_NOATIME, clear: atimeFlags &^ unix.MS_NOATIME},
	"atime":         {clear: unix.MS_NOATIME},
	"relatime":      {set: unix.MS_RELATIME, clear: atimeFlags &^ unix.MS_RELATIME},
	"norelatime":    {clear: unix.MS_RELATIME},
	"strictatime":   {set: unix.MS_STRICTATIME, clear: atimeFlags &^ unix.MS_STRICTATIME},
	"nostrictatime": {clear: unix.MS_STRICTATIME},
	"nodiratime":    {set: unix.MS_NODIRATIME},
	"diratime":      {clear: unix.MS_NODIRATIME},
	"lazytime":      {set: unix.MS_LAZYTIME},
	"nolazytime":    {clear: unix.MS_LAZYTIME},
	"nosymfollow":   {set: unix.MS_NOSYMFOLLOW},
	"symfollow":     {clear: unix.MS_NOSYMFOLLOW},
	"silent":        {set: unix.MS_SILENT},
	"loud":          {clear: unix.MS_SILENT},
	"bind":          {set: unix.MS_BIND},
	"rbind":         {set: unix.MS_BIND | unix.MS_REC},
	"remount":       {set: unix.MS_REMOUNT},
}

// userspaceOption reports an option that only mount(8) and fstab readers
// act on. libmount never hands these to the filesystem, and a filesystem
// that is given one fails the mount with EINVAL. user, users, owner and
// group imply nosuid,nodev,noexec only for a mount an ordinary user
// makes; slinit-mount mounts as root, as mount(8) run by root does.
func userspaceOption(opt string) bool {
	name, _, _ := strings.Cut(opt, "=")
	switch name {
	case "auto", "noauto", "nofail", "_netdev", "user", "nouser", "users",
		"owner", "group", "comment", "helper", "uhelper":
		return true
	}
	return strings.HasPrefix(opt, "x-") || strings.HasPrefix(opt, "X-")
}

// parseMountOptions splits options into MS_* bits and the data string
// for the filesystem. Of two options that contradict each other (ro and
// rw, noatime and relatime) the later one wins, as in mount(8).
func parseMountOptions(options string) parsedOptions {
	var mo parsedOptions
	var remaining []string
	for _, opt := range strings.Split(options, ",") {
		opt = strings.TrimSpace(opt)
		if opt == "" || userspaceOption(opt) {
			continue
		}
		fo, ok := flagOptions[opt]
		if !ok {
			remaining = append(remaining, opt)
			continue
		}
		mo.flags = mo.flags&^fo.clear | fo.set
		mo.named |= (fo.set | fo.clear) & perMountFlags
	}
	mo.data = strings.Join(remaining, ",")
	return mo
}

// parseMountFlags splits mount options into flag bits and remaining data string.
// Known flags (ro, nosuid, nodev, noexec, etc.) are converted to MS_* constants.
func parseMountFlags(options string) (uintptr, string) {
	mo := parseMountOptions(options)
	return mo.flags, mo.data
}

// sourceMountFlags returns the per-mount flags of the mount at path, as
// MS_* bits, the access-time mode always among them.
func sourceMountFlags(path string) (uintptr, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	var flags uintptr
	for _, m := range []struct {
		st int64
		ms uintptr
	}{
		{unix.ST_RDONLY, unix.MS_RDONLY},
		{unix.ST_NOSUID, unix.MS_NOSUID},
		{unix.ST_NODEV, unix.MS_NODEV},
		{unix.ST_NOEXEC, unix.MS_NOEXEC},
		{unix.ST_NODIRATIME, unix.MS_NODIRATIME},
		{stNoSymfollow, unix.MS_NOSYMFOLLOW},
	} {
		if st.Flags&m.st != 0 {
			flags |= m.ms
		}
	}
	switch {
	case st.Flags&unix.ST_NOATIME != 0:
		flags |= unix.MS_NOATIME
	case st.Flags&unix.ST_RELATIME != 0:
		flags |= unix.MS_RELATIME
	default:
		flags |= unix.MS_STRICTATIME
	}
	return flags, nil
}

// mountWithOptions mounts source on target as options= says.
//
// The kernel ignores every flag but MS_REC on a bind mount, so
// bind,ro,nosuid used to give a writable, setuid-honouring view of the
// source. As mount(8) does, a bind that names a per-mount flag is
// followed by a MS_REMOUNT|MS_BIND call that applies them. A bind
// remount replaces all of the mount's flags, so the bits the options do
// not name are carried over from the source: bind,ro of a nosuid mount
// stays nosuid (and where they are locked, in a user namespace, the
// remount would otherwise fail with EPERM). If the remount fails, the
// bind is taken down again rather than left weaker than asked. As with
// mount(8), the flags apply to the top mount of an rbind only.
func mountWithOptions(source, target, fstype, options string) error {
	mo := parseMountOptions(options)
	if err := unix.Mount(source, target, fstype, mo.flags, mo.data); err != nil {
		return err
	}
	if mo.flags&unix.MS_BIND == 0 || mo.flags&unix.MS_REMOUNT != 0 ||
		mo.flags&perMountFlags == 0 {
		return nil
	}
	flags := mo.flags & perMountFlags
	src, err := sourceMountFlags(target)
	if err == nil {
		carry := perMountFlags &^ mo.named
		if mo.named&atimeFlags != 0 {
			carry &^= atimeFlags
		}
		flags |= src & carry
		err = unix.Mount("", target, "", unix.MS_REMOUNT|unix.MS_BIND|flags, "")
	}
	if err != nil {
		if uerr := unix.Unmount(target, unix.MNT_DETACH); uerr != nil {
			return fmt.Errorf("apply %s to bind mount: %w (and unmount: %v)", options, err, uerr)
		}
		return fmt.Errorf("apply %s to bind mount: %w", options, err)
	}
	return nil
}
