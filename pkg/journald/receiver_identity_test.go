package journald

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

type identitySink struct {
	mu       sync.Mutex
	n, wrong int
}

func (s *identitySink) Handle(e *journal.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n++; e.Unit != "u" {
		s.wrong++
	}
	return nil
}
func (*identitySink) Close() error { return nil }

// A datagram sent the moment the socket is bound has its sender's
// credentials. The socket asked for them after the bind, and one that came
// first was stored as an unknown sender's.
func TestReceiverKnowsTheFirstSender(t *testing.T) {
	if err := journal.InitIDs("h"); err != nil {
		t.Skip(err)
	}
	p := tmpSocketPath(t)
	data, err := (&journal.Event{Ts: 1, Mts: 1, Msg: "m", Unit: "u", Prio: journal.PriorityInfo}).MarshalJSONL()
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if c, err := net.Dial("unixgram", p); err == nil {
					c.SetWriteDeadline(time.Now().Add(10 * time.Millisecond))
					c.Write(data)
					c.Close()
				}
			}
		})
	}
	sink := &identitySink{}
	for range 200 {
		r, err := NewReceiver(p, sink)
		if err != nil {
			t.Fatal(err)
		}
		r.Run(t.Context())
		time.Sleep(time.Millisecond)
		r.Stop()
	}
	close(stop)
	wg.Wait()
	if sink.n == 0 || sink.wrong != 0 {
		t.Errorf("%d of %d events lost their sender", sink.wrong, sink.n)
	}
}
