package metrics

import (
	"net"
	"net/http"
	"syscall"
	"testing"
)

// shortListener has no descriptor for its first few connections.
type shortListener struct {
	net.Listener
	fail int
}

func (l *shortListener) Accept() (net.Conn, error) {
	if l.fail > 0 {
		l.fail--
		return nil, &net.OpError{Op: "accept", Net: "tcp", Err: syscall.EMFILE}
	}
	return l.Listener.Accept()
}

// Running out of descriptors for a moment ended the metrics listener for
// the rest of the boot. It must go on, and say so once; closing it still
// ends Serve.
func TestServeOutlivesFailedAccept(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	logged := 0 // by Serve's goroutine, read once it is done
	done := make(chan struct{})
	go func() {
		defer close(done)
		Serve(&shortListener{ln, 3}, testSet(t), "test", func(string, ...any) { logged++ })
	}()
	resp, err := http.Get("http://" + ln.Addr().String() + "/metrics")
	if err != nil {
		t.Errorf("scrape after the failed accepts: %v", err)
	} else {
		resp.Body.Close()
	}
	http.DefaultClient.CloseIdleConnections()
	ln.Close()
	<-done
	if logged != 1 {
		t.Errorf("logged %d times, want once", logged)
	}
}
