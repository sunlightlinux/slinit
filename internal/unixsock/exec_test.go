package unixsock_test

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// An exec after ReleaseSockets does not wait for a descriptor, held or in a
// message nobody read, and one to be kept is still there. In a child, whose descriptors are its own.
func TestReleaseSocketsBeforeExec(t *testing.T) {
	const dir = "SLINIT_TEST_RELEASE_SOCKETS"
	if d := os.Getenv(dir); d != "" {
		unix.CloseOnExec(3)
		conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: filepath.Join(d, "s"), Net: "unixgram"})
		if err != nil {
			t.Fatal(err)
		}
		unixsocktest.Send(t, filepath.Join(d, "s"), unix.SOCK_DGRAM, "unread", 4)
		keep, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		unixsock.ReleaseSockets(keep)
		if !unixsock.Settle(limit) {
			t.Fatal("closes are still under way")
		}
		if _, err := unix.GetsockoptInt(keep, unix.SOL_SOCKET, unix.SO_TYPE); err != nil {
			t.Fatal("the socket to be kept was released:", err)
		}
		err = syscall.Exec("/proc/self/exe", []string{"x", "-test.run=^$"}, nil)
		t.Fatal(err, conn)
	}
	cmd := exec.Command("/proc/self/exe", "-test.run=^TestReleaseSocketsBeforeExec$")
	cmd.Env = []string{dir + "=" + t.TempDir()}
	for range 2 {
		cmd.ExtraFiles = append(cmd.ExtraFiles, os.NewFile(uintptr(unixsocktest.SlowToClose(t)), "slow"))
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	kill := time.AfterFunc(limit, func() { cmd.Process.Kill() })
	defer kill.Stop()
	if err := cmd.Wait(); err != nil {
		t.Errorf("after %v: %v", time.Since(start), err)
	}
}
