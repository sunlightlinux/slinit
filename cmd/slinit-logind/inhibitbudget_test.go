package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The state files are in /run, a tmpfs any user's locks would fill:
// who and why may be 4096 bytes each, which JSON escapes up to sixfold.
// Each uid's persisted state is held to a budget; past it a lock is
// still granted, held in memory as before the store existed.

func persisted(dir string, id uint32) bool {
	_, err := os.Stat(filepath.Join(dir, inhibitStateName(id)))
	return err == nil
}

func TestInhibitorStoreBudgetPerUID(t *testing.T) {
	ctl := strings.Repeat("\x01", inhibitStringMax) // escapes to \u0001
	dir := storeDir(t)
	r := openedStore(t, dir)

	// One worst-case lock: measure what it costs.
	c0, in0, err := r.add("sleep", ctl, ctl, "block", 1000, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c0.Close()
	fi, err := os.Stat(filepath.Join(dir, inhibitStateName(in0.ID)))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("worst-case state file: %d bytes", fi.Size())
	if fi.Size() > inhibitStateMax {
		t.Fatalf("a lock Inhibit allows writes %d bytes, past what load reads (%d)", fi.Size(), inhibitStateMax)
	}

	prev := inhibitStoreBudgetPerUID
	inhibitStoreBudgetPerUID = int(fi.Size()) * 2
	t.Cleanup(func() { inhibitStoreBudgetPerUID = prev })

	c1, in1, err := r.add("sleep", ctl, ctl, "block", 1000, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	c2, in2, err := r.add("sleep", ctl, ctl, "block", 1000, 1)
	if err != nil {
		t.Fatalf("a lock past the budget was refused: %v", err)
	}
	if !persisted(dir, in1.ID) || persisted(dir, in2.ID) {
		t.Errorf("uid 1000: lock %d persisted %v, lock %d persisted %v; want the budget to stop the third",
			in1.ID, persisted(dir, in1.ID), in2.ID, persisted(dir, in2.ID))
	}
	if len(r.list()) != 3 {
		t.Errorf("%d locks held, want 3: past the budget a lock still holds", len(r.list()))
	}

	// Another user's screen locker is not crowded out.
	c3, in3, err := r.add("sleep", "locker", "lock first", "delay", 2000, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	if !persisted(dir, in3.ID) {
		t.Error("uid 1000 at its budget kept uid 2000's lock from being persisted")
	}

	// Releasing frees budget.
	c2.Close()
	c1.Close()
	waitUntil(t, 2e9, "the releases", func() bool { return len(r.list()) == 2 })
	c4, in4, err := r.add("sleep", ctl, ctl, "block", 1000, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c4.Close()
	if !persisted(dir, in4.ID) {
		t.Error("budget not returned when locks were released")
	}

	// A restart counts what it reloads against the budget.
	crash(r)
	b := openedStore(t, dir)
	b.load()
	c5, in5, err := b.add("sleep", ctl, ctl, "block", 1000, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c5.Close()
	if persisted(dir, in5.ID) {
		t.Error("after a restart uid 1000 went past its budget")
	}
}
