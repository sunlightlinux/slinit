package pathwatch

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO in the place of a directory does not block.
func TestDirIsEmptyFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "d")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := dirIsEmpty(fifo); !missing(err) {
			t.Errorf("error %v, want one that says no directory is there", err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			f.Close() // lets the reader go
		}
		<-done
		t.Fatal("blocked on a FIFO")
	}
}
