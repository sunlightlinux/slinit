package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// Without CAP_SETPCAP the bounding set may not be changed: protect-clock
// takes the capability out of every set of its own then, and run-as does not
// raise it again.
func TestHardeningCapGoneWithoutSetpcap(t *testing.T) {
	runner := buildRunner(t)
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("setpriv not available")
	}
	const netRaw, sysTime = 13, 25
	// setpriv takes CAP_SETPCAP from the bounding set, and the exec of the
	// runner then takes it from the rest.
	run := func(flags ...string) (string, error) {
		argv := append([]string{"--bounding-set", "-setpcap", "--inh-caps", "-setpcap", runner}, flags...)
		cmd := exec.Command(setpriv, append(argv, "--", "/bin/grep", "^Cap", "/proc/self/status")...)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	set := func(out, name string) uint64 {
		t.Helper()
		_, v, ok := strings.Cut(out, name+":\t")
		if !ok {
			t.Fatalf("no %s in %q", name, out)
		}
		mask, err := strconv.ParseUint(v[:16], 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		return mask
	}
	out, err := run()
	if err != nil || set(out, "CapPrm")&(1<<sysTime) == 0 || set(out, "CapPrm")&(1<<8) != 0 {
		t.Skipf("no root without CAP_SETPCAP here: %v\n%s", err, out)
	}
	// A service that runs as root, without run-as.
	out, err = run("--protect-clock")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{"CapInh", "CapPrm", "CapEff", "CapAmb"} {
		if set(out, name)&(1<<sysTime) != 0 {
			t.Errorf("CAP_SYS_TIME left in %s:\n%s", name, out)
		}
	}
	// With run-as, and the capability in capabilities= as well: it is not
	// raised again. On this line that start is refused, as it is where the
	// bounding set can be changed (main leaves the capability out and
	// starts the service, since 4.24.0). Only where run-as works at all:
	// this line's runner calls setgroups, which a user namespace made
	// without privilege denies.
	asRoot := []string{"--run-as-uid=0", "--run-as-gid=0", "--ambient-cap=13", "--ambient-cap=25"}
	if out, err := run(asRoot...); err != nil || set(out, "CapAmb") != 1<<netRaw|1<<sysTime {
		t.Logf("run-as not tried here: %v\n%s", err, out)
		return
	}
	out, err = run(append([]string{"--protect-clock"}, asRoot...)...)
	if err == nil || !strings.Contains(out, "inheritable raise") {
		t.Errorf("run-as with the dropped capability in capabilities=: %v, want the start refused\n%s", err, out)
	}
}
