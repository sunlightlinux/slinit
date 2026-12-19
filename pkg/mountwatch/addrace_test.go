package mountwatch

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A file system mounted between Add's look at the table and the next one,
// which the loop takes as what was there all along when the first service
// registers, was seen by neither: the service waiting for it never
// started.
func TestMountRightAfterAddsLookIsNotMissed(t *testing.T) {
	table := filepath.Join(t.TempDir(), "mountinfo")
	const root = "25 1 0:30 / / rw shared:1 - ext4 ext4 rw\n"
	const data = "36 25 0:31 / /data rw shared:1 - tmpfs tmpfs rw\n"
	if err := os.WriteFile(table, []byte(root), 0o644); err != nil {
		t.Fatal(err)
	}
	old := mountInfoPath
	mountInfoPath = table
	t.Cleanup(func() { mountInfoPath = old })

	w, err := New(testLogger{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	var reads atomic.Int32
	w.onRead = func() {
		if reads.Add(1) == 2 { // the loop's first; Add's was before it
			if err := os.WriteFile(table, []byte(root+data), 0o644); err != nil {
				t.Error(err)
			}
		}
	}
	fired := make(chan struct{}, 8)
	if err := w.Add("/data", "svc", func() { fired <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fired:
	case <-time.After(15 * time.Second):
		t.Fatal("/data is mounted and the service was never told")
	}
}
