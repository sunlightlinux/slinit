package statefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if _, err := Read(path, 8); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: %v, want ErrNotExist", err)
	}
	for _, c := range []struct {
		content string
		ok      bool
	}{{"", true}, {"12345678", true}, {"123456789", false}, {strings.Repeat("x", 1<<20), false}} {
		if err := os.WriteFile(path, []byte(c.content), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := Read(path, 8)
		if (err == nil) != c.ok || c.ok && string(got) != c.content {
			t.Errorf("%d bytes: %q, %v", len(c.content), got, err)
		}
	}
	if _, err := Read(dir, 8); err == nil {
		t.Error("a directory was read")
	}
	if err := os.WriteFile(path, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("f", link); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(link, 8); err != nil || string(got) != "ok" {
		t.Errorf("link: %q, %v", got, err)
	}
}

func TestReadDoesNotWaitForAFifo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Read(path, 8)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO was read as a file")
		}
	case <-time.After(10 * time.Second):
		if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			f.Close() // lets the open finish
		}
		t.Fatal("Read waits for a writer")
	}
}

func TestCommit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func() (*os.File, error) {
		f, err := os.CreateTemp(dir, "tmp")
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString("new")
		return f, Commit(f, path)
	}
	content := func() string {
		b, _ := os.ReadFile(path)
		return string(b)
	}

	// A disk that is full or fails says so at the fsync.
	restore := SetSyncHook(func(*os.File) error { return syscall.EIO })
	f, err := write()
	restore()
	if !errors.Is(err, syscall.EIO) || content() != "old" {
		t.Errorf("after a failed fsync: error %v, content %q, want EIO and the old content", err, content())
	}
	if _, err := os.Lstat(f.Name()); !os.IsNotExist(err) {
		t.Errorf("the temporary file is left: %v", err)
	}

	// The data before the rename, the directory after it.
	var synced []string
	restore = SetSyncHook(func(f *os.File) error {
		synced = append(synced, f.Name()+" "+content())
		return nil
	})
	f, err = write()
	restore()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{f.Name() + " old", dir + " new"}
	if len(synced) != 2 || synced[0] != want[0] || synced[1] != want[1] {
		t.Errorf("synced %q, want %q", synced, want)
	}
}

// Without fsync on its file system a record is still written, as it was
// before there was a sync at all.
func TestCommitWithoutFsync(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EINVAL, syscall.ENOTSUP} {
		path := filepath.Join(t.TempDir(), "f")
		f, err := os.CreateTemp(filepath.Dir(path), "tmp")
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString("new")
		noted := ""
		SetUnsyncedNote(func(path string, err error) { noted = path })
		restore := SetSyncHook(func(f *os.File) error {
			return &os.PathError{Op: "sync", Path: f.Name(), Err: errno}
		})
		err = Commit(f, path)
		restore()
		unsyncedNote.Store(nil)
		if b, _ := os.ReadFile(path); err != nil || string(b) != "new" {
			t.Errorf("%v: Commit = %v, content %q, want the new content", errno, err, b)
		}
		if noted != path {
			t.Errorf("%v: noted %q, want %s", errno, noted, path)
		}
	}
}

// Settle sees a sync that does not return, and its end.
func TestSettle(t *testing.T) {
	if !Settle(0) {
		t.Fatal("not settled with nothing under way")
	}
	hold, in := make(chan struct{}), make(chan struct{})
	defer SetSyncHook(func(*os.File) error { close(in); <-hold; return nil })()
	done := make(chan struct{})
	dir := t.TempDir()
	go func() { SyncDir(dir); close(done) }()
	<-in
	if Settle(time.Millisecond) {
		t.Error("settled beside a sync that does not return")
	}
	settled := make(chan bool, 1)
	go func() { settled <- Settle(30 * time.Second) }()
	close(hold)
	if !<-settled {
		t.Error("not settled after its end")
	}
	<-done
}
