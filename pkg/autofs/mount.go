package autofs

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// AutofsMount manages a single autofs mount point and its kernel communication.
type AutofsMount struct {
	mountpoint string
	pipeRD     int // read end of the pipe (daemon reads kernel packets)
	pipeWR     int // write end (passed to mount, closed after setup)
	ioctlFD    int // fd opened on the mount point for ioctl
	timeout    time.Duration
	unit       *MountUnit

	mounted map[string]time.Time // sub-mount name → mount time; nil once closed
	mu      sync.Mutex

	slots chan struct{} // requests being handled; see MountHandler.Dispatch

	// answerMu is held, shared, while a request is answered through
	// ioctlFD, and by the closing of the fd.
	answerMu sync.RWMutex

	// expireMu is held by ExpireMulti, which runs off the event loop,
	// for as long as it uses ioctlFD; Close takes it before closing
	// the fd.
	expireMu sync.Mutex
}

// Setup creates the autofs mount point.
// 1. Creates pipe for kernel ↔ daemon communication
// 2. Mounts autofs on the target directory
// 3. Opens mount point for ioctl control
// 4. Sets the idle timeout
func Setup(unit *MountUnit) (*AutofsMount, error) {
	// Ensure mount point directory exists
	if err := os.MkdirAll(unit.Where, unit.DirMode); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", unit.Where, err)
	}

	// Create pipe for kernel communication
	var pipeFDs [2]int
	if err := unix.Pipe2(pipeFDs[:], unix.O_CLOEXEC); err != nil {
		return nil, fmt.Errorf("pipe2: %w", err)
	}

	// pgrp= names the process group whose accesses the kernel serves
	// directly instead of trapping (the daemon's own mkdir and mount).
	// It must be the group we are in, as systemd passes getpgrp(): our
	// pid is right only while we lead our group, and run as a background
	// job of a non-interactive shell slinit-mount hung on its first
	// mount, its own mkdir under the autofs mount waiting on itself.
	opts := mountOptions(unit, pipeFDs[1], unix.Getpgrp())

	// Mount autofs filesystem
	if err := unix.Mount("slinit-mount", unit.Where, "autofs", 0, opts); err != nil {
		unix.Close(pipeFDs[0])
		unix.Close(pipeFDs[1])
		return nil, fmt.Errorf("mount autofs on %s: %w", unit.Where, err)
	}

	// Open mount point to get an fd for ioctl
	ioctlFD, err := unix.Open(unit.Where, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		unix.Unmount(unit.Where, 0)
		unix.Close(pipeFDs[0])
		unix.Close(pipeFDs[1])
		return nil, fmt.Errorf("open %s for ioctl: %w", unit.Where, err)
	}

	am := &AutofsMount{
		mountpoint: unit.Where,
		pipeRD:     pipeFDs[0],
		pipeWR:     pipeFDs[1],
		ioctlFD:    ioctlFD,
		timeout:    unit.Timeout,
		unit:       unit,
		mounted:    make(map[string]time.Time),
	}

	// Set idle timeout (in seconds) via ioctl
	if unit.Timeout > 0 {
		timeoutSecs := uint64(unit.Timeout / time.Second)
		if err := am.setTimeout(timeoutSecs); err != nil {
			am.Close()
			return nil, fmt.Errorf("set timeout: %w", err)
		}
	}

	// Close write end — the kernel already has it from mount()
	unix.Close(pipeFDs[1])
	am.pipeWR = -1

	return am, nil
}

// mountOptions builds the autofs mount data string. The kernel sets
// up an indirect mount unless told "direct" (fs/autofs/inode.c).
func mountOptions(unit *MountUnit, pipeFD, pgrp int) string {
	opts := fmt.Sprintf("fd=%d,pgrp=%d,minproto=%d,maxproto=%d",
		pipeFD, pgrp, MinProtoVersion, MaxProtoVersion)
	if unit.AutofsType == TypeDirect {
		opts += ",direct"
	}
	return opts
}

// PipeFD returns the read-end pipe fd for epoll registration.
func (am *AutofsMount) PipeFD() int {
	return am.pipeRD
}

// Mountpoint returns the autofs mount point path.
func (am *AutofsMount) Mountpoint() string {
	return am.mountpoint
}

// target is where what the kernel calls name is mounted. For a direct
// mount the name is no path but a number standing for the dentry, and the
// place is the mount point.
func (am *AutofsMount) target(name string) string {
	if am.unit.AutofsType == TypeDirect {
		return am.mountpoint
	}
	return filepath.Join(am.mountpoint, name)
}

// Unit returns the mount unit configuration.
func (am *AutofsMount) Unit() *MountUnit {
	return am.unit
}

// Ready notifies the kernel that the mount request succeeded.
func (am *AutofsMount) Ready(token uint32) error {
	if err := am.answer(AUTOFS_IOC_READY, token); err != nil {
		return fmt.Errorf("AUTOFS_IOC_READY: %w", err)
	}
	return nil
}

// Fail notifies the kernel that the mount request failed.
func (am *AutofsMount) Fail(token uint32) error {
	if err := am.answer(AUTOFS_IOC_FAIL, token); err != nil {
		return fmt.Errorf("AUTOFS_IOC_FAIL: %w", err)
	}
	return nil
}

// tokenIoctl answers the request with the given token; swappable for tests.
var tokenIoctl = func(fd int, cmd uintptr, token uint32) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), cmd, uintptr(token)); errno != 0 {
		return errno
	}
	return nil
}

func (am *AutofsMount) answer(cmd uintptr, token uint32) error {
	am.answerMu.RLock()
	defer am.answerMu.RUnlock()
	if am.ioctlFD < 0 {
		return os.ErrClosed
	}
	return tokenIoctl(am.ioctlFD, cmd, token)
}

// closeIoctlFD closes ioctlFD with close.
func (am *AutofsMount) closeIoctlFD(close func(int) error) {
	am.answerMu.Lock()
	defer am.answerMu.Unlock()
	if am.ioctlFD >= 0 {
		close(am.ioctlFD)
		am.ioctlFD = -1
	}
}

// ExpireMulti triggers kernel-side expiry of idle sub-mounts.
// Calls AUTOFS_IOC_EXPIRE_MULTI in a loop until EAGAIN.
// Returns the number of entries expired.
//
// Each call blocks until the EXPIRE packet it queues has been answered
// (Ready/Fail), so ExpireMulti must not run on the goroutine that
// reads the pipe.
func (am *AutofsMount) ExpireMulti() (int, error) {
	am.expireMu.Lock()
	defer am.expireMu.Unlock()
	if am.ioctlFD < 0 {
		return 0, nil // closed
	}
	expired := 0
	for {
		_, _, errno := unix.Syscall(unix.SYS_IOCTL,
			uintptr(am.ioctlFD), AUTOFS_IOC_EXPIRE_MULTI, 0)
		if errno == unix.EAGAIN {
			break // no more entries to expire
		}
		if errno != 0 {
			return expired, fmt.Errorf("AUTOFS_IOC_EXPIRE_MULTI: %w", errno)
		}
		expired++
	}
	return expired, nil
}

// closed reports whether the mount point has been taken down.
func (am *AutofsMount) closed() bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	return am.mounted == nil
}

// TrackMount records that a sub-mount was established. It reports false
// when the mount point has been closed.
func (am *AutofsMount) TrackMount(name string) bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.mounted == nil {
		return false
	}
	am.mounted[name] = time.Now()
	return true
}

// TrackUnmount records that a sub-mount was removed.
func (am *AutofsMount) TrackUnmount(name string) {
	am.mu.Lock()
	delete(am.mounted, name)
	am.mu.Unlock()
}

// ActiveMounts returns the names of currently mounted sub-entries.
func (am *AutofsMount) ActiveMounts() []string {
	am.mu.Lock()
	defer am.mu.Unlock()
	names := make([]string, 0, len(am.mounted))
	for name := range am.mounted {
		names = append(names, name)
	}
	return names
}

// Abandon closes the descriptors and leaves the mount table alone: for a
// mount point whose pipe the kernel has closed, where another file system
// may be mounted by now.
func (am *AutofsMount) Abandon() {
	am.mu.Lock()
	am.mounted = nil
	am.mu.Unlock()
	am.expireMu.Lock()
	am.closeIoctlFD(unix.Close)
	am.expireMu.Unlock()
	if am.pipeRD >= 0 {
		unix.Close(am.pipeRD)
		am.pipeRD = -1
	}
}

// Close tears down the autofs mount: catatonic mode, unmount, close fds.
func (am *AutofsMount) Close() error {
	// Put autofs in catatonic mode (stop sending notifications)
	unix.Syscall(unix.SYS_IOCTL,
		uintptr(am.ioctlFD), AUTOFS_IOC_CATATONIC, 0)

	// Unmount any active sub-mounts
	am.mu.Lock()
	for name := range am.mounted {
		unix.Unmount(am.target(name), unix.MNT_DETACH)
	}
	am.mounted = nil
	am.mu.Unlock()

	// Unmount the autofs filesystem itself
	var firstErr error
	if err := unix.Unmount(am.mountpoint, unix.MNT_DETACH); err != nil {
		firstErr = fmt.Errorf("unmount %s: %w", am.mountpoint, err)
	}

	// Close file descriptors. Catatonic mode above has failed any
	// expire wait, so a running ExpireMulti lets go of ioctlFD soon.
	am.expireMu.Lock()
	am.closeIoctlFD(unix.Close)
	am.expireMu.Unlock()
	if am.pipeRD >= 0 {
		unix.Close(am.pipeRD)
		am.pipeRD = -1
	}
	if am.pipeWR >= 0 {
		unix.Close(am.pipeWR)
		am.pipeWR = -1
	}

	return firstErr
}

// setTimeout sets the autofs idle timeout via ioctl.
func (am *AutofsMount) setTimeout(secs uint64) error {
	arg := uint(secs) // the kernel reads and writes back an unsigned long
	_, _, errno := unix.Syscall(unix.SYS_IOCTL,
		uintptr(am.ioctlFD), AUTOFS_IOC_SETTIMEOUT,
		uintptr(unsafe.Pointer(&arg)))
	if errno != 0 {
		return errno
	}
	return nil
}
