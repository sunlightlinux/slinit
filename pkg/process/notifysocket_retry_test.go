package process

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type notifyChan chan NotifyMessage

func (c notifyChan) OnNotify(msg NotifyMessage, _ []*os.File) { c <- msg }

// One failed read ended the reader: the service's READY=1 and WATCHDOG=1
// were never seen again.
func TestNotifyReaderGoesOnAfterAnError(t *testing.T) {
	dir, err := os.MkdirTemp("", "n") // a short path, for the socket
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	l := &NotifySocketListener{path: path, conn: conn, stopCh: make(chan struct{})}
	fails := 3
	notifyRecvmsg = func(fd int, p, oob []byte, flags int) (int, int, int, unix.Sockaddr, error) {
		if fails > 0 {
			fails--
			return 0, 0, 0, nil, unix.ENOMEM
		}
		return unix.Recvmsg(fd, p, oob, flags)
	}
	notifyRetryDelay = time.Millisecond
	defer func() { notifyRecvmsg, notifyRetryDelay = unix.Recvmsg, 100*time.Millisecond }()

	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("READY=1")); err != nil {
		t.Fatal(err)
	}
	got := make(notifyChan, 1)
	l.Start(got)
	defer l.Stop()
	select {
	case msg := <-got:
		if !msg.Ready {
			t.Errorf("got %+v, want READY=1", msg)
		}
	case <-time.After(20 * time.Second):
		t.Error("the message was not read after a failed read")
	}
}
