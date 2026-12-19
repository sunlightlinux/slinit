//go:build linux && cgo

package utmp

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Every session is logged out at a shutdown, however many there are: the
// ones past the 256th used to stay, and last(1) showed them as ended by a
// crash. On files of the test's own; nothing is written unless the C
// library took the first of them.
func TestLogoutAllUsersHasNoLimit(t *testing.T) {
	dir := t.TempDir()
	utmpFile, wtmpFile := filepath.Join(dir, "utmp"), filepath.Join(dir, "wtmp")
	for _, f := range []string{utmpFile, wtmpFile} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !setUtmpFile(utmpFile) {
		t.Skip("this C library cannot use another utmp file")
	}
	defer setUtmpFile("/var/run/utmp")
	const sessions = 600
	for i := range sessions {
		CreateEntryMode(fmt.Sprintf("%03x", i), fmt.Sprintf("pts/%d", i), 100000+i, "user")
	}
	if n := len(ListUserTTYs()); n != sessions {
		t.Fatalf("%d sessions in the test's utmp, want %d", n, sessions)
	}
	utmpMu.Lock()
	n := logoutAllUsersLocked(wtmpFile)
	utmpMu.Unlock()
	if n != sessions {
		t.Errorf("logged out %d sessions, want %d", n, sessions)
	}
	if left := len(ListUserTTYs()); left != 0 {
		t.Errorf("%d sessions are still logged in", left)
	}
	u, err := os.Stat(utmpFile)
	if err != nil {
		t.Fatal(err)
	}
	w, err := os.Stat(wtmpFile)
	if err != nil {
		t.Fatal(err)
	}
	if w.Size() != u.Size() {
		t.Errorf("wtmp has %d bytes of logout records, want %d, one for each session", w.Size(), u.Size())
	}
}
