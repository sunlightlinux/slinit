package process

import (
	"os"
	"path/filepath"
	"testing"
)

// A service in a subdirectory, "web/api", has its credentials directory in
// one called "web", which its run-as user must be able to pass through.
func TestCredentialsDirParentsAreTraversable(t *testing.T) {
	for _, left := range []bool{false, true} {
		root := filepath.Join(t.TempDir(), "credentials")
		dir := filepath.Join(root, "web", "deep", "api")
		if left { // by an older slinit
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := makeCredentialsDir(root, dir); err != nil {
			t.Fatal(err)
		}
		for d := filepath.Dir(dir); len(d) >= len(root); d = filepath.Dir(d) {
			fi, err := os.Stat(d)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm()&0o011 != 0o011 {
				t.Errorf("left over %v: %s is %#o, which the service's user cannot pass through", left, d, fi.Mode().Perm())
			}
		}
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("left over %v: %s is %v, %v; want 0700", left, dir, fi.Mode(), err)
		}
	}
}

// The end of "web" leaves the credentials of "web/api" alone, and is not
// reported as a failed clean-up for them.
func TestCleanupCredentialsKeepsNestedService(t *testing.T) {
	if !reexecAsRootWithMounts(t) {
		return
	}
	for _, name := range []string{"web/api", "web"} {
		if _, err := SetupCredentials(name, []CredentialSource{{Name: "token", Value: name}}, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := CleanupCredentials("web"); err != nil {
		t.Errorf("cleanup of web: %v", err)
	}
	if b, err := os.ReadFile(CredentialsDir("web/api") + "/token"); err != nil || string(b) != "web/api" {
		t.Errorf("credential of web/api after the end of web: %q, %v", b, err)
	}
	if _, err := os.Stat(CredentialsDir("web") + "/token"); err == nil {
		t.Error("credential of web is still there after its end")
	}
	// A failed start clears up in the same way.
	if _, err := SetupCredentials("web", []CredentialSource{{Name: "..", Value: "x"}}, 0, 0); err == nil {
		t.Fatal("a bad credential name was taken")
	}
	if b, err := os.ReadFile(CredentialsDir("web/api") + "/token"); err != nil || string(b) != "web/api" {
		t.Errorf("credential of web/api after a failed start of web: %q, %v", b, err)
	}
	if err := CleanupCredentials("web/api"); err != nil {
		t.Errorf("cleanup of web/api: %v", err)
	}
	if _, err := os.Stat(CredentialsDir("web/api")); !os.IsNotExist(err) {
		t.Errorf("directory of web/api left behind: %v", err)
	}
}
