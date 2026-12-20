package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A line that is commented out is no user's, and of two names with one UID the
// first counts, as it does for the other variables.
func TestLookupShellTakesTheUsersLine(t *testing.T) {
	oldPath, oldCache := passwdShellPath, passwdShellCache
	defer func() { passwdShellPath, passwdShellCache = oldPath, oldCache }()
	passwdShellPath = filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(passwdShellPath, []byte("#old:x:1234:1234::/home/old:/bin/old\n"+
		"u:x:1234:1234::/home/u:/bin/ksh\nv:x:1234:1234::/home/v:/bin/zsh\n#w:x:7:7::/:/bin/w\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	passwdShellCache = nil
	for uid, want := range map[string]string{"1234": "/bin/ksh", "7": ""} {
		if got := lookupShell(uid); got != want {
			t.Errorf("shell of %s = %q, want %q", uid, got, want)
		}
	}
	if got := passwdShell(1234); got != "/bin/ksh" {
		t.Errorf("shell of the scope's user = %q, want /bin/ksh", got)
	}
}

// A password file that could not be read once is read again: the empty
// result was kept, and services had no SHELL until a reboot.
func TestLookupShellReadsAgain(t *testing.T) {
	oldPath, oldCache := passwdShellPath, passwdShellCache
	defer func() { passwdShellPath, passwdShellCache = oldPath, oldCache }()
	passwdShellPath = filepath.Join(t.TempDir(), "passwd")
	passwdShellCache = nil
	if got := lookupShell("1234"); got != "" {
		t.Fatalf("setup: shell = %q from a missing file", got)
	}
	if err := os.WriteFile(passwdShellPath, []byte("u:x:1234:1234::/home/u:/bin/ksh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lookupShell("1234"); got != "/bin/ksh" {
		t.Errorf("shell = %q once the file can be read, want /bin/ksh", got)
	}
}
