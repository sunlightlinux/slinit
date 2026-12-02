package service

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// openBound opens socket-listen = path on a fresh service.
func openBound(t *testing.T, path string) *ProcessService {
	t.Helper()
	s := NewProcessService(NewServiceSet(&testLogger{}), "bound")
	s.Record().SetSocketDetails(path, 0, -1, -1)
	s.Record().SetSocketPaths([]string{path})
	if err := s.openSocket(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.closeSocket)
	return s
}

// A reload that changes socket-listen while the socket is open: close
// removes the socket slinit bound, not the path the configuration names
// now, which may be anybody's file.
func TestCloseSocketRemovesWhatWasBound(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.sock")
	b := filepath.Join(dir, "b.sock")
	s := openBound(t, a)
	if err := os.WriteFile(b, []byte("not slinit's"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.Record().SetSocketDetails(b, 0, -1, -1)
	s.Record().SetSocketPaths([]string{b})
	s.closeSocket()
	if _, err := os.Lstat(a); !os.IsNotExist(err) {
		t.Errorf("bound socket %s left behind: %v", a, err)
	}
	if got, err := os.ReadFile(b); err != nil || string(got) != "not slinit's" {
		t.Errorf("%s, never bound by slinit, removed or changed: %q, %v", b, got, err)
	}
}

// A socket-listen that fails because its path is a regular file: the
// cleanup of the sockets already opened must not remove that file.
func TestFailedOpenKeepsTheFileInTheWay(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.sock")
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "fail")
	s.Record().SetSocketDetails(a, 0, -1, -1)
	s.Record().SetSocketPaths([]string{a, file})
	if err := s.openSocket(); err == nil {
		s.closeSocket()
		t.Fatal("opened a socket over a regular file")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "keep" {
		t.Errorf("regular file in the way removed by the cleanup: %q, %v", got, err)
	}
	if _, err := os.Lstat(a); !os.IsNotExist(err) {
		t.Errorf("socket bound before the failure left behind: %v", err)
	}
}

// A socket at the same path that is not the one slinit bound (the
// service, or another, replaced it) is not removed.
func TestCloseSocketKeepsAReplacedSocket(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.sock")
	s := openBound(t, a)
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", a)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	defer ln.Close()
	s.closeSocket()
	if fi, err := os.Lstat(a); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("a socket slinit did not bind was removed: %v", err)
	}
}
