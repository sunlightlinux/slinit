package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Inhibitor locks outlive a restart of the daemon, as systemd-logind's
// do: the client holds the write end of a named FIFO, the state is in a
// file next to it, and a new daemon reopens both (inhibitstore.go).

// storeDir is a store directory that openStore will create.
func storeDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "inhibitors")
}

// openedStore is a registry with its store open on dir.
func openedStore(t *testing.T, dir string) *inhibitRegistry {
	t.Helper()
	r := newInhibitRegistry()
	if err := r.openStore(dir); err != nil {
		t.Fatalf("openStore(%s): %v", dir, err)
	}
	t.Cleanup(r.closeStore)
	return r
}

// crash is the daemon dying: its descriptors close, nothing is cleaned
// up, and the files stay where they are.
func crash(r *inhibitRegistry) {
	r.mu.Lock()
	ins := make([]*inhibitor, 0, len(r.m))
	for _, in := range r.m {
		ins = append(ins, in)
	}
	r.mu.Unlock()
	for _, in := range ins {
		_ = in.ourEnd.Close()
	}
	r.closeStore()
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// The bug: a restart dropped every lock, a screen locker's delay lock
// among them, so the next suspend did not wait for the lock screen.
func TestInhibitorSurvivesRestart(t *testing.T) {
	dir := storeDir(t)
	a := openedStore(t, dir)
	client, in, err := a.add("sleep", "locker", "lock the screen first", "delay", 1000, uint32(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	crash(a)

	b := openedStore(t, dir)
	b.load()
	if n := b.delayCount("sleep"); n != 1 {
		t.Fatalf("after a restart %d delay lock(s) on sleep, want 1", n)
	}
	got := b.list()[0]
	if got.ID != in.ID || got.Who != "locker" || got.Why != "lock the screen first" ||
		got.Mode != "delay" || got.What != "sleep" || got.UID != 1000 || got.PID != uint32(os.Getpid()) {
		t.Errorf("reloaded lock = %+v, want the one taken (%+v)", *got, *in)
	}

	// Still released by the client closing its end.
	client.Close()
	waitUntil(t, 2*time.Second, "the reloaded lock to be released", func() bool {
		return len(b.list()) == 0
	})
	if names := dirNames(t, dir); len(names) != 0 {
		t.Errorf("released lock left %v behind", names)
	}
}

// A lock whose holder let go while the daemon was down is dropped as the
// new one loads, not held until something notices.
func TestInhibitorWithoutWriterDroppedAtLoad(t *testing.T) {
	dir := storeDir(t)
	a := openedStore(t, dir)
	client, _, err := a.add("shutdown", "updater", "installing", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	crash(a)
	client.Close()

	b := openedStore(t, dir)
	b.load()
	if l := b.list(); len(l) != 0 {
		t.Fatalf("a lock nobody holds was loaded: %+v", *l[0])
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Errorf("dropped lock left %v behind", names)
	}
}

// Ids are not reused across a restart: a new lock does not take the
// number, or the files, of one still held.
func TestInhibitorIDsUniqueAcrossRestart(t *testing.T) {
	dir := storeDir(t)
	a := openedStore(t, dir)
	var clients []*os.File
	for i := 0; i < 2; i++ {
		c, _, err := a.add("idle", "x", "y", "block", 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
	}
	defer func() {
		for _, c := range clients {
			c.Close()
		}
	}()
	crash(a)

	b := openedStore(t, dir)
	b.load()
	c, in, err := b.add("idle", "x", "y", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if in.ID <= 2 {
		t.Errorf("new lock after a restart got id %d, already held", in.ID)
	}
	if n := len(b.list()); n != 3 {
		t.Errorf("%d locks held, want 3", n)
	}
}

// The client gets the write end of the FIFO, as from systemd: the lock
// ends when every writer is gone, which the daemon sees as EOF.
func TestInhibitorClientGetsFIFOWriteEnd(t *testing.T) {
	dir := storeDir(t)
	r := openedStore(t, dir)
	client, _, err := r.add("sleep", "x", "y", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	fl, err := unix.FcntlInt(client.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if fl&unix.O_ACCMODE != unix.O_WRONLY {
		t.Errorf("client end open flags %#x, want write-only", fl)
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(client.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFIFO {
		t.Errorf("client end is mode %#o, want a FIFO", st.Mode)
	}
	if st.Mode&0o077 != 0 {
		t.Errorf("FIFO mode %#o is open to others", st.Mode&0o777)
	}

	client.Close()
	waitUntil(t, 2*time.Second, "the lock to be released", func() bool {
		return len(r.list()) == 0
	})
	if names := dirNames(t, dir); len(names) != 0 {
		t.Errorf("released lock left %v behind", names)
	}
}

// The directory is trusted only when it is ours and nobody else may
// write in it; otherwise nothing in it is loaded and nothing is written.
func TestInhibitorStoreRefusesUnsafeDir(t *testing.T) {
	// A store with one lock held, to see whether it is loaded.
	seed := func(t *testing.T) (string, *os.File) {
		dir := storeDir(t)
		a := openedStore(t, dir)
		c, _, err := a.add("sleep", "x", "y", "delay", 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		crash(a)
		return dir, c
	}

	t.Run("world-writable", func(t *testing.T) {
		dir, _ := seed(t)
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		r := newInhibitRegistry()
		if err := r.openStore(dir); err == nil {
			r.closeStore()
			t.Fatal("a world-writable store was accepted")
		}
		r.load()
		if len(r.list()) != 0 {
			t.Error("locks loaded from an untrusted store")
		}
	})
	t.Run("group-writable", func(t *testing.T) {
		dir, _ := seed(t)
		if err := os.Chmod(dir, 0o770); err != nil {
			t.Fatal(err)
		}
		r := newInhibitRegistry()
		if err := r.openStore(dir); err == nil {
			r.closeStore()
			t.Fatal("a group-writable store was accepted")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir, _ := seed(t)
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		r := newInhibitRegistry()
		if err := r.openStore(link); err == nil {
			r.closeStore()
			t.Fatal("a store reached through a symlink was accepted")
		}
	})
	t.Run("other owner", func(t *testing.T) {
		dir, _ := seed(t)
		prev := inhibitStoreOwner
		inhibitStoreOwner = func() int { return os.Geteuid() + 1 }
		t.Cleanup(func() { inhibitStoreOwner = prev })
		r := newInhibitRegistry()
		if err := r.openStore(dir); err == nil {
			r.closeStore()
			t.Fatal("a store owned by someone else was accepted")
		}
	})
	t.Run("0755 from an older version is tightened", func(t *testing.T) {
		dir := storeDir(t)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		openedStore(t, dir)
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("store mode %v, want 0700", fi.Mode().Perm())
		}
	})
}

// What is not a lock this daemon can reload is removed at start.
func TestInhibitorStoreCleansStaleFiles(t *testing.T) {
	dir := storeDir(t)
	r0 := openedStore(t, dir)
	r0.closeStore()

	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fifo := func(name string) {
		if err := unix.Mkfifo(filepath.Join(dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("garbage", "x")
	write("7.json", `{"id":7,"what":"sleep","mode":"block"}`) // no FIFO
	fifo("8.ref")                                             // no state
	write(".#9.tmp", "half written")
	write("10.json", `{"id":10,"what":"sleep","mode":"block","who":"`+strings.Repeat("a", 64<<10)+`"}`)
	fifo("10.ref")
	write("11.json", `{"id":11,"what":"bogus","mode":"block"}`)
	fifo("11.ref")
	write("12.json", `{"id":99,"what":"sleep","mode":"block"}`) // id does not match its name
	fifo("12.ref")
	if err := os.Symlink("/dev/null", filepath.Join(dir, "13.json")); err != nil {
		t.Fatal(err)
	}
	fifo("13.ref")

	r := openedStore(t, dir)
	r.load()
	if l := r.list(); len(l) != 0 {
		t.Errorf("stale files loaded as locks: %+v", *l[0])
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Errorf("stale files left behind: %v", names)
	}
}

// A restart does not load more locks than InhibitorsMax= allows.
func TestInhibitorLoadHonoursLimit(t *testing.T) {
	dir := storeDir(t)
	a := openedStore(t, dir)
	for i := 0; i < 3; i++ {
		c, _, err := a.add("sleep", "x", "y", "block", 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	crash(a)

	b := newInhibitRegistry()
	b.setMax(2)
	if err := b.openStore(dir); err != nil {
		t.Fatal(err)
	}
	defer b.closeStore()
	b.load()
	if n := len(b.list()); n != 2 {
		t.Errorf("%d locks loaded under InhibitorsMax=2", n)
	}
	if n := len(dirNames(t, dir)); n != 4 {
		t.Errorf("%d files left for 2 locks, want 4: %v", n, dirNames(t, dir))
	}
}

// A lock the store has no room for is still given, held in memory, as one
// past its user's budget is: refusing it left a screen locker without its
// delay lock, and the machine slept before the screen was locked.
func TestInhibitorHeldWhenTheStoreFails(t *testing.T) {
	dir := storeDir(t)
	r := openedStore(t, dir)
	// No file can be made in a directory that has been removed, for root
	// either.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	client, in, err := r.add("sleep", "locker", "lock the screen first", "delay", 1000, uint32(os.Getpid()))
	if err != nil {
		t.Fatalf("no lock when its FIFO cannot be made: %v", err)
	}
	if n := r.delayCount("sleep"); n != 1 {
		t.Errorf("%d delay lock(s) on sleep, want 1", n)
	}
	// And it ends when the client lets go of it, as any other.
	_ = client.Close()
	if !settle(func() bool { return r.delayCount("sleep") == 0 }) {
		t.Errorf("lock %d outlives its holder's descriptor", in.ID)
	}
}

// The log says once that locks cannot be saved, not for every lock: a
// program that takes and releases one in a loop would fill it. Once one has
// been saved, the next failure is said again.
func TestStoreFailureLoggedOnce(t *testing.T) {
	dir := storeDir(t)
	r := openedStore(t, dir)
	take := func() {
		client, _, err := r.add("sleep", "locker", "y", "delay", 1000, uint32(os.Getpid()))
		if err != nil {
			t.Fatal(err)
		}
		_ = client.Close()
	}
	gone := func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5; i++ {
			take()
		}
	}
	const said = "will not survive a restart"
	if out := stderrOf(t, gone); strings.Count(out, said) != 1 {
		t.Errorf("5 locks that could not be saved, logged:\n%s", out)
	}
	if err := r.openStore(dir); err != nil {
		t.Fatal(err)
	}
	if out := stderrOf(t, take); out != "" {
		t.Errorf("a lock that was saved, logged:\n%s", out)
	}
	if out := stderrOf(t, gone); strings.Count(out, said) != 1 {
		t.Errorf("failing again, logged:\n%s", out)
	}
}
