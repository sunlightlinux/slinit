package shutdown

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// fillDescriptorTable leaves this process without a free descriptor until
// the test ends.
func fillDescriptorTable(t *testing.T) {
	t.Helper()
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	low := old
	low.Cur = min(old.Cur, 256)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &low); err != nil {
		t.Fatal(err)
	}
	var fds []int
	t.Cleanup(func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
		if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &old); err != nil {
			t.Error(err)
		}
	})
	for {
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err == unix.EMFILE {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		fds = append(fds, fd)
	}
}

// shutdownWithoutDescriptors runs Execute with the descriptor table full
// and returns what was unmounted or remounted, and whether the shutdown
// hook ran.
func shutdownWithoutDescriptors(t *testing.T) (acted []string, hookRan bool) {
	origGetpid, origKill, origReboot, origGrace := getpidFunc, killFunc, rebootFunc, killGracePeriod
	origUnmount, origMount, origTable, origHooks := unmountFunc, mountFunc, unmountProcPath, shutdownHookPaths
	t.Cleanup(func() {
		getpidFunc, killFunc, rebootFunc, killGracePeriod = origGetpid, origKill, origReboot, origGrace
		unmountFunc, mountFunc, unmountProcPath, shutdownHookPaths = origUnmount, origMount, origTable, origHooks
	})
	dir := t.TempDir()
	mark := filepath.Join(dir, "hook-ran")
	hook := filepath.Join(dir, "hook")
	// It fails, and leaves the unmounting to slinit.
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho gone\n: > "+mark+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shutdownHookPaths = []string{hook}
	unmountProcPath = filepath.Join(dir, "mounts")
	if err := os.WriteFile(unmountProcPath, []byte("/dev/sda1 / ext4 rw 0 0\n/dev/sda2 /home ext4 rw 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	getpidFunc = func() int { return 1 }
	killFunc = func(int, syscall.Signal) error { return syscall.ESRCH }
	killGracePeriod = 0
	var mu sync.Mutex
	note := func(s string) {
		mu.Lock()
		acted = append(acted, s)
		mu.Unlock()
	}
	unmountFunc = func(target string, _ int) error { note("umount " + target); return nil }
	mountFunc = func(_, target, _ string, _ uintptr, _ string) error { note("read-only " + target); return nil }
	rebooted := make(chan struct{})
	rebootFunc = func(int) error {
		close(rebooted)
		select {} // keep Execute from reaching InfiniteHold
	}

	t.Run("", func(t *testing.T) {
		fillDescriptorTable(t)
		go Execute(service.ShutdownReboot, logging.New(logging.LevelError))
		select {
		case <-rebooted:
		case <-time.After(20 * time.Second):
			t.Fatal("Execute never reached the reboot syscall")
		}
	})
	_, err := os.Stat(mark)
	mu.Lock()
	defer mu.Unlock()
	return acted, err == nil
}

// A PID 1 that has run out of descriptors still runs the shutdown hook
// and unmounts: the machine rebooted with its file systems mounted.
func TestExecuteWithoutDescriptors(t *testing.T) {
	process.HoldDescriptorReserve()
	t.Cleanup(process.ReleaseDescriptorReserve)
	acted, hookRan := shutdownWithoutDescriptors(t)
	if !hookRan {
		t.Error("the shutdown hook did not run")
	}
	if want := []string{"read-only /home", "umount /home", "read-only /"}; !slices.Equal(acted, want) {
		t.Errorf("did %q, want %q", acted, want)
	}
}

// With nothing in reserve either, / goes read-only and the machine goes
// down.
func TestExecuteWithoutDescriptorsOrReserve(t *testing.T) {
	acted, _ := shutdownWithoutDescriptors(t)
	if want := []string{"read-only /"}; !slices.Equal(acted, want) {
		t.Errorf("did %q, want %q", acted, want)
	}
}
