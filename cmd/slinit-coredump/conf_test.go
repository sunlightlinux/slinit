package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigDefaults(t *testing.T) {
	c := defaultConfig()
	if c.Storage != "external" || c.ProcessSizeMax != 32<<30 || c.ExternalSizeMax != 32<<30 ||
		c.MaxUse != autoSize || c.KeepFree != autoSize {
		t.Fatalf("defaults %+v", c)
	}
}

func TestConfigParse(t *testing.T) {
	c := defaultConfig()
	c.parse(`
# comment
[Other]
Storage=none
[Coredump]
Storage=none
ProcessSizeMax=2G
ExternalSizeMax=infinity
MaxUse=1G 512M
KeepFree=100M
Compress=no
`, "test.conf")
	if c.Storage != "none" || c.ProcessSizeMax != 2<<30 || c.ExternalSizeMax != math.MaxUint64 ||
		c.MaxUse != 3<<29 || c.KeepFree != 100<<20 {
		t.Fatalf("parsed %+v", c)
	}
	if len(c.Warnings) != 0 {
		t.Fatalf("warnings %q", c.Warnings)
	}

	c = defaultConfig()
	c.parse("[Coredump]\nStorage=journal\nMaxUse=infinity\nProcessSizeMax=lots\nStorage=disk\n", "t")
	if c.Storage != "external" || c.MaxUse != autoSize || c.ProcessSizeMax != 32<<30 {
		t.Fatalf("parsed %+v", c)
	}
	if len(c.Warnings) != 4 || !strings.Contains(c.Warnings[0], "t:2: Storage=journal") {
		t.Fatalf("warnings %q", c.Warnings)
	}

	// An empty value restores the default.
	c = defaultConfig()
	c.parse("[Coredump]\nExternalSizeMax=1M\nExternalSizeMax=\nKeepFree=1M\nKeepFree=\n", "t")
	if c.ExternalSizeMax != 32<<30 || c.KeepFree != autoSize {
		t.Fatalf("parsed %+v", c)
	}
}

func TestLoadConfigFallback(t *testing.T) {
	dir := t.TempDir()
	own, systemd := filepath.Join(dir, "slinit.conf"), filepath.Join(dir, "systemd.conf")
	old := configPaths
	configPaths = []string{own, systemd}
	t.Cleanup(func() { configPaths = old })

	if c := loadConfig(); c.Storage != "external" || len(c.Warnings) != 0 {
		t.Fatalf("no files: %+v", c)
	}
	os.WriteFile(systemd, []byte("[Coredump]\nStorage=none\n"), 0o644)
	if c := loadConfig(); c.Storage != "none" {
		t.Fatalf("systemd file not read: %+v", c)
	}
	os.WriteFile(own, []byte("[Coredump]\nMaxUse=1M\n"), 0o644)
	if c := loadConfig(); c.Storage != "external" || c.MaxUse != 1<<20 {
		t.Fatalf("own file should win alone: %+v", c)
	}
}

func TestLoadConfigDropins(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "coredump.conf")
	lo, hi := filepath.Join(root, "lo.d"), filepath.Join(root, "hi.d")
	oldP, oldD := configPaths, dropinDirs
	configPaths, dropinDirs = []string{main}, []string{lo, hi, filepath.Join(root, "missing.d")}
	t.Cleanup(func() { configPaths, dropinDirs = oldP, oldD })
	for _, d := range []string{lo, hi} {
		os.Mkdir(d, 0o755)
	}
	w := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w(main, "[Coredump]\nStorage=none\nMaxUse=1M\nKeepFree=1M\n")
	w(filepath.Join(lo, "10-a.conf"), "[Coredump]\nMaxUse=2M\n")
	w(filepath.Join(lo, "20-b.conf"), "[Coredump]\nKeepFree=5M\n")
	w(filepath.Join(lo, "30-c.conf"), "[Coredump]\nStorage=external\n")
	w(filepath.Join(lo, "99-note.txt"), "[Coredump]\nMaxUse=9M\n")
	// Same name in the higher directory wins; a link to /dev/null masks.
	w(filepath.Join(hi, "10-a.conf"), "[Coredump]\nMaxUse=3M\n")
	os.Symlink("/dev/null", filepath.Join(hi, "30-c.conf"))
	c := loadConfig()
	if c.MaxUse != 3<<20 {
		t.Errorf("MaxUse %d: the higher directory's 10-a.conf should win", c.MaxUse)
	}
	if c.KeepFree != 5<<20 {
		t.Errorf("KeepFree %d: a drop-in overrides the main file", c.KeepFree)
	}
	if c.Storage != "none" {
		t.Errorf("Storage %q: the masked 30-c.conf must not apply", c.Storage)
	}
	// An empty file masks as well, and a later name overrides an earlier.
	w(filepath.Join(hi, "20-b.conf"), "")
	w(filepath.Join(hi, "50-z.conf"), "[Coredump]\nMaxUse=7M\n")
	c = loadConfig()
	if c.KeepFree != 1<<20 || c.MaxUse != 7<<20 {
		t.Errorf("after the empty mask: %+v", c)
	}
}
