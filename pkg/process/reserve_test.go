package process

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

// holdReserve gives the test a full reserve of its own.
func holdReserve(t *testing.T) {
	t.Helper()
	HoldDescriptorReserve()
	t.Cleanup(ReleaseDescriptorReserve)
	if n := reserveLen(); n != reserveSize {
		t.Fatalf("the reserve holds %d descriptors, want %d", n, reserveSize)
	}
}

func reserveLen() int {
	reserve.mu.Lock()
	defer reserve.mu.Unlock()
	return len(reserve.fds)
}

// What is left in a stopped service's cgroup is killed with no descriptor
// free: it was left running, outside the process group the stop signals.
func TestKillCgroupWithoutDescriptors(t *testing.T) {
	t.Run("cgroup.kill", func(t *testing.T) {
		dir := t.TempDir()
		kill := filepath.Join(dir, "cgroup.kill")
		if err := os.WriteFile(kill, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		holdReserve(t)
		t.Run("", func(t *testing.T) {
			fillDescriptorTable(t)
			if err := KillCgroup(dir, syscall.SIGKILL); err != nil {
				t.Errorf("KillCgroup: %v", err)
			}
		})
		if data, _ := os.ReadFile(kill); string(data) != "1" {
			t.Errorf("cgroup.kill = %q, want 1", data)
		}
		if n := reserveLen(); n != reserveSize {
			t.Errorf("the reserve holds %d descriptors after use, want %d", n, reserveSize)
		}
	})
	t.Run("signals", func(t *testing.T) {
		dir := t.TempDir()
		sub := filepath.Join(dir, "worker")
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		if err := os.WriteFile(filepath.Join(sub, "cgroup.procs"), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		holdReserve(t)
		fillDescriptorTable(t)
		if err := KillCgroup(dir, syscall.SIGTERM); err != nil {
			t.Errorf("KillCgroup: %v", err)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			t.Fatal("the listed process was not signalled")
		}
	})
}

// A freed descriptor taken by somebody else is not the end of it: the
// next one is given up, and the reserve is full again once there is room.
func TestDescriptorReserveTakenAndRefilled(t *testing.T) {
	old := reserveRefillDelay
	reserveRefillDelay = time.Millisecond
	t.Cleanup(func() { reserveRefillDelay = old })
	holdReserve(t)
	t.Run("", func(t *testing.T) {
		fillDescriptorTable(t)
		stolen := 0
		var thief []int
		err := WithDescriptorReserve(func() error {
			fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
			if err != nil {
				return err
			}
			if stolen < 3 {
				stolen++
				thief = append(thief, fd)
				return syscall.EMFILE
			}
			return unix.Close(fd)
		})
		if err != nil {
			t.Errorf("WithDescriptorReserve: %v", err)
		}
		if n := reserveLen(); n != reserveSize-3 {
			t.Errorf("the reserve holds %d descriptors, want %d", n, reserveSize-3)
		}
		for _, fd := range thief {
			unix.Close(fd)
		}
	})
	for end := time.Now().Add(20 * time.Second); reserveLen() != reserveSize; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the reserve holds %d descriptors once there is room, want %d", reserveLen(), reserveSize)
		}
	}
}

// Any other failure is the caller's, at once.
func TestDescriptorReserveKeptForOtherErrors(t *testing.T) {
	holdReserve(t)
	calls := 0
	err := WithDescriptorReserve(func() error { calls++; return syscall.ENOENT })
	if !errors.Is(err, syscall.ENOENT) || calls != 1 {
		t.Errorf("error %v after %d calls, want ENOENT after 1", err, calls)
	}
}

// The sender of a notify message is checked against its pidfd with no
// descriptor free too.
func TestPidfdPidWithoutDescriptors(t *testing.T) {
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(fd)
	holdReserve(t)
	fillDescriptorTable(t)
	if pid := pidfdPid(fd); pid != os.Getpid() {
		t.Errorf("pidfdPid = %d, want %d", pid, os.Getpid())
	}
}
