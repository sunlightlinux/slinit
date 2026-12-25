package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A capability taken out of the bounding set stayed in the inheritable
// and ambient sets, which the bounding set does not limit: a service run
// as root with it in capabilities=, or under a slinit that was itself
// started with inheritable capabilities, had it all the same.
func TestDroppedCapabilityNotInherited(t *testing.T) {
	runner := buildRunner(t)
	const netBind, mknod, sysTime = 10, 27, 25
	for _, c := range []struct {
		name  string
		cap   uintptr
		flags []string
	}{
		{"capability-bounding-set = none", netBind, []string{"--bounding-set-empty"}},
		{"capability-bounding-set", netBind, []string{"--bounding-cap=1"}},
		{"protect-clock", sysTime, []string{"--protect-clock"}},
		{"private-devices", mknod, []string{"--private-mounts", "--private-devices"}},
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

// With run-as, a capability asked for in capabilities= that private-devices,
// protect-clock or capability-bounding-set takes out of the bounding set
// failed the start: "cap 27: inheritable raise: capset: operation not
// permitted". systemd leaves it out, and the service gets the others.
func TestAmbientOutsideBoundingSetLeftOut(t *testing.T) {
	runner := buildRunner(t)
	const netRaw, sysTime, mknod = 13, 25, 27
	for _, c := range []struct {
		out   int
		flags []string
	}{
		{mknod, []string{"--private-mounts", "--private-devices"}},
		{sysTime, []string{"--protect-clock"}},
		{mknod, []string{"--bounding-cap=13"}},
	} {
		run := func(flags ...string) (string, error) {
			// One ID, the caller's own, is all a namespace needs no help
			// to map: run-as is root here, which takes the same way.
			cmd := exec.Command(runner, append(flags, "--run-as-uid=0", "--run-as-gid=0",
				"--ambient-cap=13", "--ambient-cap="+strconv.Itoa(c.out), "--", "/bin/grep", "^Cap", "/proc/self/status")...)
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
				UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
				GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
			}
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		if out, err := run(); err != nil {
			t.Skipf("in a user namespace: %v\n%s", err, out)
		}
		out, err := run(c.flags...)
		if err != nil {
			t.Errorf("%v: %v\n%s", c.flags, err, out)
			continue
		}
		_, v, ok := strings.Cut(out, "CapAmb:\t")
		if !ok {
			t.Fatalf("%v: no CapAmb in %q", c.flags, out)
		}
		mask, err := strconv.ParseUint(v[:16], 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		if mask != 1<<netRaw {
			t.Errorf("%v: ambient set %#x; want capability %d alone", c.flags, mask, netRaw)
		}
		if want := "(" + strconv.Itoa(c.out) + ") is outside the bounding set"; !strings.Contains(out, want) {
			t.Errorf("%v: not told %q:\n%s", c.flags, want, out)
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
	asRoot := []string{"--run-as-uid=0", "--run-as-gid=0", "--ambient-cap=13", "--ambient-cap=25"}
	out, err := run(asRoot...)
	if err != nil || set(out, "CapPrm")&(1<<sysTime) == 0 || set(out, "CapPrm")&(1<<8) != 0 {
		t.Skipf("no root without CAP_SETPCAP here: %v\n%s", err, out)
	}
	for _, flags := range [][]string{asRoot, nil} {
		out, err := run(append([]string{"--protect-clock"}, flags...)...)
		if err != nil {
			t.Errorf("%v: %v\n%s", flags, err, out)
			continue
		}
		for _, name := range []string{"CapInh", "CapPrm", "CapEff", "CapAmb"} {
			if set(out, name)&(1<<sysTime) != 0 {
				t.Errorf("%v: CAP_SYS_TIME left in %s:\n%s", flags, name, out)
			}
		}
		if flags != nil && set(out, "CapAmb") != 1<<netRaw {
			t.Errorf("%v: want the other ambient capability kept:\n%s", flags, out)
		}
	}
}
