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

// A mask, and its removal, survive a power cut as an enable does.
func TestMaskSyncsTheDirectory(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "slinit.d")
	var synced []string
	defer statefile.SetSyncHook(func(f *os.File) error {
		synced = append(synced, f.Name())
		return nil
	})()
	for _, c := range []struct {
		what string
		run  func(dir, name string) error
		want []string
	}{
		{"mask", cmdMask, []string{dir, base}},
		{"mask again", cmdMask, nil},
		{"unmask", cmdUnmask, []string{dir}},
		{"unmask again", cmdUnmask, nil},
		{"mask in a directory that is there", cmdMask, []string{dir}},
	} {
		synced = nil
		if err := c.run(dir, "web"); err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		if !slices.Equal(synced, c.want) {
			t.Errorf("%s: synced %q, want %q", c.what, synced, c.want)
		}
	}
}
