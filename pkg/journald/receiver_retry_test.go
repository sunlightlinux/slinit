package journald

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A read that fails does not end the receiver: the daemon ran on and
// recorded nothing.
func TestReceiverGoesOnAfterReadError(t *testing.T) {
	sink := &captureSink{}
	recv, err := NewReceiver(tmpSocketPath(t), sink)
	if err != nil {
		t.Fatal(err)
	}
	var failed atomic.Bool
	recv.reader.Recvmsg = func(fd int, p, oob []byte, flags int) (int, int, int, unix.Sockaddr, error) {
		if failed.CompareAndSwap(false, true) {
			return 0, 0, 0, nil, unix.ENOMEM
		}
		return unix.Recvmsg(fd, p, oob, flags)
	}
	recv.Run(context.Background())
	t.Cleanup(func() { recv.Stop() })
	c, err := net.Dial("unixgram", recv.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(`{"ts":1,"msg":"after the error","unit":"u"}`)); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); sink.len() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the event after a failed read was not read")
		}
	}
	if !failed.Load() {
		t.Error("no read failed: the test proves nothing")
	}
}
