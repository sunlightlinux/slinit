package main

import (
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// What a client attaches holds up neither its connection nor the server's
// end.
func TestVarlinkDoesNotWaitForDescriptors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v")
	s := newVarlinkServer(&manager{})
	if err := s.listen(path); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		unixsocktest.Send(t, path, unix.SOCK_STREAM, "x", unixsocktest.SlowToClose(t))
	}
	served := make(chan struct{})
	go func() { defer close(served); s.serve() }()
	unixsocktest.Within(t, 20*time.Second, "the server ends", func() {
		for s.sentFDs.Pending() != 0 {
			time.Sleep(time.Millisecond)
		}
		s.close()
		<-served
		s.wg.Wait()
	})
	s = newVarlinkServer(&manager{})
	if err := s.listen(path); err != nil {
		t.Fatal(err)
	}
	unixsocktest.Send(t, path, unix.SOCK_STREAM, "x", unixsocktest.SlowToClose(t))
	unixsocktest.Within(t, 20*time.Second, "close", s.close) // nobody accepted it
}
