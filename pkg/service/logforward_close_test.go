package service

import (
	"path/filepath"
	"testing"
)

// The reader closes the forwarder at the end of the output, when Close
// may be taking it away already. For the race detector.
func TestLogRotatorCloseAsTheOutputEnds(t *testing.T) {
	rx, dest := listenUDP(t)
	defer rx.Close()
	path := filepath.Join(t.TempDir(), "log")
	for range 4000 {
		fw, err := NewSyslogForwarder(dest, "rfc3164", 3, "app", "svc", &syslogTestLogger{})
		if err != nil {
			t.Fatal(err)
		}
		lr, err := NewLogRotator(LogRotatorConfig{FilePath: path, ServiceName: "svc", Forwarder: fw})
		if err != nil {
			t.Fatal(err)
		}
		w, err := lr.CreatePipe()
		if err != nil {
			t.Fatal(err)
		}
		lr.StartReader()
		w.Close()
		for running := true; running; { // then Close no longer waits for the reader
			lr.mu.Lock()
			running = lr.running
			lr.mu.Unlock()
		}
		lr.Close()
		if fw.conn.Load() != nil {
			t.Fatal("the UDP socket is still open")
		}
	}
}
