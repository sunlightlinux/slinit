package mountwatch

import (
	"os"
	"path/filepath"
	"testing"
)

// A path registered while the mount table could not be read (no
// descriptor left) may be mounted already: the next read answers that.
// Nothing did, and a service waiting for it never started.
func TestAddWhileTheTableIsUnreadable(t *testing.T) {
	table := filepath.Join(t.TempDir(), "mountinfo")
	const line = "36 25 0:31 / /data rw shared:1 - tmpfs tmpfs rw\n"
	if err := os.WriteFile(table, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	old := mountInfoPath
	mountInfoPath = table
	defer func() { mountInfoPath = old }()

	f, err := os.Open(table)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Without New's goroutine: the test is the one that dispatches.
	w := &Watcher{
		logger: testLogger{}, f: f, wake: make(chan struct{}),
		regs: map[string]map[string]func(){}, unchecked: map[string]map[string]bool{},
		known: mountTable{"/data": {"36 0:31 /"}},
	}
	if err := os.Rename(table, table+".away"); err != nil {
		t.Fatal(err)
	}
	fired := map[string]int{}
	add := func(path, id string) error { return w.Add(path, id, func() { fired[id]++ }) }
	for path, id := range map[string]string{"/data": "mounted", "/other": "absent"} {
		if err := add(path, id); err != nil {
			t.Fatalf("Add(%s): %v", path, err)
		}
	}
	if err := add("/data", "removed"); err != nil {
		t.Fatal(err)
	}
	w.Remove("/data", "removed")
	w.dispatch() // still unreadable
	if len(fired) != 0 {
		t.Fatalf("fired %v with the table unreadable", fired)
	}
	if err := os.Rename(table+".away", table); err != nil {
		t.Fatal(err)
	}
	w.dispatch()
	w.dispatch()
	if len(fired) != 1 || fired["mounted"] != 1 {
		t.Errorf("fired %v, want \"mounted\" once", fired)
	}
}
