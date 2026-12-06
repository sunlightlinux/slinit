package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// narrowBoundingSet dropped capabilities 0..40 whatever the kernel had, so
// one a newer kernel adds would stay in the bounding set of a service
// whose capability-bounding-set leaves it out.
func TestLastCapFollowsKernel(t *testing.T) {
	saved := capLastCapFile
	defer func() { capLastCapFile = saved }()

	capLastCapFile = filepath.Join(t.TempDir(), "cap_last_cap")
	if err := os.WriteFile(capLastCapFile, []byte("45\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lastCap(); got != 45 {
		t.Errorf("lastCap() = %d with cap_last_cap 45; want 45", got)
	}
	capLastCapFile = filepath.Join(t.TempDir(), "missing")
	if got := lastCap(); got != 40 {
		t.Errorf("lastCap() = %d without cap_last_cap; want the fallback 40", got)
	}
}

// The runner reads cap_last_cap before it enters a chroot: read after,
// a jail the service can write decides it, and a planted 0 left the
// bounding set unnarrowed.
func TestLastCapPrimedBeforeChroot(t *testing.T) {
	saved, savedVal, savedSet := capLastCapFile, lastCapPrimed, lastCapIsPrimed
	defer func() { capLastCapFile, lastCapPrimed, lastCapIsPrimed = saved, savedVal, savedSet }()
	capLastCapFile = filepath.Join(t.TempDir(), "cap_last_cap")
	if err := os.WriteFile(capLastCapFile, []byte("41\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	primeLastCap()
	// What a jail would plant after the chroot.
	if err := os.WriteFile(capLastCapFile, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lastCap(); got != 41 {
		t.Errorf("lastCap = %d after a later change, want the primed 41", got)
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

// An ambient capability outside the bounding set fails the start, for the
// empty set as for a keep-list that leaves it out: the kernel refuses to
// raise it into the inheritable set (capset EPERM), as systemd's start
// fails with EXIT_CAPABILITIES. Neither is checked at load.
func TestRunnerAmbientOutsideEmptyBoundingSetFails(t *testing.T) {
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
			"--ambient-cap=10", "--", "/bin/sh", "-c", "grep '^CapAmb:' /proc/self/status")
		out, err := exec.Command(a[0], a[1:]...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := run("--bounding-cap=10"); err != nil || out != "CapAmb:\t0000000000000400" {
		t.Skipf("ambient cap_net_bind_service cannot be raised here: %q (%v)", out, err)
	}
	for _, b := range []string{"--bounding-set-empty", "--bounding-cap=1"} {
		if out, err := run(b); err == nil || !strings.Contains(out, "inheritable raise") {
			t.Errorf("%s with --ambient-cap=10: %q (%v); want the start refused", b, out, err)
		}
	}
}
