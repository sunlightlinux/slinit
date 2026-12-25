package process

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestEnsureServiceDirsCreates verifies a directory (with parents) is
// created at the requested mode.
func TestEnsureServiceDirsCreates(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "var", "lib", "app")
	if err := ensureServiceDirs([]ServiceDir{{Path: p, Mode: 0o750}}, 0, 0, nil); err != nil {
		t.Fatalf("ensureServiceDirs: %v", err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	if !fi.IsDir() {
		t.Fatalf("%s is not a directory", p)
	}
	if fi.Mode().Perm() != 0o750 {
		t.Errorf("mode = %o, want 0750", fi.Mode().Perm())
	}
}

// The setgid and sticky bits of a *-directory-mode reach the directory, one
// just made and one that was there. Sticky alone, where nobody else may
// write, does not: root:root 1700 is a directory a dynamic-user service
// left (walkClosedMode), and 1000 one being restored.
func TestEnsureServiceDirsSpecialBits(t *testing.T) {
	for _, c := range []struct{ mode, want uint32 }{
		{0o2755, 0o2755}, {0o1777, 0o1777}, {0o3770, 0o3770}, {0o4755, 0o4755}, {0o1700, 0o700}, {0o1500, 0o500}, {0o755, 0o755},
	} {
		base := t.TempDir()
		old := filepath.Join(base, "old")
		if err := os.Mkdir(old, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{old, filepath.Join(base, "new", "leaf")} {
			if err := ensureServiceDirs([]ServiceDir{{Path: p, Mode: DirMode(c.mode)}}, 0, 0, nil); err != nil {
				t.Fatalf("%04o: %v", c.mode, err)
			}
			var st syscall.Stat_t
			if err := syscall.Stat(p, &st); err != nil {
				t.Fatal(err)
			}
			if got := st.Mode & 0o7777; got != c.want {
				t.Errorf("%s with %04o: mode %04o, want %04o", filepath.Base(p), c.mode, got, c.want)
			}
		}
		var st syscall.Stat_t
		if err := syscall.Stat(filepath.Join(base, "new"), &st); err != nil || st.Mode&0o7000 != 0 {
			t.Errorf("%04o: the parent has mode %04o, %v; want no special bit", c.mode, st.Mode&0o7777, err)
		}
	}
}

// TestEnsureServiceDirsIdempotentAndFixesMode verifies an existing
// directory is left in place but its mode is corrected.
func TestEnsureServiceDirsIdempotentAndFixesMode(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "run", "app")
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirs([]ServiceDir{{Path: p, Mode: 0o755}}, 0, 0, nil); err != nil {
		t.Fatalf("ensureServiceDirs: %v", err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("mode = %o, want 0755 (should be corrected)", fi.Mode().Perm())
	}
}

// TestEnsureServiceDirsMultiple verifies several specs are all created.
func TestEnsureServiceDirsMultiple(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "a")
	b := filepath.Join(base, "b", "c")
	if err := ensureServiceDirs([]ServiceDir{
		{Path: a, Mode: 0o755},
		{Path: b, Mode: 0o755, Volatile: true},
	}, 0, 0, nil); err != nil {
		t.Fatalf("ensureServiceDirs: %v", err)
	}
	for _, p := range []string{a, b} {
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			t.Errorf("expected dir %s (err=%v)", p, err)
		}
	}
}

// A missing parent of a service directory is created 0755; only the
// leaf takes the configured mode. Given the leaf's 0700, a root-owned
// "myapp" kept a run-as service out of its own "myapp/data".
func TestEnsureServiceDirsParentsTraversable(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	base := t.TempDir()
	leaf := filepath.Join(base, "myapp", "data")
	if err := ensureServiceDirs([]ServiceDir{{Path: leaf, Mode: 0o700}}, 0, 0, nil); err != nil {
		t.Fatalf("ensureServiceDirs: %v", err)
	}
	fi, err := os.Stat(filepath.Join(base, "myapp"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("parent mode = %o, want 0755", fi.Mode().Perm())
	}
	if fi, err = os.Stat(leaf); err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("leaf mode = %o, want 0700", fi.Mode().Perm())
	}
}
