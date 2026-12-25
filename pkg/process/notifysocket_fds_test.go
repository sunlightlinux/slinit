package process

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// The reader does not wait for a descriptor it does not take, nor does Stop
// for one nobody read.
func TestNotifyDoesNotWaitForDescriptors(t *testing.T) {
	l := testNotifyListener(t)
	l.closer.AddPending(unixsock.MaxPendingCloses)
	unixsocktest.Send(t, l.Path(), unix.SOCK_DGRAM, "FDSTORE=1", unixsocktest.SlowToClose(t), unixsocktest.SlowToClose(t))
	sendNotify(t, l.Path(), "READY=1")
	got := make(chan NotifyMessage, 2)
	l.Start(handlerFunc(func(m NotifyMessage, _ []*os.File) { got <- m }))
	unixsocktest.Within(t, 20*time.Second, "both messages", func() {
		if m := <-got; !m.FDsLost {
			t.Errorf("the first message: %+v, want its descriptors lost", m)
		}
		if m := <-got; !m.Ready {
			t.Errorf("the second message: %+v, want READY=1", m)
		}
	})
	l.Stop()

	l = testNotifyListener(t)
	unixsocktest.Send(t, l.Path(), unix.SOCK_DGRAM, "FDSTORE=1", unixsocktest.SlowToClose(t))
	start := time.Now()
	l.Stop()
	if d := time.Since(start); d >= notifyStopWait {
		t.Errorf("Stop took %v", d)
	}
}

type handlerFunc func(NotifyMessage, []*os.File)

func (f handlerFunc) OnNotify(m NotifyMessage, fds []*os.File) { f(m, fds) }
