package shutdown

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// PID 1's event loop reads these files itself, so a FIFO in the place of
// one must not hold it: a plain open waits for a writer.
func TestStatusFilesThatAreFIFOs(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	withPowerStatusPaths(t, fifo)
	for name, read := range map[string]func(){
		"power status": func() {
			if s := ReadPowerStatus(); s != PowerFailing {
				t.Errorf("power status of a FIFO = %q, want failing", s)
			}
		},
		"shutdown.allow": func() {
			if users, err := LoadShutdownAllow(fifo); err == nil {
				t.Errorf("shutdown.allow: a FIFO was read: %q", users)
			}
		},
	} {
		done := make(chan struct{})
		go func() { defer close(done); read() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: the open of a FIFO blocks", name)
			if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				w.Close() // lets the reader go
			}
			<-done
		}
	}
}

// A FIFO in the first place does not hide a status in the next one.
func TestPowerStatusPassesOverFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo, file := filepath.Join(dir, "fifo"), filepath.Join(dir, "powerstatus")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if err := os.WriteFile(file, []byte("O"), 0o644); err != nil {
		t.Fatal(err)
	}
	withPowerStatusPaths(t, fifo, file)
	got := make(chan PowerState, 1)
	go func() { got <- ReadPowerStatus() }()
	select {
	case s := <-got:
		if s != PowerOK {
			t.Errorf("status = %q, want ok", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the open of a FIFO blocks")
	}
}
