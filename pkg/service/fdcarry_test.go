package service

import (
	"os"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

func storedPipe(t *testing.T) (process.FDStoreEntry, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return process.FDStoreEntry{Name: "l", File: w}, r
}

// Only what a service keeps beyond its stop goes over a soft reboot, and
// of on-success only what is known to have ended well.
func TestPreservedFDs(t *testing.T) {
	set, _ := newTestSet()
	add := func(name, mode string, st ServiceState, store bool) {
		svc := NewInternalService(set, name)
		svc.Record().SetFDStoreMax(2)
		svc.Record().SetFDStorePreserve(mode)
		if store {
			e, _ := storedPipe(t)
			if err := svc.Record().FDStore().Add(e); err != nil {
				t.Fatal(err)
			}
		}
		svc.Record().state.Store(st)
		set.AddService(svc)
	}
	add("yes", "yes", StateStopped, true)
	add("yes-late", "yes", StateStopping, true)
	add("ok", "on-success", StateStopped, true)
	add("ok-late", "on-success", StateStopping, true)
	add("no-late", "no", StateStopping, true)
	add("default-late", "", StateStopping, true)
	add("empty", "yes", StateStopped, false)
	set.AddService(NewInternalService(set, "none"))
	got := set.PreservedFDs()
	if len(got) != 3 || len(got["yes"]) != 1 || len(got["yes-late"]) != 1 || len(got["ok"]) != 1 {
		t.Errorf("PreservedFDs = %v", got)
	}
}

func TestAdoptCarriedFDs(t *testing.T) {
	set, _ := newTestSet()
	keep, _ := storedPipe(t)
	off, offPeer := storedPipe(t)
	gone, gonePeer := storedPipe(t)
	set.SetCarriedFDs(map[string][]process.FDStoreEntry{"keep": {keep}, "off": {off}, "gone": {gone}})

	svc := NewInternalService(set, "keep")
	svc.Record().SetFDStoreMax(1)
	set.AdoptCarriedFDs(svc)
	set.AdoptCarriedFDs(svc) // a second load gets nothing twice
	if e := svc.Record().FDStore().Entries(); len(e) != 1 || e[0] != keep {
		t.Errorf("store = %v", e)
	}
	set.AdoptCarriedFDs(NewInternalService(set, "off")) // no store any more
	if n := set.CarriedFDServices(); len(n) != 1 || n[0] != "gone" {
		t.Errorf("still waiting: %v", n)
	}
	set.DropCarriedFDs("gone")
	for name, peer := range map[string]*os.File{"off": offPeer, "gone": gonePeer} {
		if _, err := peer.Read(make([]byte, 1)); err == nil { // blocks while it is open
			t.Errorf("%s: read something", name)
		}
	}
}

// What no service has taken yet goes on over the next soft reboot, and is
// closed before the exec with the rest.
func TestPreservedFDsNotTakenYet(t *testing.T) {
	set, _ := newTestSet()
	waiting, peer := storedPipe(t)
	set.SetCarriedFDs(map[string][]process.FDStoreEntry{"later": {waiting}})
	if got := set.PreservedFDs(); len(got) != 1 || len(got["later"]) != 1 || got["later"][0] != waiting {
		t.Errorf("PreservedFDs = %v", got)
	}
	set.CloseStoredFDs()
	if _, err := waiting.File.Stat(); err == nil {
		t.Fatal("still open for the exec to close")
	}
	if _, err := peer.Read(make([]byte, 1)); err == nil {
		t.Error("read something")
	}
}
