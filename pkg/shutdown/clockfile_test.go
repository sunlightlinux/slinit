package shutdown

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// The clock guard runs before anything else is up: what a crash or a hand
// left in the file's place, or at the temporary name, must neither hold it
// nor pass without a word.
func TestClockGuardGoesOnWithAnUnusableFile(t *testing.T) {
	path, set := clockScratch(t)
	oldFloor := clockFloor
	t.Cleanup(func() { clockFloor = oldFloor })
	clockFloor = time.Now().Add(24 * time.Hour).Truncate(time.Second)
	for _, c := range []struct {
		name string
		make func(string) error
		said bool
	}{
		{"none", func(string) error { return nil }, false},
		{"empty", func(p string) error { return os.WriteFile(p, nil, 0o644) }, true},
		{"zeros", func(p string) error { return os.WriteFile(p, make([]byte, 11), 0o644) }, true},
		{"huge", func(p string) error { return os.WriteFile(p, bytes.Repeat([]byte("1"), 1<<20), 0o644) }, true},
		{"directory", func(p string) error { return os.Mkdir(p, 0o755) }, true},
		{"fifo", func(p string) error { return syscall.Mkfifo(p, 0o600) }, true},
	} {
		dir := filepath.Dir(path)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{path, path + ".tmp"} {
			if err := c.make(p); err != nil {
				t.Fatal(err)
			}
		}
		*set = nil
		var out bytes.Buffer
		logger := logging.New(logging.LevelWarn)
		logger.SetOutput(&out)
		done := make(chan struct{})
		go func() {
			ClockGuard(logger)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			for _, p := range []string{path, path + ".tmp"} {
				if f, err := os.OpenFile(p, os.O_RDWR, 0); err == nil {
					defer f.Close() // lets the open finish
				}
			}
			t.Fatalf("%s: the clock guard does not return", c.name)
		}
		if len(*set) != 1 || !(*set)[0].Equal(clockFloor) {
			t.Errorf("%s: clock set to %v, want the floor", c.name, *set)
		}
		if said := strings.Contains(out.String(), "saved clock"); said != c.said {
			t.Errorf("%s: said %v, want %v: %q", c.name, said, c.said, out.String())
		}
		if c.name == "directory" {
			continue // nothing can replace it
		}
		if _, err := readClockTimestamp(); err != nil {
			t.Errorf("%s: no good file after the correction: %v", c.name, err)
		}
	}
}

// The file written after a correction replaces the good one, so it is on
// the disk before it does. The one of the shutdown is left to the sync that
// follows: an fsync past the write's own limit would be taken for a dead
// disk.
func TestClockFileIsSyncedAtBootOnly(t *testing.T) {
	path, _ := clockScratch(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	old := strconv.FormatInt(time.Now().Add(48*time.Hour).Unix(), 10)
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	var atSync []string
	defer statefile.SetSyncHook(func(f *os.File) error {
		b, _ := os.ReadFile(path)
		atSync = append(atSync, filepath.Base(f.Name())+" "+string(b))
		return nil
	})()
	ClockGuard(clockTestLogger())
	if len(atSync) == 0 || atSync[0] != "clock.tmp "+old {
		t.Errorf("synced %q, want the new file first, the old one still in place", atSync)
	}
	atSync = nil
	if err := WriteClockTimestamp(); err != nil {
		t.Fatal(err)
	}
	if len(atSync) != 0 {
		t.Errorf("the shutdown's write syncs: %q", atSync)
	}
}
