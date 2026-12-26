package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// load-credential by name: slinit's own credentials, then the stores; one
// that is nowhere is left out and told, and the configured list keeps the
// name for the next start.
func TestResolveInherited(t *testing.T) {
	own, store := t.TempDir(), t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", own)
	t.Setenv("SYSTEM_CREDSTORE", store)
	for p, v := range map[string]string{
		filepath.Join(own, "a"): "own", filepath.Join(store, "a"): "store", filepath.Join(store, "b"): "store",
	} {
		if err := os.WriteFile(p, []byte(v), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	in := []CredentialSource{{Name: "v", Value: "x"}, {Name: "a", Inherit: "a"}, {Name: "bb", Inherit: "b"},
		{Name: "c", Inherit: "c"}, {Name: "d", Inherit: "../a"}}
	var absent []string
	out := resolveInherited(in, func(s CredentialSource) { absent = append(absent, s.Name) })
	want := []CredentialSource{{Name: "v", Value: "x"}, {Name: "a", Path: filepath.Join(own, "a")},
		{Name: "bb", Path: filepath.Join(store, "b")}, {Name: "c", Inherit: "c"}, {Name: "d", Inherit: "../a"}}
	for i := range want {
		if out[i] != want[i] {
			t.Errorf("[%d] %+v, want %+v", i, out[i], want[i])
		}
	}
	if got := strings.Join(absent, " "); got != "c d" {
		t.Errorf("absent: %q, want c d", got)
	}
	if in[1].Path != "" || in[1].Inherit != "a" {
		t.Errorf("the configured list was changed: %+v", in[1])
	}
}

func TestSetupCredentialsSkipsAbsentInherited(t *testing.T) {
	if !reexecAsRootWithMounts(t) {
		return
	}
	dir, err := SetupCredentials("inherit", []CredentialSource{
		{Name: "a", Value: "default"}, {Name: "a", Inherit: "a"}, {Name: "gone", Inherit: "gone"}}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer CleanupCredentials("inherit")
	if b, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || string(b) != "default" {
		t.Errorf("a = %q, %v; want the set-credential", b, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "gone")); !os.IsNotExist(err) {
		t.Errorf("gone: %v, want no such file", err)
	}
}

// The machine's credentials become slinit's own, once: the directory is
// still there after a soft reboot and is taken as it is. Nothing goes in
// the environment, which services inherit.
func TestImportSystemCredentials(t *testing.T) {
	if !reexecAsRootWithMounts(t) {
		return
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	os.Unsetenv("CREDENTIALS_DIRECTORY")
	t.Cleanup(func() { _ = CleanupCredentials("@system"); systemCredentialsDir = "" })

	calls := 0
	give := func(v string) func() []CredentialSource {
		return func() []CredentialSource {
			calls++
			if v == "" {
				return nil
			}
			return []CredentialSource{{Name: "tok", Value: v}}
		}
	}
	if err := ImportSystemCredentials(give("")); err != nil || ReceivedCredentialsDir() != "" {
		t.Errorf("none given: %v, dir %q", err, ReceivedCredentialsDir())
	}
	if err := ImportSystemCredentials(give("one")); err != nil {
		t.Fatal(err)
	}
	dir := ReceivedCredentialsDir()
	if dir != "/run/credentials/@system" {
		t.Fatalf("dir %q", dir)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("dir: %v, %v; want 0700", fi, err)
	}
	if _, set := os.LookupEnv("CREDENTIALS_DIRECTORY"); set {
		t.Error("$CREDENTIALS_DIRECTORY is set in slinit's environment")
	}
	// The next image starts with the variable of this package empty.
	systemCredentialsDir = ""
	if err := ImportSystemCredentials(give("two")); err != nil || calls != 2 {
		t.Errorf("second import: %v, %d calls, want 2", err, calls)
	}
	if b, _ := os.ReadFile(filepath.Join(ReceivedCredentialsDir(), "tok")); string(b) != "one" {
		t.Errorf("tok = %q, want one", b)
	}
	// What started slinit gave it some: those are the ones.
	t.Setenv("CREDENTIALS_DIRECTORY", "/elsewhere")
	if err := ImportSystemCredentials(give("three")); err != nil || calls != 2 || ReceivedCredentialsDir() != "/elsewhere" {
		t.Errorf("with $CREDENTIALS_DIRECTORY: %v, %d calls, dir %q", err, calls, ReceivedCredentialsDir())
	}
}
