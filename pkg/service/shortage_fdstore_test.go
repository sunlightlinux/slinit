package service

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// What a service stored is still there after a start that came to no
// process, and reaches the next one.
func TestFDStoreOutlivesFailedStart(t *testing.T) {
	if !reexecWithPrivateRun(t) {
		return
	}
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	svc.SetCommand([]string{"/nonexistent/command"})
	set.AddService(svc)
	rec := svc.Record()
	rec.SetFDStoreMax(2)
	rec.SetFDStorePreserve("yes")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := rec.FDStore().Add(process.FDStoreEntry{Name: "p", File: r}); err != nil {
		t.Fatal(err)
	}
	set.StartService(svc)
	if st := waitState(t, svc, StateStopped, 20*time.Second); st != StateStopped {
		t.Fatalf("state = %v, want STOPPED", st)
	}
	if n := rec.FDStore().Len(); n != 1 {
		t.Fatalf("%d descriptors stored after the failed start, want 1", n)
	}
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatalf("the stored pipe: %v", err)
	}
	// Not preserved, they go with a start that fails.
	rec.SetFDStorePreserve("no")
	set.StartService(svc)
	waitState(t, svc, StateStopped, 20*time.Second)
	if _, err := w.Write([]byte("x")); !errors.Is(err, syscall.EPIPE) {
		t.Errorf("write to the pipe of a store that is not preserved: %v, want EPIPE", err)
	}
}
