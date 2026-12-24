package journald

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// Every event had three files of its sender in /proc read, also those of
// PID 1, which sends the output of all services.
func TestSnapshotOfInitIsKeptForAMoment(t *testing.T) {
	defer func(f func(*journal.Event)) { readProc = f; initSnapshot.Store(nil) }(readProc)
	initSnapshot.Store(nil)
	reads, comm := 0, "init"
	readProc = func(e *journal.Event) { reads++; e.Comm, e.Exe, e.Cmdline = comm, "/x", "x y" }
	snap := func(pid int) journal.Event {
		e := journal.Event{Pid: pid, Comm: "forged", Exe: "forged", Cmdline: "forged"}
		snapshotProc(&e)
		return e
	}
	snap(1)
	if initSnapshot.Load() == nil {
		t.Fatal("what was read of PID 1 is not kept")
	}
	at := initSnapshot.Load().at
	initSnapshot.Load().at = at.Add(time.Hour) // the test may be slow
	for range 10 {
		if e := snap(1); e.Comm != "init" || e.Exe != "/x" || e.Cmdline != "x y" {
			t.Fatalf("%+v", e)
		}
	}
	if reads != 1 {
		t.Errorf("/proc/1 read %d times for 11 events", reads)
	}
	// Once it is old it is read anew.
	comm = "slinit"
	initSnapshot.Load().at = at.Add(-initSnapshotAge)
	if e := snap(1); e.Comm != "slinit" {
		t.Errorf("still %q", e.Comm)
	}
	// Another's number may be somebody else's the next moment.
	reads = 0
	snap(2)
	snap(2)
	if reads != 2 {
		t.Errorf("/proc/2 read %d times for 2 events", reads)
	}
}
