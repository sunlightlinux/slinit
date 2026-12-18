package journal

import (
	"context"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A read that fails, for want of memory in the kernel, does not end the
// reader: /dev/log was read no more for the rest of the boot.
func TestSyslogReaderGoesOnAfterReadError(t *testing.T) {
	InitIDs("testhost")
	buf := NewEventBuffer(64)
	path := filepath.Join(t.TempDir(), "log")
	r, err := NewSyslogReader(NewEmitter(buf, "/dev/null-nope"), path)
	if err != nil {
		t.Fatal(err)
	}
	r.self = -1
	var failed atomic.Bool
	read := r.read
	r.read = func(b, oob []byte) (int, int, int, *net.UnixAddr, error) {
		if failed.CompareAndSwap(false, true) {
			return 0, 0, 0, nil, &net.OpError{Op: "read", Net: "unixgram", Err: unix.ENOMEM}
		}
		return read(b, oob)
	}
	go r.Run(context.Background())
	t.Cleanup(r.Stop) // ends, whatever the error before
	sendSyslog(t, path, "<14>app: after the error")
	for end := time.Now().Add(10 * time.Second); buf.Len() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the message after a failed read was not read")
		}
	}
	if !failed.Load() {
		t.Error("no read failed: the test proves nothing")
	}
}
