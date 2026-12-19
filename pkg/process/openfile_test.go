package process

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestOpenConfiguredFileReadOnly opens an existing file with the
// read-only option and verifies fd behavior. Uses a temp file so the
// test doesn't rely on any host layout.
func TestOpenConfiguredFileReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "target")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := openConfiguredFile(OpenFileEntry{Path: path, Options: "read-only"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	// A write should fail on a read-only handle.
	if _, err := f.Write([]byte("x")); err == nil {
		t.Errorf("write to read-only fd should fail")
	}
}

// TestOpenConfiguredFileGracefulMissing: with graceful=true, a
// non-existent file falls back to /dev/null (never errors).
func TestOpenConfiguredFileGracefulMissing(t *testing.T) {
	f, err := openConfiguredFile(OpenFileEntry{
		Path:    "/definitely/does/not/exist/anywhere/blah",
		Options: "graceful",
	})
	if err != nil {
		t.Fatalf("graceful should not error: %v", err)
	}
	defer f.Close()
	if f.Name() != "/dev/null" {
		t.Errorf("graceful fallback should be /dev/null, got %q", f.Name())
	}
}

// TestOpenConfiguredFileMissingErrors: without graceful, a missing
// path surfaces the open error.
func TestOpenConfiguredFileMissingErrors(t *testing.T) {
	_, err := openConfiguredFile(OpenFileEntry{
		Path:    "/nowhere/absent/path",
		Options: "read-only",
	})
	if err == nil {
		t.Errorf("missing read-only should error")
	}
}

// TestOpenConfiguredFileUnknownOption: unknown token surfaces as an
// error rather than being silently ignored.
func TestOpenConfiguredFileUnknownOption(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x")
	os.WriteFile(path, nil, 0o644)
	if _, err := openConfiguredFile(OpenFileEntry{Path: path, Options: "typo-here"}); err == nil {
		t.Errorf("unknown option should error")
	}
}

// A FIFO is a legitimate OpenFile= target, but opening one read-only
// blocks until a writer appears, and this runs in PID 1. The open must
// return at once, and the fd the service gets must be blocking.
func TestOpenConfiguredFileFIFODoesNotBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	type res struct {
		f   *os.File
		err error
	}
	done := make(chan res, 1)
	go func() {
		f, err := openConfiguredFile(OpenFileEntry{Path: path, Options: "read-only"})
		done <- res{f, err}
	}()
	var r res
	select {
	case r = <-done:
	case <-time.After(2 * time.Second):
		// Unblock the opener so the test can finish.
		if w, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			w.Close()
		}
		if r = <-done; r.f != nil {
			r.f.Close()
		}
		t.Fatal("openConfiguredFile blocked on a FIFO")
	}
	if r.err != nil {
		t.Fatalf("open FIFO: %v", r.err)
	}
	defer r.f.Close()
	fl, err := unix.FcntlInt(r.f.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if fl&unix.O_NONBLOCK != 0 {
		t.Errorf("FIFO fd handed to the service is O_NONBLOCK")
	}
}

// A Unix socket at the path is connected to, whatever its type, and the
// service gets the connection; open(2) refuses it. One nobody listens on
// is a failure, which graceful covers.
func TestOpenConfiguredFileUnixSocket(t *testing.T) {
	for name, typ := range map[string]int{"stream": unix.SOCK_STREAM, "seqpacket": unix.SOCK_SEQPACKET, "datagram": unix.SOCK_DGRAM} {
		for _, opts := range []string{"", "read-only"} {
			t.Run(name+" "+opts, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "s")
				l, err := unix.Socket(unix.AF_UNIX, typ|unix.SOCK_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer unix.Close(l)
				if err := unix.Bind(l, &unix.SockaddrUnix{Name: path}); err != nil {
					t.Fatal(err)
				}
				if typ != unix.SOCK_DGRAM {
					if err := unix.Listen(l, 5); err != nil {
						t.Fatal(err)
					}
				}
				f, err := openConfiguredFile(OpenFileEntry{Path: path, FDName: "s", Options: opts})
				if err != nil {
					t.Fatalf("open-file of a socket: %v", err)
				}
				defer f.Close()
				if fl, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0); err != nil || fl&unix.O_NONBLOCK != 0 {
					t.Errorf("flags %#x, %v; want a blocking descriptor", fl, err)
				}
				_, err = unix.SendmsgN(int(f.Fd()), []byte("hi"), nil, nil, unix.MSG_NOSIGNAL)
				if opts == "read-only" {
					if err == nil {
						t.Error("read-only, and it can be written to")
					}
					return
				}
				if err != nil {
					t.Fatalf("write: %v", err)
				}
				peer := l
				if typ != unix.SOCK_DGRAM {
					if peer, _, err = unix.Accept(l); err != nil {
						t.Fatal(err)
					}
					defer unix.Close(peer)
				}
				buf := make([]byte, 8)
				if n, err := unix.Read(peer, buf); err != nil || string(buf[:n]) != "hi" {
					t.Errorf("the other end read %q, %v", buf[:n], err)
				}
			})
		}
	}

	path := filepath.Join(t.TempDir(), "dead")
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
	if f, err := openConfiguredFile(OpenFileEntry{Path: path}); err == nil {
		f.Close()
		t.Error("a socket nobody listens on was opened")
	}
	f, err := openConfiguredFile(OpenFileEntry{Path: path, Options: "graceful"})
	if err != nil {
		t.Fatalf("graceful: %v", err)
	}
	defer f.Close()
	if f.Name() != "/dev/null" {
		t.Errorf("graceful gave %s, want /dev/null", f.Name())
	}
}
