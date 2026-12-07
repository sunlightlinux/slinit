package service

import (
	"fmt"
	"testing"
)

func TestUIDPoolDefaultsToSystemdRange(t *testing.T) {
	p := NewUIDPool(0, 0)
	min, max := p.Range()
	if min != 61184 || max != 65519 {
		t.Errorf("default range: got [%d,%d] want [61184,65519]", min, max)
	}
}

// Three services fill a three-UID pool with three distinct UIDs: a
// name whose hashed UID is taken falls back to the smallest free one.
func TestUIDPoolAllocateSequential(t *testing.T) {
	p := NewUIDPool(100, 102)
	seen := map[uint32]bool{}
	for _, n := range []string{"svc-a", "svc-b", "svc-c"} {
		uid, err := p.Allocate(n)
		if err != nil {
			t.Fatalf("alloc %s: %v", n, err)
		}
		if uid < 100 || uid > 102 || seen[uid] {
			t.Errorf("%s: got %d; want a free UID in 100..102", n, uid)
		}
		seen[uid] = true
	}
}

func TestUIDPoolExhaustion(t *testing.T) {
	p := NewUIDPool(100, 101)
	if _, err := p.Allocate("svc-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Allocate("svc-b"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Allocate("svc-c"); err == nil {
		t.Error("expected exhausted error")
	}
}

func TestUIDPoolReleaseAndReuse(t *testing.T) {
	p := NewUIDPool(100, 101)
	a, _ := p.Allocate("svc-a")
	b, _ := p.Allocate("svc-b")
	if _, err := p.Allocate("svc-c"); err == nil {
		t.Fatal("expected exhausted")
	}
	p.Release(a)
	c, err := p.Allocate("svc-c")
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	if c != a {
		t.Errorf("expected reuse of released UID %d, got %d", a, c)
	}
	_ = b
}

func TestUIDPoolReleaseUnknownIsNoOp(t *testing.T) {
	p := NewUIDPool(100, 101)
	p.Release(999) // not allocated; must not panic
	if p.InUse(999) {
		t.Error("released UID still tracked")
	}
}

func TestUIDPoolOwnerTracking(t *testing.T) {
	p := NewUIDPool(100, 101)
	a, _ := p.Allocate("my-svc")
	if owner := p.Owner(a); owner != "my-svc" {
		t.Errorf("owner: got %q want %q", owner, "my-svc")
	}
	if owner := p.Owner(999); owner != "" {
		t.Errorf("owner of free UID: got %q want empty", owner)
	}
}

func TestUIDPoolSwapsMinMax(t *testing.T) {
	// NewUIDPool(max, min) should produce the same range as
	// NewUIDPool(min, max) — swap on construction.
	p := NewUIDPool(102, 100)
	min, max := p.Range()
	if min != 100 || max != 102 {
		t.Errorf("swap: got [%d,%d] want [100,102]", min, max)
	}
}

// --- Integration: dynamic-user allocation through ServiceRecord ---

func TestDynamicUserAllocatesAndReleases(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "dyn")
	set.AddService(svc)

	rec := svc.Record()
	rec.SetDynamicUser(true)

	if err := rec.allocateDynamicUID(); err != nil {
		t.Fatalf("allocate: %v", err)
	}
	uid := rec.DynamicUID()
	if uid == 0 {
		t.Fatal("expected non-zero UID")
	}
	if !set.UIDPool().InUse(uid) {
		t.Error("pool should mark UID as in use")
	}

	// Re-allocate is a no-op when already held.
	if err := rec.allocateDynamicUID(); err != nil {
		t.Fatal(err)
	}
	if rec.DynamicUID() != uid {
		t.Errorf("UID changed on re-allocate: %d -> %d", uid, rec.DynamicUID())
	}

	rec.releaseDynamicUID()
	if rec.DynamicUID() != 0 {
		t.Error("UID should reset to 0 after release")
	}
	if set.UIDPool().InUse(uid) {
		t.Error("pool should release UID")
	}
}

func TestDynamicUserDisabledIsNoOp(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "static")
	set.AddService(svc)

	if err := svc.Record().allocateDynamicUID(); err != nil {
		t.Fatalf("allocate: %v", err)
	}
	if svc.Record().DynamicUID() != 0 {
		t.Error("dynamic-user=false should not allocate")
	}
}

// A service gets the same UID whatever order the services start in, as
// long as it is free: the one it had last in this pool, else one
// derived from its name (systemd's pick_uid, src/core/dynamic-user.c,
// reuses the directory owner, then hashes the name). Its state
// directory then needs no re-own at start.
func TestUIDPoolPrefersStableUIDPerName(t *testing.T) {
	first := NewUIDPool(100, 199)
	a1, _ := first.Allocate("svc-a")
	second := NewUIDPool(100, 199)
	for _, other := range []string{"svc-x", "svc-y", "svc-z"} {
		if _, err := second.Allocate(other); err != nil {
			t.Fatal(err)
		}
	}
	a2, _ := second.Allocate("svc-a")
	if a1 != a2 {
		t.Errorf("svc-a got %d alone and %d after three others; want the same UID", a1, a2)
	}
	// Last-held wins over the hash: svc-b's directory is owned by the
	// UID it had, not by the one its name hashes to.
	p := NewUIDPool(100, 199)
	h := hashedUID("svc-b", 100, 199)
	occ, err := p.Allocate(ownerFor(t, h))
	if err != nil || occ != h {
		t.Fatalf("occupant got %d (%v); want %d", occ, err, h)
	}
	b, _ := p.Allocate("svc-b")
	if b == h {
		t.Fatalf("svc-b got the taken hashed UID %d", h)
	}
	p.Release(b)
	p.Release(occ)
	if again, _ := p.Allocate("svc-b"); again != b {
		t.Errorf("svc-b got %d after a stop; want its last UID %d back", again, b)
	}
}

// ownerFor returns a name that is not svc-b, to occupy uid h.
func ownerFor(t *testing.T, h uint32) string {
	t.Helper()
	for i := 0; i < 100000; i++ {
		n := fmt.Sprintf("occupant-%d", i)
		if n != "svc-b" && hashedUID(n, 100, 199) == h {
			return n
		}
	}
	t.Skip("no name hashing to the same UID")
	return ""
}

// Root is never handed out, whatever range is asked for.
func TestUIDPoolNeverRoot(t *testing.T) {
	p := NewUIDPool(0, 3)
	if min, _ := p.Range(); min == 0 {
		t.Fatalf("range starts at 0")
	}
	for i := 0; i < 3; i++ {
		if uid, err := p.Allocate(fmt.Sprint("s", i)); err != nil || uid == 0 {
			t.Errorf("allocated %d (%v)", uid, err)
		}
	}
}
