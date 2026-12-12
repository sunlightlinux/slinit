package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCredentialArgument: f^, F^ and w^ take their content from the
// credential named in the argument, read from $CREDENTIALS_DIRECTORY as
// systemd-tmpfiles' read_credential does (slinit gives a service one with
// load-credential and the like). A credential that was not passed, or no
// directory at all, skips the line; ~^ decodes the credential as Base64.
// Every such line used to be skipped, so systemd's provision.conf
// (f^ /etc/motd.d/50-provision.conf - - - - motd and the like) did
// nothing even with the credential there.
func TestCredentialArgument(t *testing.T) {
	creds := t.TempDir()
	os.WriteFile(filepath.Join(creds, "motd"), []byte("hello\n"), 0o600)
	os.WriteFile(filepath.Join(creds, "b64"), []byte("aGkK"), 0o600)
	t.Setenv("CREDENTIALS_DIRECTORY", creds)
	dir := t.TempDir()
	for _, tc := range []struct{ line, file, want string }{
		{"f^ " + filepath.Join(dir, "a") + " 0644 - - - motd", "a", "hello\n"},
		{"F~^ " + filepath.Join(dir, "b") + " 0644 - - - b64", "b", "hi\n"},
	} {
		e, err := parseLine(tc.line)
		if err != nil {
			t.Fatalf("%s: %v", tc.line, err)
		}
		e.uid, e.gid = -1, -1
		if err := apply(e); err != nil {
			t.Errorf("%s: %v", tc.line, err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, tc.file)); string(b) != tc.want {
			t.Errorf("%s: wrote %q (%v), want %q", tc.line, b, err, tc.want)
		}
	}
	// Not passed: skipped, nothing created.
	e, err := parseLine("f^ " + filepath.Join(dir, "c") + " 0644 - - - nosuch")
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(e); !isSkip(err) {
		t.Errorf("missing credential: %v, want the line skipped", err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	os.Unsetenv("CREDENTIALS_DIRECTORY")
	if e, err = parseLine("f^ " + filepath.Join(dir, "d") + " 0644 - - - motd"); err != nil {
		t.Fatal(err)
	}
	if err := apply(e); !isSkip(err) {
		t.Errorf("no credentials directory: %v, want the line skipped", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "c")); !os.IsNotExist(err) {
		t.Errorf("a skipped line created its file")
	}
	// credential_name_valid: a file name, no ':'.
	for _, bad := range []string{"../motd", "a/b", "a:b", "."} {
		if _, err := parseLine("f^ /x - - - - " + bad); err == nil {
			t.Errorf("credential name %q accepted", bad)
		}
	}
}
