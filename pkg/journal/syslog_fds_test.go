package journal

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

func slowSyslogReader(t *testing.T) (*SyslogReader, *EventBuffer, string) {
	t.Helper()
	InitIDs("testhost")
	buf := NewEventBuffer(64)
	path := filepath.Join(t.TempDir(), "log")
	r, err := NewSyslogReader(NewEmitter(buf, "/dev/null-nope"), path)
	if err != nil {
		t.Fatal(err)
	}
	r.self = -1
	return r, buf, path
}

// The reader does not wait for a descriptor it was sent, taken or not.
func TestSyslogReaderDoesNotWaitForDescriptors(t *testing.T) {
	r, buf, path := slowSyslogReader(t)
	r.closer.AddPending(unixsock.MaxPendingCloses)
	unixsocktest.Send(t, path, unix.SOCK_DGRAM, "<14>app: with", unixsocktest.SlowToClose(t), unixsocktest.SlowToClose(t))
	go r.Run(context.Background())
	sendSyslog(t, path, "<14>app: after")
	unixsocktest.Within(t, 20*time.Second, "both messages", func() {
		for buf.Len() < 2 {
			time.Sleep(time.Millisecond)
		}
	})
	unixsocktest.Within(t, 20*time.Second, "Stop", r.Stop)
}

// Nor does Stop, for one in a message nobody read.
func TestSyslogStopDoesNotWaitForDescriptors(t *testing.T) {
	r, _, path := slowSyslogReader(t)
	read := r.read
	reading, goOn := make(chan struct{}), make(chan struct{})
	r.read = func(b, oob []byte) (int, int, int, error) {
		close(reading)
		<-goOn
		return read(b, oob)
	}
	go r.Run(context.Background())
	<-reading
	unixsocktest.Send(t, path, unix.SOCK_DGRAM, "<14>app: unread", unixsocktest.SlowToClose(t))
	time.AfterFunc(50*time.Millisecond, func() { close(goOn) })
	unixsocktest.Within(t, 20*time.Second, "Stop", r.Stop)
}
