package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// ReportAllParseErrors is for slinit-check: every bad line of a
// description, its overlays and includes, not only the first. The
// daemon's loader still stops at the first, with the same error.
func TestReportAllParseErrors(t *testing.T) {
	dir, conf := t.TempDir(), t.TempDir()
	write := func(p, body string) {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "bad"), "type = process\ncommand = /bin/true\nrestart = maybe\n"+
		"stop-timeout = abc\nbogus-setting = 1\n@include inc\n")
	write(filepath.Join(dir, "inc"), "start-timeout = never\n")
	write(filepath.Join(conf, "bad"), "smooth-recovery = perhaps\n")
	write(filepath.Join(dir, "top"), "type = internal\ndepends-on: bad\n")

	newLoader := func(all bool) *DirLoader {
		set := service.NewServiceSet(logging.New(logging.LevelError))
		dl := NewDirLoader(set, []string{dir})
		dl.SetOverlayDirs([]string{conf})
		if all {
			dl.ReportAllParseErrors()
		}
		set.SetLoader(dl)
		return dl
	}

	// The daemon's: the first error alone, as before.
	_, err := newLoader(false).LoadService("bad")
	var pe *ParseError
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &pe) || pe.Line != 3 || errors.As(err, &joined) {
		t.Fatalf("daemon loader: %v", err)
	}

	for _, name := range []string{"bad", "top"} { // directly, and as a dependency
		_, err = newLoader(true).LoadService(name)
		if !errors.As(err, &joined) {
			t.Fatalf("%s: not every error: %v", name, err)
		}
		var where []string
		for _, e := range joined.Unwrap() {
			if !errors.As(e, &pe) {
				t.Fatalf("%s: %v is not a ParseError", name, e)
			}
			where = append(where, filepath.Base(pe.FileName)+":"+pe.Setting)
		}
		want := "bad:restart bad:stop-timeout bad:bogus-setting inc:start-timeout bad:smooth-recovery"
		if got := strings.Join(where, " "); got != want {
			t.Errorf("%s: errors at %s, want %s", name, got, want)
		}
	}

	// A good file is still loaded.
	write(filepath.Join(dir, "good"), "type = process\ncommand = /bin/true\n")
	if _, err := newLoader(true).LoadService("good"); err != nil {
		t.Errorf("good: %v", err)
	}
}
