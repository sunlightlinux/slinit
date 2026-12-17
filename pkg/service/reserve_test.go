package service

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/process"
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

// A service is frozen and thawed, and the managed-oom monitor kills, with
// no descriptor free.
func TestCgroupWritesWithoutDescriptors(t *testing.T) {
	set, _ := newTestSet()
	rec := NewInternalService(set, "web").Record()
	dir := t.TempDir()
	rec.SetCgroupPath(dir)
	kill := filepath.Join(dir, "cgroup.kill")
	if err := os.WriteFile(kill, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	process.HoldDescriptorReserve()
	t.Cleanup(process.ReleaseDescriptorReserve)
	for _, step := range []struct {
		name, file, want string
		do               func() error
	}{
		{"freeze", "cgroup.freeze", "1", rec.Freeze},
		{"thaw", "cgroup.freeze", "0", rec.Thaw},
		{"kill", "cgroup.kill", "1", func() error { return writeCgroupKill(dir) }},
	} {
		t.Run(step.name, func(t *testing.T) {
			fillDescriptorTable(t)
			if err := step.do(); err != nil {
				t.Error(err)
			}
		})
		if data, _ := os.ReadFile(filepath.Join(dir, step.file)); string(data) != step.want {
			t.Errorf("%s: %s = %q, want %q", step.name, step.file, data, step.want)
		}
	}
}
