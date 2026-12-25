package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// fakeCapbset answers PR_CAPBSET_READ as a kernel whose last capability
// is last would, counting the calls.
func fakeCapbset(t *testing.T, last uintptr) *int {
	t.Helper()
	saved, savedVal, savedSet := capbsetRead, lastCapPrimed, lastCapIsPrimed
	t.Cleanup(func() { capbsetRead, lastCapPrimed, lastCapIsPrimed = saved, savedVal, savedSet })
	calls := new(int)
	capbsetRead = func(n uintptr) error {
		*calls++
		if n > last {
			return unix.EINVAL
		}
		return nil
	}
	lastCapIsPrimed = false
	return calls
}

// The last capability came from /proc/sys/kernel/cap_last_cap, with 40
// when it could not be read — and narrowBoundingSet runs after
// proc-subset=pid or a chroot may have hidden it, so a capability a
// newer kernel adds stayed in the bounding set. It is asked of the
// kernel with PR_CAPBSET_READ instead, which needs no /proc.
func TestLastCapFromCapbsetRead(t *testing.T) {
	for _, last := range []uintptr{45, 37} {
		fakeCapbset(t, last)
		if got := lastCap(); got != last {
			t.Errorf("lastCap() = %d on a kernel whose last capability is %d", got, last)
		}
	}
}

// Asked once, then kept: nothing later in the runner (a chroot, a
// seccomp filter) can change the answer.
func TestLastCapProbedOnce(t *testing.T) {
	calls := fakeCapbset(t, 41)
	lastCap()
	n := *calls
	capbsetRead = func(uintptr) error { return unix.EINVAL }
	if got := lastCap(); got != 41 || *calls != n {
		t.Errorf("second lastCap() = %d after %d more probes; want the kept 41 and none", got, *calls-n)
	}
}

// On this host the probe agrees with what /proc reports.
func TestLastCapAgreesWithProc(t *testing.T) {
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		t.Skip("cap_last_cap not readable")
	}
	want, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 8)
	if err != nil {
		t.Fatal(err)
	}
	if got := probeLastCap(); uint64(got) != want {
		t.Errorf("PR_CAPBSET_READ probe = %d; /proc says %d", got, want)
	}
}

// buildRunner builds this command into a temporary directory, for the
// tests that drive it as slinit does: through its flags.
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

// asNamespaceRoot is the argv prefix that runs a command as root of a
// user namespace of its own when the test is not root, where
// PR_CAPBSET_DROP needs CAP_SETPCAP; it skips where that is refused.
func asNamespaceRoot(t *testing.T) []string {
	t.Helper()
	if os.Geteuid() == 0 {
		return nil
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare not available")
	}
	pre := []string{unshare, "--user", "--map-root-user"}
	// Probe the operation itself, not just the namespace.
	probe := exec.Command(unshare, "--user", "--map-root-user", "sh", "-c",
		"grep -q '^CapBnd:.*[1-9a-f]' /proc/self/status")
	if probe.Run() != nil {
		t.Skip("unshare --user --map-root-user gives no bounding set here")
	}
	return pre
}

// capBnd runs the runner with flags and returns the CapBnd line the
// service it starts reads, or the runner's error output.
func capBnd(t *testing.T, runner string, flags ...string) (string, error) {
	t.Helper()
	argv := append(asNamespaceRoot(t), runner)
	argv = append(argv, flags...)
	argv = append(argv, "--", "/bin/sh", "-c", "grep '^CapBnd:' /proc/self/status")
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// capability-bounding-set = none: --bounding-set-empty drops every
// capability. Before, the runner had no way to be told that: no
// --bounding-cap meant "leave the bounding set alone", so an empty set
// could not reach it.
func TestRunnerBoundingSetEmpty(t *testing.T) {
	runner := buildRunner(t)
	out, err := capBnd(t, runner, "--bounding-set-empty")
	if err != nil {
		t.Fatalf("--bounding-set-empty: %v\n%s", err, out)
	}
	if out != "CapBnd:\t0000000000000000" {
		t.Errorf("--bounding-set-empty: %q; want an empty bounding set", out)
	}
	// Without either flag nothing is dropped: absent never means empty.
	out, err = capBnd(t, runner)
	if err != nil || out == "CapBnd:\t0000000000000000" {
		t.Errorf("no bounding flag: %q (%v); want the bounding set left alone", out, err)
	}
	// An empty set and a keep-list contradict each other; the runner
	// refuses rather than pick one.
	if out, err := capBnd(t, runner, "--bounding-set-empty", "--bounding-cap=10"); err == nil {
		t.Errorf("--bounding-set-empty with --bounding-cap started the service: %q", out)
	}
}

// An ambient capability outside the bounding set, the empty set or a
// keep-list that leaves it out, is not passed on, and named: systemd leaves
// it out too. The start failed until 4.24.0.
func TestRunnerAmbientOutsideBoundingSetLeftOut(t *testing.T) {
	runner := buildRunner(t)
	argv := []string{runner}
	if os.Geteuid() != 0 {
		unshare, err := exec.LookPath("unshare")
		if err != nil {
			t.Skip("unshare not available")
		}
		// The keep-list run below is the probe: where it cannot raise
		// the cap, the test skips.
		argv = []string{unshare, "--user", "--map-root-user", "--map-auto", runner}
	}
	run := func(bounding string) (string, error) {
		a := append(append([]string{}, argv...), bounding, "--run-as-uid=65534", "--run-as-gid=65534",
			"--ambient-cap=10", "--", "/bin/sh", "-c", "grep -E '^Cap(Prm|Eff|Amb):' /proc/self/status")
		out, err := exec.Command(a[0], a[1:]...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	caps := func(v string) string { return "CapPrm:\t" + v + "\nCapEff:\t" + v + "\nCapAmb:\t" + v }
	if out, err := run("--bounding-cap=10"); err != nil || out != caps("0000000000000400") {
		t.Skipf("ambient cap_net_bind_service cannot be raised here: %q (%v)", out, err)
	}
	for _, b := range []string{"--bounding-set-empty", "--bounding-cap=1"} {
		out, err := run(b)
		if err != nil || !strings.HasSuffix(out, caps("0000000000000000")) ||
			!strings.Contains(out, "capability cap_net_bind_service (10) is outside the bounding set") {
			t.Errorf("%s with --ambient-cap=10: %q (%v); want a start without the capability, told", b, out, err)
		}
	}
}

// --loopback-up: in a network namespace of the service's own, lo is up
// with its addresses, as systemd's loopback_setup leaves it. It was left
// down, so a service could not reach itself on 127.0.0.1.
func TestRunnerLoopbackUp(t *testing.T) {
	runner := buildRunner(t)
	if _, err := exec.LookPath("ip"); err != nil {
		t.Skip("no ip(8) to read the interface with")
	}
	pre := []string{"unshare", "--net"}
	if os.Geteuid() != 0 {
		pre = []string{"unshare", "--user", "--map-root-user", "--net"}
	}
	if exec.Command(pre[0], append(pre[1:], "true")...).Run() != nil {
		t.Skipf("%v not permitted here", pre)
	}
	lo := func(flags ...string) string {
		argv := append(append(append([]string{}, pre...), runner), flags...)
		argv = append(argv, "--", "/bin/sh", "-c", "ip -o link show lo; ip -o addr show lo")
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("runner %v: %v\n%s", flags, err, out)
		}
		return string(out)
	}
	if out := lo(); strings.Contains(out, ",UP") {
		t.Skipf("lo is up in a new network namespace without the runner: %s", out)
	}
	out := lo("--loopback-up")
	if !strings.Contains(out, "<LOOPBACK,UP") || !strings.Contains(out, "127.0.0.1/8") {
		t.Errorf("--loopback-up: lo is %q; want up with 127.0.0.1/8", out)
	}
}
