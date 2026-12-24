package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/internal/statefile"
)

// Enabled or disabled without the daemon, a service is so after a power cut.
func TestOfflineEnableSyncsTheLinksDirectory(t *testing.T) {
	dir := t.TempDir()
	links := filepath.Join(dir, "boot.d")
	for name, body := range map[string]string{
		"boot": "type = internal\nwaits-for.d: boot.d\n", "web": "type = internal\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var synced []string
	defer statefile.SetSyncHook(func(f *os.File) error {
		synced = append(synced, f.Name())
		return nil
	})()
	if err := offlineEnable(dir, "", "web"); err != nil {
		t.Fatal(err)
	}
	if want := []string{links, dir}; !slices.Equal(synced, want) {
		t.Errorf("enable synced %q, want %q", synced, want)
	}
	synced = nil
	if err := offlineDisable(dir, "", "web"); err != nil {
		t.Fatal(err)
	}
	if want := []string{links}; !slices.Equal(synced, want) {
		t.Errorf("disable synced %q, want %q", synced, want)
	}
}
