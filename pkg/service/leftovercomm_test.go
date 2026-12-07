package service

import (
	"os"
	"runtime"
	"strconv"
	"syscall"
	"testing"
)

// A process names itself (PR_SET_NAME, or a write to its comm), so the
// name a left-over warning prints is the process's choice: an escape
// sequence, a carriage return or a newline in it reached the console,
// the ring buffer and syslog from PID 1 as written. procComm escapes
// them; printable text, UTF-8 included, is kept.
func TestProcCommEscapesControls(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	tid := syscall.Gettid()
	path := "/proc/self/task/" + strconv.Itoa(tid) + "/comm"
	old, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	defer os.WriteFile(path, old, 0)
	for _, c := range []struct{ comm, want string }{
		{"\x1b[2Jx\ry\nz", `\x1b[2Jx\x0dy\x0az`},
		{"\x7f\u0085ok", `\x7f\xc2\x85ok`},
		{"ăîșț 漢字", "ăîșț 漢字"},
		{"plain-name", "plain-name"},
	} {
		if err := os.WriteFile(path, []byte(c.comm), 0); err != nil {
			t.Fatal(err)
		}
		if got := procComm(tid); got != c.want {
			t.Errorf("procComm of %q = %q, want %q", c.comm, got, c.want)
		}
	}
}
