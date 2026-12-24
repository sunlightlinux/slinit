package service

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/statefile"
)

// A stamp renamed into place before its data is on the disk is an empty
// file after a power cut, and the job missed meanwhile is not caught up.
func TestStampIsOnDiskBeforeItsName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calendar", "job")
	old := time.Now().Add(-time.Hour)
	if err := writeStamp(path, old); err != nil {
		t.Fatal(err)
	}
	var synced []string // guarded by the order: writeStamp calls it here
	restore := statefile.SetSyncHook(func(f *os.File) error {
		if filepath.Dir(f.Name()) != filepath.Dir(path) {
			return f.Sync() // the directory, or another test's stamp
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			return err
		}
		synced = append(synced, string(b))
		if last, ok := readStamp(path); !ok || !last.Equal(old) {
			t.Errorf("the name has the new data before it is synced: %v, %v", last, ok)
		}
		return nil
	})
	defer restore()
	now := time.Now()
	if err := writeStamp(path, now); err != nil {
		t.Fatal(err)
	}
	if want := now.Format(time.RFC3339Nano) + "\n"; !slices.Equal(synced, []string{want}) {
		t.Errorf("synced %q, want %q", synced, want)
	}
	if last, ok := readStamp(path); !ok || !last.Equal(now) {
		t.Errorf("read back %v, %v, want %v", last, ok, now)
	}
}

// What a crash or a hand can leave in a stamp's place is no record, and is
// said, where a stamp that was never made is not worth a word.
func TestUnusableStampIsSaid(t *testing.T) {
	dir := withCronPersistDir(t)
	set, logger := newTestSet()
	path := cronStampPath("job")
	for _, c := range []struct {
		name string
		make func() error
		said bool
	}{
		{"none", func() error { return nil }, false},
		{"empty", func() error { return os.WriteFile(path, nil, 0o600) }, true},
		{"zeros", func() error { return os.WriteFile(path, make([]byte, 36), 0o600) }, true},
		{"huge", func() error { return os.WriteFile(path, make([]byte, 1<<20), 0o600) }, true},
		{"directory", func() error { return os.Mkdir(path, 0o700) }, true},
		{"fifo", func() error { return syscall.Mkfifo(path, 0o600) }, true},
	} {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := c.make(); err != nil {
			t.Fatal(err)
		}
		before := len(logger.errors)
		done := make(chan bool, 1)
		go func() {
			_, ok := set.readNameStamp(cronStampPath, "job")
			done <- ok
		}()
		select {
		case ok := <-done:
			if ok {
				t.Errorf("%s: read as a record", c.name)
			}
		case <-time.After(10 * time.Second):
			if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
				f.Close() // lets the open finish
			}
			t.Fatalf("%s: the read does not return (%s)", c.name, dir)
		}
		if said := len(logger.errors) > before; said != c.said {
			t.Errorf("%s: logged %v, want %v: %q", c.name, said, c.said, logger.errors[before:])
		}
	}
}
