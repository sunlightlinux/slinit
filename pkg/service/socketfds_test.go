package service

import (
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// Closing a service's socket does not wait for what a client attached to a
// message nobody read.
func TestCloseSocketDoesNotWaitForDescriptors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sock")
	s, _ := openWithOpts(t, SocketOptions{}, path)
	unixsocktest.Send(t, path, unix.SOCK_STREAM, "x", unixsocktest.SlowToClose(t))
	unixsocktest.Within(t, 20*time.Second, "closeSocket", s.closeSocket)
}
