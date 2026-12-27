package checkpath

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/internal/safepath"
)

// A file whose name went between the open and the look at it has one name
// left, elsewhere: it is not changed, in a directory others can write.
func TestApplyNameGoneBeforeTheLook(t *testing.T) {
	saved := safepath.HardlinksProtected
	t.Cleanup(func() { safepath.HardlinksProtected, afterOpenHook = saved, nil })
	safepath.HardlinksProtected = func() bool { return false }
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	other, name := filepath.Join(t.TempDir(), "other"), filepath.Join(dir, "name")
	if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, name); err != nil {
		t.Skip(err)
	}
	afterOpenHook = func() { os.Remove(name) }
	if _, err := Apply(Spec{Path: name, Type: TypeFile, Mode: 0o644, Truncate: true, Owner: Owner{-1, -1}}); err == nil {
		t.Error("no error, want a refusal")
	}
	if b, _ := os.ReadFile(other); string(b) != "keep" {
		t.Errorf("the other file now holds %q", b)
	}
	if fi, err := os.Stat(other); err != nil || fi.Mode() != 0o600 {
		t.Errorf("the other file is now %v (%v)", fi.Mode(), err)
	}

	// One made, and one changed, this moment is no reason to refuse.
	afterOpenHook = nil
	for _, mode := range []os.FileMode{0o640, 0o600} {
		if _, err := Apply(Spec{Path: name, Type: TypeFile, Mode: mode, Truncate: true, Owner: Owner{-1, -1}}); err != nil {
			t.Fatal(err)
		}
	}
}

// In a directory nobody else can write there is nothing to look for, so
// files changed all the time do not use up the time there is for looking.
func TestApplyChangingFileInOwnDirectory(t *testing.T) {
	saved := safepath.HardlinksProtected
	t.Cleanup(func() { safepath.HardlinksProtected, afterOpenHook = saved, nil })
	safepath.HardlinksProtected = func() bool { return false }
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "name")
	afterOpenHook = func() { os.Chmod(name, 0o600) } // sets the change time
	for i := 0; i < 1100; i++ {
		if _, err := Apply(Spec{Path: name, Type: TypeFile, Mode: 0o600, Owner: Owner{-1, -1}}); err != nil {
			t.Fatalf("file %d: %v", i, err)
		}
	}
}

// With fs.protected_hardlinks on, a name that goes is no reason to refuse:
// no such link can have been a user's.
func TestApplyNameGoneWithHardlinksProtected(t *testing.T) {
	saved := safepath.HardlinksProtected
	t.Cleanup(func() { safepath.HardlinksProtected, afterOpenHook = saved, nil })
	safepath.HardlinksProtected = func() bool { return true }
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	other, name := filepath.Join(t.TempDir(), "other"), filepath.Join(dir, "name")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, name); err != nil {
		t.Skip(err)
	}
	afterOpenHook = func() { os.Remove(name) }
	if _, err := Apply(Spec{Path: name, Type: TypeFile, Mode: 0o640, Owner: Owner{-1, -1}}); err != nil {
		t.Error(err)
	}
	if fi, err := os.Stat(other); err != nil || fi.Mode() != 0o640 {
		t.Errorf("the file is now %v (%v), want mode 0640", fi.Mode(), err)
	}
}
