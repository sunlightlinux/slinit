package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// buildRunner builds the runner into the test's scratch directory.
func buildRunner(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH")
	}
	bin := filepath.Join(t.TempDir(), "slinit-runner")
	build := exec.Command(gobin, "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v\n%s", err, out)
	}
	return bin
}

// A capability taken out of the bounding set stayed in the inheritable
// and ambient sets, which the bounding set does not limit: a service run
// as root with it in capabilities=, or under a slinit that was itself
// started with inheritable capabilities, had it all the same.
func TestDroppedCapabilityNotInherited(t *testing.T) {
	runner := buildRunner(t)
	const netBind, sysTime = 10, 25
	for _, c := range []struct {
		name  string
		cap   uintptr
		flags []string
	}{
		{"capability-bounding-set", netBind, []string{"--bounding-cap=1"}},
		{"protect-clock", sysTime, []string{"--protect-clock"}},
	} {
		run := func(flags ...string) string {
			cmd := exec.Command(runner, append(flags, "--", "/bin/grep", "^Cap", "/proc/self/status")...)
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
				UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
				GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
				// As slinit starts a service with capabilities= and no
				// run-as: raised in the inheritable and ambient sets.
				AmbientCaps: []uintptr{c.cap},
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Skipf("%v in a user namespace: %v\n%s", flags, err, out)
			}
			return string(out)
		}
		has := func(status, set string) bool {
			_, v, ok := strings.Cut(status, set+":\t")
			if !ok || len(v) < 16 {
				t.Fatalf("%s: no %s in %q", c.name, set, status)
			}
			digit := strings.IndexByte("0123456789abcdef", v[15-c.cap/4])
			return digit&(1<<(c.cap%4)) != 0
		}
		if before := run(); !has(before, "CapAmb") || !has(before, "CapPrm") {
			t.Fatalf("%s: capability %d is not in the ambient set to begin with:\n%s", c.name, c.cap, before)
		}
		after := run(c.flags...)
		for _, set := range []string{"CapBnd", "CapInh", "CapAmb", "CapPrm", "CapEff"} {
			if has(after, set) {
				t.Errorf("%s: capability %d is still in %s:\n%s", c.name, c.cap, set, after)
			}
		}
	}
}
