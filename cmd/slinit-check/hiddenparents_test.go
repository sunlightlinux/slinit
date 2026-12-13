package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/config"
)

// inaccessible-paths skips a path that does not exist and
// read-only-paths acts on whatever is at the path: whoever can write
// the directory holding the path decides what the setting hides.
func TestCheckHiddenPathParents(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{"/open", "/open/secret", "/sticky", "/sticky/mine", "/closed", "/closed/secret"} {
		if err := os.Mkdir(base+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Chmod(base+"/open", 0o777); err != nil {
		t.Fatal(err)
	}
	if err := unix.Chmod(base+"/sticky", 0o1777); err != nil {
		t.Fatal(err)
	}
	run := func(desc config.ServiceDescription) (int, string) {
		var buf bytes.Buffer
		old := stderr
		stderr = util.EscapeWriter{W: &buf}
		defer func() { stderr = old }()
		return checkHiddenPathParents(&desc, "t"), buf.String()
	}

	n, out := run(config.ServiceDescription{
		InaccessiblePaths: []string{base + "/open/secret", "/etc/passwd", "/nonexistent-dir/x"},
		ReadOnlyPaths:     []string{base + "/open/secret", "/usr", "/"},
	})
	if n != 2 || !strings.Contains(out, "inaccessible-paths "+base+"/open/secret") ||
		!strings.Contains(out, "read-only-paths "+base+"/open/secret") ||
		(os.Getuid() == 0 && !strings.Contains(out, "mode 0777")) {
		t.Errorf("a path in a world-writable directory, and root's own paths: %d warnings\n%s", n, out)
	}

	// A sticky directory protects an entry from all but its owner and
	// the directory's: one of root's in root's sticky directory is safe,
	// and one that is not there yet is anybody's to make.
	if n, out := run(config.ServiceDescription{InaccessiblePaths: []string{base + "/sticky/absent"}}); n != 1 {
		t.Errorf("a missing path in a sticky directory: %d warnings\n%s", n, out)
	}
	n, out = run(config.ServiceDescription{InaccessiblePaths: []string{base + "/sticky/mine", base + "/closed/secret"}})
	if os.Getuid() == 0 {
		if n != 0 {
			t.Errorf("root's entries in root's directories: %d warnings\n%s", n, out)
		}
		return
	}
	// Run as a user, every directory here is that user's.
	if n != 2 || !strings.Contains(out, "owned by uid") {
		t.Errorf("paths in a user's directories: %d warnings\n%s", n, out)
	}
}
