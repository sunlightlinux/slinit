package journalbin

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A file that is opened again is marked online on the disk before anything
// is appended: after a power cut that kept the entries and not the header, the
// next writer took it for a closed file and wrote over them.
func TestReopenSyncsTheStateFirst(t *testing.T) {
	defer func(f func(*os.File) error) { syncFile = f }(syncFile)
	path := filepath.Join(t.TempDir(), "a.journal")
	w, err := NewWriter(path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(tornEvent(1, "m")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// A sync that fails leaves the file closed.
	syncFile = func(*os.File) error { return syscall.EIO }
	if _, err := NewWriter(path, "", ""); !errors.Is(err, syscall.EIO) {
		t.Fatalf("opened with a sync that fails: %v", err)
	}

	var synced []byte
	syncFile = func(*os.File) (err error) {
		synced, err = os.ReadFile(path)
		return err
	}
	w, err = NewWriter(path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if synced == nil {
		t.Fatal("the header was not synced")
	}
	if h, err := DecodeHeader(synced); err != nil || h.State != StateOnline {
		t.Errorf("synced with state %v, %v, want online", h, err)
	}
}
