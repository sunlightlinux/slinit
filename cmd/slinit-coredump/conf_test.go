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
