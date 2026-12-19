package service

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// What a process wrote to stderr last reaches its stderr-logfile when it
// ends right after, as what it wrote to stdout reaches the logfile: the
// stop closed the pipe under the reader.
func TestStderrLogfileKeepsTheLastWords(t *testing.T) {
	const size = 60000 // less than a pipe holds
	dir := t.TempDir()
	// A small FIFO for a logfile, read only once the service is down: most
	// of the output is still in the service's pipe then.
	errf := filepath.Join(dir, "err.log")
	if err := syscall.Mkfifo(errf, 0o600); err != nil {
		t.Fatal(err)
	}
	fifo, err := os.OpenFile(errf, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fifo.Close()
	if _, err := unix.FcntlInt(fifo.Fd(), unix.F_SETPIPE_SZ, 4096); err != nil {
		t.Skipf("F_SETPIPE_SZ: %v", err)
	}
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sh", "-c",
		"head -c " + strconv.Itoa(size) + " /dev/zero | tr '\\0' x >&2; echo end >&2"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(filepath.Join(dir, "out.log"), 0o600, -1, -1)
	svc.SetStderrLogFile(errf)
	set.AddService(svc)
	set.StartService(svc)
	if got := waitState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
		t.Fatalf("state = %v, want STOPPED", got)
	}
	got := 0
	buf := make([]byte, 8192)
	fd := int(fifo.Fd()) // which makes it blocking
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); got < size+len("end\n") && time.Now().Before(end); {
		n, err := syscall.Read(fd, buf)
		if n > 0 {
			got += n
		} else if err == syscall.EAGAIN || err == syscall.EINTR {
			time.Sleep(time.Millisecond)
		} else {
			t.Fatalf("read: %d, %v", n, err)
		}
	}
	if got != size+len("end\n") {
		t.Errorf("%d bytes of stderr reached the stderr-logfile, want %d", got, size+len("end\n"))
	}
}
