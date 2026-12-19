package control

import (
	"bytes"
	"context"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// shortListener has no descriptor for most clients the first n times, then
// closes done.
type shortListener struct {
	net.Listener
	n    int
	done chan struct{}
	stop chan struct{}
}

func (l *shortListener) Accept() (net.Conn, error) {
	if l.n%3 == 0 { // now and then one is free
		l.n--
		c, peer := net.Pipe()
		peer.Close()
		return c, nil
	}
	if l.n--; l.n == 0 {
		close(l.done)
	}
	if l.n <= 0 {
		<-l.stop
		return nil, net.ErrClosed
	}
	return nil, os.NewSyscallError("accept4", syscall.EMFILE)
}

// A client waiting while slinit has no descriptor for it fails every
// accept; one line says so, not one for each, nor one for each time that
// a descriptor came free in between.
func TestAcceptErrorIsLoggedOnce(t *testing.T) {
	for name, loop := range map[string]func(*Server, net.Listener, chan struct{}){
		"control":   (*Server).acceptLoop,
		"read-only": (*Server).roAcceptLoop,
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			log := logging.New(logging.LevelError)
			log.SetOutput(&out)
			s := NewServer(service.NewServiceSet(&testLogger{}), "", log)
			s.ctx = context.Background()
			l := &shortListener{n: 6, done: make(chan struct{}), stop: make(chan struct{})}
			s.wg.Add(1)
			s.acceptWg.Add(1)
			go loop(s, l, l.stop)
			<-l.done
			close(l.stop)
			s.wg.Wait()
			if n := strings.Count(out.String(), "accept error"); n != 1 {
				t.Errorf("logged %d times, want once:\n%s", n, out.String())
			}
		})
	}
}
