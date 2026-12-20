package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/fstab"
)

// --mount hands mount(8) what the fstab line says, not how it is written
// there: \040 in an option is a space, as it is in the other fields.
func TestMountGetsDecodedOptions(t *testing.T) {
	dir := t.TempDir()
	got := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + got + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "mount"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	entries, err := fstab.Parse(strings.NewReader(
		`//srv/my\040share /mnt/my\040share cifs credentials=/etc/my\040creds,ro 0 0` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if code := run(entries, options{mode: outputMount, quiet: true, files: []string{"/mnt/my share"}}); code != 0 {
		t.Fatalf("exit status %d", code)
	}
	b, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	want := "-o\ncredentials=/etc/my creds,ro\n-t\ncifs\n//srv/my share\n/mnt/my share\n"
	if string(b) != want {
		t.Errorf("mount was run with\n%swant\n%s", b, want)
	}
}
