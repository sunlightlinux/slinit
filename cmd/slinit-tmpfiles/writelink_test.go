package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sunlightlinux/slinit/internal/safepath"
)

// With fs.protected_hardlinks off, a file with two names may be one that a
// user linked there: w must leave it as it is, as f, F and z do.
func TestWriteRefusesHardLink(t *testing.T) {
	saved := safepath.HardlinksProtected
	t.Cleanup(func() { safepath.HardlinksProtected = saved })
	for _, plus := range []bool{false, true} {
		dir := t.TempDir()
		victim, link := filepath.Join(dir, "victim"), filepath.Join(dir, "knob")
		if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(victim, link); err != nil {
			t.Skip("no hard links here:", err)
		}
		e := entry{kind: "w", path: link, arg: "1", plus: plus}

		safepath.HardlinksProtected = func() bool { return false }
		err := applyWrite(e)
		if b, _ := os.ReadFile(victim); string(b) != "keep" {
			t.Errorf("w (append %v) changed a hard-linked file to %q", plus, b)
		}
		if err == nil {
			t.Errorf("w (append %v) on a hard-linked file reported success", plus)
		}

		// Where users cannot make such links, one is the administrator's.
		safepath.HardlinksProtected = func() bool { return true }
		if err := applyWrite(e); err != nil {
			t.Errorf("w (append %v) with protected_hardlinks on: %v", plus, err)
		}
		want := "1"
		if plus {
			want = "keep1"
		}
		if b, _ := os.ReadFile(victim); string(b) != want {
			t.Errorf("w (append %v) wrote %q, want %q", plus, b, want)
		}
	}
}

// The files w is for are the kernel's: the truncation, which now follows
// the checks, has to work on them.
func TestWriteKernelFile(t *testing.T) {
	const knob = "/proc/self/comm"
	old, err := os.ReadFile(knob)
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(knob, old, 0) })
	if err := applyWrite(entry{kind: "w", path: "/proc/" + strconv.Itoa(os.Getpid()) + "/comm", arg: "tmpfiles-w"}); err != nil {
		t.Fatal(err)
	}
}

// Longer content before, so that a file not emptied shows; with /proc and
// without.
func TestWriteReplacesAndAppends(t *testing.T) {
	saved := procSelfFD
	t.Cleanup(func() { procSelfFD = saved })
	for _, proc := range []string{saved, filepath.Join(t.TempDir(), "none")} {
		procSelfFD = proc
		file := filepath.Join(t.TempDir(), "knob")
		if err := os.WriteFile(file, []byte("longer"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			plus bool
			want string
		}{{false, "1"}, {true, "11"}} {
			if err := applyWrite(entry{kind: "w", path: file, arg: "1", plus: c.plus}); err != nil {
				t.Fatalf("%s: %v", proc, err)
			}
			if b, _ := os.ReadFile(file); string(b) != c.want {
				t.Errorf("%s: append %v left %q, want %q", proc, c.plus, b, c.want)
			}
		}
	}
}
