package journald

import (
	"context"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

type closedSink struct {
	captureSink
	closed chan struct{}
}

func (s *closedSink) Close() error { close(s.closed); return nil }

// The receiver does not wait for a descriptor it was sent, taken or not, and
// its stop closes the sink.
func TestReceiverDoesNotWaitForDescriptors(t *testing.T) {
	sink := &closedSink{closed: make(chan struct{})}
	recv, err := NewReceiver(tmpSocketPath(t), sink)
	if err != nil {
		t.Fatal(err)
	}
	recv.closer.AddPending(unixsock.MaxPendingCloses)
	send := func(msg string, fds ...int) {
		unixsocktest.Send(t, recv.Path(), unix.SOCK_DGRAM, `{"ts":1,"msg":"`+msg+`"}`, fds...)
	}
	send("with", unixsocktest.SlowToClose(t), unixsocktest.SlowToClose(t))
	send("after")
	recv.Run(context.Background())
	unixsocktest.Within(t, 20*time.Second, "both events", func() {
		for sink.len() < 2 {
			time.Sleep(time.Millisecond)
		}
	})
	unixsocktest.Within(t, 20*time.Second, "Stop", func() {
		if err := recv.Stop(); err != nil {
			t.Error(err)
		}
	})
	<-sink.closed
}

// A read loop that does not end does not keep the sink from being closed.
func TestReceiverStopClosesTheSink(t *testing.T) {
	sink := &closedSink{closed: make(chan struct{})}
	recv, err := NewReceiver(tmpSocketPath(t), sink)
	if err != nil {
		t.Fatal(err)
	}
	reading, goOn := make(chan struct{}, 1), make(chan struct{})
	recv.reader.Recvmsg = func(fd int, p, oob []byte, flags int) (int, int, int, unix.Sockaddr, error) {
		reading <- struct{}{}
		<-goOn
		return 0, 0, 0, nil, unix.EAGAIN
	}
	recv.Run(context.Background())
	<-reading
	unixsocktest.Within(t, 20*time.Second, "Stop", func() {
		if recv.Stop() == nil {
			t.Error("Stop says nothing of a socket that is not closed")
		}
	})
	<-sink.closed
	close(goOn)
	recv.wg.Wait()
}
