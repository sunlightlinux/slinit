package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// EnvironmentFile=-/etc/default/foo is in most units, the file often not
// there: each start logged an error for it. Only a missing file is passed
// over in silence, and the others still apply.
func TestOptionalEnvFileIsNotLogged(t *testing.T) {
	dir := t.TempDir()
	there := filepath.Join(dir, "there")
	if err := os.WriteFile(there, []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, systemd := range []bool{false, true} {
		set, logger := newTestSet()
		svc := NewProcessService(set, "envsvc")
		svc.Record().SetEnvFileSystemd(systemd)
		files := []string{"-" + dir + "/missing", "-" + there}
		if systemd {
			files = append(files, "-"+dir+"/*.env")
		}
		if env := svc.Record().BuildEnvWithFile(files...); !slices.Contains(env, "A=1") {
			t.Errorf("systemd format %v: the optional file that exists was not read: %q", systemd, env)
		}
		if l := strings.Join(logger.errors, "\n"); l != "" {
			t.Errorf("systemd format %v: an optional missing file logged:\n%s", systemd, l)
		}
		svc.Record().BuildEnvWithFile(dir + "/missing")
		if l := strings.Join(logger.errors, "\n"); !strings.Contains(l, "failed to read env-file") {
			t.Errorf("systemd format %v: an unmarked missing file was not logged: %q", systemd, l)
		}
	}
}
