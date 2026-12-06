package pathwatch

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// MakeDirectories creates every path but an exists one, with the mode and
// the parents it lacks, as systemd's path_spec_mkdir (mkdir_p) does; one
// it cannot create is reported and the rest still made.
func TestMakeDirectories(t *testing.T) {
	old := unix.Umask(0)
	defer unix.Umask(old)
	root := t.TempDir()
	file := filepath.Join(root, "file")
	os.WriteFile(file, nil, 0o644)
	existing := filepath.Join(root, "have")
	os.Mkdir(existing, 0o700)
	specs := []Spec{
		{Path: filepath.Join(root, "a", "b", "changed"), Trigger: TriggerChanged},
		{Path: filepath.Join(root, "modified"), Trigger: TriggerModified},
		{Path: filepath.Join(root, "q", "queue"), Trigger: TriggerDirNotEmpty},
		{Path: filepath.Join(root, "exists"), Trigger: TriggerExists},
		{Path: filepath.Join(file, "under-a-file"), Trigger: TriggerChanged},
		{Path: existing, Trigger: TriggerChanged},
	}
	errs := MakeDirectories(specs, 0o750)
	if len(errs) != 1 {
		t.Errorf("errors %v, want only the one under a file", errs)
	}
	for _, p := range []string{"a/b/changed", "a/b", "a", "modified", "q/queue", "q"} {
		st, err := os.Stat(filepath.Join(root, p))
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o750 {
			t.Errorf("%s: %v %v, want a directory with mode 0750", p, st, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "exists")); !os.IsNotExist(err) {
		t.Errorf("a PathExists= path was created: %v", err)
	}
	if st, _ := os.Stat(existing); st.Mode().Perm() != 0o700 {
		t.Errorf("an existing directory's mode changed to %o", st.Mode().Perm())
	}
}

// The sticky bit of a mode is kept, as the kernel keeps it for systemd's
// mkdir, the umask is applied, setuid and setgid are not set, and the
// parents are made with the same mode.
func TestMakeDirectoriesSpecialBits(t *testing.T) {
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	for _, tc := range []struct {
		mode uint32
		want os.FileMode
	}{
		{0o1777, 0o755 | os.ModeSticky},
		{0o1770, 0o750 | os.ModeSticky},
		{0o2775, 0o755},
		{0o755, 0o755},
	} {
		root := t.TempDir()
		leaf := filepath.Join(root, "p", "leaf")
		if errs := MakeDirectories([]Spec{{Path: leaf, Trigger: TriggerChanged}}, tc.mode); len(errs) != 0 {
			t.Fatal(errs)
		}
		for _, d := range []string{leaf, filepath.Dir(leaf)} {
			st, err := os.Stat(d)
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Mode() & (os.ModePerm | os.ModeSticky | os.ModeSetgid | os.ModeSetuid); got != tc.want {
				t.Errorf("mode %04o: %s is %v, want %v", tc.mode, d, got, tc.want)
			}
		}
	}
}
