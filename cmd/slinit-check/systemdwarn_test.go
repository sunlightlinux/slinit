package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A systemd unit's warnings show in a check, once each.
func TestCheckShowsSystemdWarnings(t *testing.T) {
	dir := t.TempDir()
	for n, text := range map[string]string{
		"bar.service": "[Service]\nExecStart=/bin/true\n",
		"foo.timer":   "[Timer]\nOnCalendar=daily\nUnit=bar.service\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prev, stderr := config.OnSystemdUnitWarning, os.Stderr
	t.Cleanup(func() { config.OnSystemdUnitWarning, os.Stderr = prev, stderr })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	loader := newCheckLoader(service.NewServiceSet(logging.New(logging.LevelError)), []string{t.TempDir()}, false)
	loader.SetSystemdDirs([]string{dir})
	_, err = loader.LoadService("bar")
	_, err2 := config.SystemdUnitToServiceDescription(filepath.Join(dir, "bar.service"), "bar", dir)
	w.Close()
	os.Stderr = stderr
	out, _ := io.ReadAll(r)
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	if n := strings.Count(string(out), "foo.timer starts this service"); n != 1 {
		t.Errorf("warned %d times, want once:\n%s", n, out)
	}
}
