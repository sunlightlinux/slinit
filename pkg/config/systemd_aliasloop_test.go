package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Two alias links naming each other used to redirect for ever: a stack
// overflow, which in PID 1 is a kernel panic. The loop is refused.
func TestSystemdAliasLoopIsRefused(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeUnit(t, lib, "a.service", "[Service]\nExecStart=/bin/a\n")
	writeUnit(t, lib, "b.service", "[Service]\nExecStart=/bin/b\n")
	os.MkdirAll(etc, 0o755)
	os.Symlink(filepath.Join(lib, "b.service"), filepath.Join(etc, "a.service"))
	os.Symlink(filepath.Join(lib, "a.service"), filepath.Join(etc, "b.service"))

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{etc, lib})
	set.SetLoader(dl)
	_, err := dl.LoadService("a")
	if err == nil || !strings.Contains(err.Error(), "alias loop") {
		t.Fatalf("got %v, want an alias loop error", err)
	}
	// And the loader is usable afterwards.
	writeUnit(t, lib, "c.service", "[Service]\nExecStart=/bin/c\n")
	if _, err := dl.LoadService("c"); err != nil {
		t.Errorf("after the loop: %v", err)
	}
}

// The loop guard counts only one chain of redirects. An alias met again
// further down the target's dependencies (x -> y; y Before=z; z
// After=x) is no loop: x was refused as one, so x could not load at all.
// Nor do many aliases among the dependencies add up to a limit.
func TestSystemdAliasAmongDependenciesIsNoLoop(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeUnit(t, lib, "y.service", "[Unit]\nBefore=z.service\n[Service]\nExecStart=/bin/y\n")
	writeUnit(t, lib, "z.service", "[Unit]\nAfter=x.service\n[Service]\nExecStart=/bin/z\n")
	os.MkdirAll(etc, 0o755)
	os.Symlink(filepath.Join(lib, "y.service"), filepath.Join(etc, "x.service"))
	// a0 -> t0 After=a1, a1 -> t1 After=a2, ... seventeen aliases deep.
	for i := 0; i <= 16; i++ {
		body := "[Service]\nExecStart=/bin/t\n"
		if i < 16 {
			body = fmt.Sprintf("[Unit]\nAfter=a%d.service\n", i+1) + body
		}
		writeUnit(t, lib, fmt.Sprintf("t%d.service", i), body)
		os.Symlink(filepath.Join(lib, fmt.Sprintf("t%d.service", i)), filepath.Join(etc, fmt.Sprintf("a%d.service", i)))
	}
	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{etc, lib})
	set.SetLoader(dl)
	svc, err := dl.LoadService("x")
	if err != nil || svc.Name() != "y" {
		t.Fatalf("x: %v %v, want y", svc, err)
	}
	if _, err := dl.LoadService("a0"); err != nil {
		t.Fatalf("a0: %v", err)
	}
}

// A dependency on another name of the unit itself (x.service a link to
// y.service, y Requires=x.service) is dropped with a note, as systemd
// drops a dependency on itself; it failed the load as a cycle.
func TestSystemdDependencyOnOwnLinkIsDropped(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeUnit(t, lib, "y.service", "[Unit]\nRequires=x.service\nAfter=x.service\nWants=z.service\n[Service]\nExecStart=/bin/y\n")
	writeUnit(t, lib, "z.service", "[Service]\nExecStart=/bin/z\n")
	os.MkdirAll(etc, 0o755)
	os.Symlink(filepath.Join(lib, "y.service"), filepath.Join(etc, "x.service"))
	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{etc, lib})
	set.SetLoader(dl)
	for _, n := range []string{"y", "x"} {
		svc, err := dl.LoadService(n)
		if err != nil || svc.Name() != "y" {
			t.Fatalf("load %s: %v %v", n, svc, err)
		}
	}
	if set.FindService("z", false) == nil {
		t.Error("the other dependency was dropped too")
	}
}
