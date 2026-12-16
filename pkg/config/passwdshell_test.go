package config

import (
	"os"
	"path/filepath"
	"testing"
)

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
