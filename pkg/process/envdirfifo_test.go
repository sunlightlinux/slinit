package process

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO where the env-dir was does not hold up its reader, PID 1. On
// this line ReadEnvDir reads through os.ReadDir, which opens with
// O_DIRECTORY; this pins that.
func TestEnvDirFIFODoesNotBlock(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "env")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ReadEnvDir(fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("error %v, want ENOTDIR", err)
		}
	case <-time.After(10 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			f.Close() // lets the reader go
		}
		<-done
		t.Fatal("the read blocked on a FIFO")
	}
}
