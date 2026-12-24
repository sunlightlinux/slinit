package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/seccomp"
	"golang.org/x/sys/unix"
)

// TestCollectDenyListSpotChecks verifies each active knob contributes
// its expected syscalls to the deny list. A regression here would
// silently produce a weaker filter than the operator asked for.
func TestCollectDenyListSpotChecks(t *testing.T) {
	cases := []struct {
		name  string
		spec  hardeningSpec
		hasSC []string
	}{
		{"kernel-tunables", hardeningSpec{protectKernelTunables: true},
			[]string{"iopl", "ioperm", "swapon", "swapoff"}},
		{"kernel-modules", hardeningSpec{protectKernelModules: true},
			[]string{"init_module", "finit_module", "delete_module"}},
		{"kernel-logs", hardeningSpec{protectKernelLogs: true},
			[]string{"syslog"}},
		{"clock", hardeningSpec{protectClock: true},
			[]string{"clock_settime", "clock_adjtime", "settimeofday", "adjtimex"}},
		{"hostname", hardeningSpec{protectHostname: true},
			[]string{"sethostname", "setdomainname"}},
	}
	for _, c := range cases {
		got := collectDenyList(c.spec)
		set := make(map[string]struct{}, len(got))
		for _, s := range got {
			set[s] = struct{}{}
		}
		for _, want := range c.hasSC {
			if _, ok := set[want]; !ok {
				t.Errorf("%s: deny list missing %q (got %v)", c.name, want, got)
			}
		}
	}
}

// TestCollectDenyListEmpty verifies inactivity → empty list, so the
// runner can short-circuit the seccomp install path without churn.
func TestCollectDenyListEmpty(t *testing.T) {
	if got := collectDenyList(hardeningSpec{}); len(got) != 0 {
		t.Errorf("inactive spec should produce empty list, got %v", got)
	}
}

// TestHardeningSpecNeedsMountNS checks the helper used by both the
// loader (to auto-imply CLONE_NEWNS) and the runner (to call
// MS_PRIVATE only when needed).
func TestHardeningSpecNeedsMountNS(t *testing.T) {
	mountSpecs := []hardeningSpec{
		{protectKernelTunables: true},
		{protectControlGroups: true},
		{protectKernelLogs: true},
		{protectKernelModules: true},
		{protectHostname: true},
	}
	for _, s := range mountSpecs {
		if !s.needsMountNS() {
			t.Errorf("%+v should need mount NS", s)
		}
	}
	seccompOnly := []hardeningSpec{
		{protectClock: true},
		{lockPersonality: true},
	}
	for _, s := range seccompOnly {
		if s.needsMountNS() {
			t.Errorf("%+v should NOT need mount NS", s)
		}
	}
}

// The deny filter is compiled by seccomp.Compile, which skips a name it
// has no number for. lock-personality listed "personality" for months
// while the table lacked it, so the filter it installed refused nothing
// and every test still saw seccomp mode 2. Every name the runner denies
// must resolve, or be known not to exist on this architecture (iopl on
// arm64).
func TestDenyListNamesAreKnown(t *testing.T) {
	all := hardeningSpec{
		protectKernelTunables: true, protectKernelModules: true,
		protectKernelLogs: true, protectClock: true,
		protectControlGroups: true, protectHostname: true,
		lockPersonality: true,
	}
	for _, name := range collectDenyList(all) {
		if !seccomp.KnownSyscall(name) {
			t.Errorf("deny list names %q, which the syscall table does not know: the filter would skip it", name)
		}
	}
}

// --restrict-namespaces-allow reaches the filter: the allowed type can be
// unshared, the others not. Without it every type is refused.
func TestRunnerRestrictNamespacesAllow(t *testing.T) {
	runner := buildRunner(t)
	pre := asNamespaceRoot(t)
	if exec.Command("unshare", "--user", "--map-root-user", "unshare", "--net", "--uts", "true").Run() != nil {
		t.Skip("unshare --net --uts in a user namespace is not permitted here")
	}
	run := func(flags ...string) string {
		argv := append(append(append([]string{}, pre...), runner), flags...)
		argv = append(argv, "--", "/bin/sh", "-c",
			"unshare --net true && echo net-ok; unshare --uts true && echo uts-ok; true")
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("runner %v: %v\n%s", flags, err, out)
		}
		return string(out)
	}
	out := run("--restrict-namespaces", "--restrict-namespaces-allow="+strconv.Itoa(unix.CLONE_NEWNET))
	if !strings.Contains(out, "net-ok") || strings.Contains(out, "uts-ok") {
		t.Errorf("allow net: %q; want net allowed, uts refused", out)
	}
	out = run("--restrict-namespaces")
	if strings.Contains(out, "net-ok") || strings.Contains(out, "uts-ok") {
		t.Errorf("none allowed: %q; want both refused", out)
	}
}

// memory-deny-write-execute was a prctl alone, so its filter sets
// no_new_privs only when the kernel refuses the install without, and a
// kernel without seccomp filters does not fail the start.
func TestInstallDenyExecutableShm(t *testing.T) {
	oldInstall, oldNNP := seccompInstall, ensureNoNewPrivs
	t.Cleanup(func() { seccompInstall, ensureNoNewPrivs = oldInstall, oldNNP })
	prog := []unix.SockFilter{{}}
	for _, c := range []struct {
		name    string
		first   error // the first install's answer; later ones work
		nnp     bool
		wantErr bool
	}{
		{"privileged", nil, false, false},
		{"unprivileged", unix.EACCES, true, false},
		{"no seccomp", unix.ENOSYS, false, false},
		{"no filter mode", unix.EINVAL, false, false},
		{"no memory", unix.ENOMEM, false, true},
	} {
		installs, nnp := 0, false
		seccompInstall = func([]unix.SockFilter) error {
			installs++
			if installs == 1 && c.first != nil {
				return fmt.Errorf("seccomp: %w", c.first)
			}
			return nil
		}
		ensureNoNewPrivs = func() error { nnp = true; return nil }
		err := installDenyExecutableShm(prog)
		if (err != nil) != c.wantErr || nnp != c.nnp {
			t.Errorf("%s: err=%v no_new_privs=%v, want error %v, no_new_privs %v", c.name, err, nnp, c.wantErr, c.nnp)
		}
	}
}
