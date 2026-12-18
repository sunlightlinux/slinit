package main

import (
	"os"
	"os/exec"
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
