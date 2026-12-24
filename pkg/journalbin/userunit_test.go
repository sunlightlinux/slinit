package journalbin

import (
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The mark of a user instance's unit survives the binary format, and a
// client's field of the same name is not taken for it.
func TestWriterKeepsUserUnit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "u.journal")
	w, err := NewWriter(path, testBootID, testMachineID)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range []*journal.Event{
		{Msg: "user", Unit: "web", UserUnit: "web"},
		{Msg: "system", Unit: "web", Fields: map[string]string{"_SLINIT_USER_UNIT": "web"}},
	} {
		e.Ts, e.Mts, e.BootID, e.Prio = int64(i+1)*1_000_000, int64(i+1)*1_000_000, testBootID, journal.PriorityInfo
		if _, err := w.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := map[string]string{}
	if err := r.Iter(func(e *journal.Event) bool { got[e.Msg] = e.Unit + "/" + e.UserUnit; return true }); err != nil {
		t.Fatal(err)
	}
	if got["user"] != "web/web" || got["system"] != "web/" {
		t.Errorf("read back %q; want web/web for the user's and web/ for the system's", got)
	}
}
