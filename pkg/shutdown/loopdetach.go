package shutdown

import (
	"path/filepath"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"golang.org/x/sys/unix"
)

// A loop device holds its image open for writing until it is detached,
// and with it the file system the image is on: that one can neither be
// unmounted nor go read-only. `mount -o loop` sets the device to detach
// itself with the unmount; one set up with losetup stays.

// sysBlockPath is where the block devices are listed. For tests.
var sysBlockPath = "/sys/block"

// loopDetachFunc detaches one loop device. For tests.
var loopDetachFunc = pid1LoopDetach

// pid1LoopDetach writes out dev and asks the kernel to detach it, which
// it does at once for a device not in use and at the last close of one
// that is. Refused outside PID 1 like the unmounts (mayActOnMounts).
func pid1LoopDetach(dev string) error {
	if !mayActOnMounts() {
		return syscall.EPERM
	}
	fd, err := unix.Open(dev, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// Detaching does not write out what is in flight.
	_ = unix.Fsync(fd)
	return unix.IoctlSetInt(fd, unix.LOOP_CLR_FD, 0)
}

// attachedLoops lists the device nodes of the loop devices with an image.
func attachedLoops() []string {
	files, _ := filepath.Glob(filepath.Join(sysBlockPath, "loop*", "loop", "backing_file"))
	var devs []string
	for _, f := range files {
		devs = append(devs, "/dev/"+filepath.Base(filepath.Dir(filepath.Dir(f))))
	}
	return devs
}

// detachLoops detaches the loop devices nobody uses and reports whether
// one is gone. The one / itself is on stays, being in use. Each gets
// umountTimeout: its image can be on a server that is gone.
func detachLoops(logger *logging.Logger) bool {
	if !ownsMachineFunc() {
		return false
	}
	devs := attachedLoops()
	if len(devs) == 0 {
		return false
	}
	for _, dev := range devs {
		done := make(chan error, 1)
		detach := loopDetachFunc
		crashguard.Go("shutdown.detachLoops", func() { done <- detach(dev) })
		timer := time.NewTimer(umountTimeout)
		select {
		case err := <-done:
			if err != nil {
				logger.Debug("Detaching %s: %v", dev, err)
			}
		case <-timer.C:
			logger.Error("Detaching %s timed out after %v, going on without it", dev, umountTimeout)
		}
		timer.Stop()
	}
	left := len(attachedLoops())
	logger.Debug("Detached %d of %d loop device(s)", len(devs)-left, len(devs))
	return left < len(devs)
}
