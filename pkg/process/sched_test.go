package process

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TestApplySchedFifoLive forks /bin/sleep, programs SCHED_FIFO/50, then
// reads /proc/PID/sched to confirm the policy stuck. Requires
// CAP_SYS_NICE — skipped (not failed) when running unprivileged.
func TestApplySchedFifoLive(t *testing.T) {
	if !canSetRTPolicy(t) {
		t.Skip("no CAP_SYS_NICE / RLIMIT_RTPRIO; skipping live sched test")
	}

	cmd := exec.Command("/bin/sleep", "10")
	if err := cmd.Start(); err != nil {
		t.Fatalf("sleep start: %v", err)
	}
	defer cmd.Process.Kill()

	pid := cmd.Process.Pid
	params := ExecParams{
		SchedPolicy:      unix.SCHED_FIFO,
		SchedPriority:    50,
		SchedResetOnFork: true,
	}
	if err := applySched(pid, params); err != nil {
		t.Fatalf("applySched: %v", err)
	}

	// Verify via SchedGetAttr round-trip.
	got, err := unix.SchedGetAttr(pid, 0)
	if err != nil {
		t.Fatalf("SchedGetAttr: %v", err)
	}
	if got.Policy != unix.SCHED_FIFO {
		t.Errorf("Policy = %d, want SCHED_FIFO (%d)", got.Policy, unix.SCHED_FIFO)
	}
	if got.Priority != 50 {
		t.Errorf("Priority = %d, want 50", got.Priority)
	}
	if got.Flags&unix.SCHED_FLAG_RESET_ON_FORK == 0 {
		t.Error("SCHED_FLAG_RESET_ON_FORK not set")
	}
}

func TestApplySchedFifoOutOfRange(t *testing.T) {
	params := ExecParams{
		SchedPolicy:   unix.SCHED_FIFO,
		SchedPriority: 0, // out of 1..99
	}
	// pid=os.Getpid() so the syscall path is exercised, not just validation
	if err := applySched(os.Getpid(), params); err == nil {
		t.Fatal("expected error for priority=0 with FIFO")
	}
}

func TestApplySchedDeadlineRejectsMissingFields(t *testing.T) {
	params := ExecParams{
		SchedPolicy:  unix.SCHED_DEADLINE,
		SchedRuntime: 1000,
		// missing deadline + period
	}
	if err := applySched(os.Getpid(), params); err == nil {
		t.Fatal("expected error for incomplete DEADLINE params")
	}
}

func TestApplySchedDeadlineInvariant(t *testing.T) {
	// runtime > deadline must be caught even before sched_setattr.
	params := ExecParams{
		SchedPolicy:   unix.SCHED_DEADLINE,
		SchedRuntime:  10_000_000,
		SchedDeadline: 5_000_000,
		SchedPeriod:   20_000_000,
	}
	if err := applySched(os.Getpid(), params); err == nil {
		t.Fatal("expected error for runtime > deadline")
	}
}

func TestApplySchedNormalCanBeAppliedBySelf(t *testing.T) {
	// SCHED_NORMAL is the default; setting it to itself should always
	// succeed without privilege. Acts as a smoke test that the syscall
	// path works at all.
	params := ExecParams{SchedPolicy: unix.SCHED_NORMAL}
	if err := applySched(os.Getpid(), params); err != nil {
		t.Fatalf("applySched(SCHED_NORMAL): %v", err)
	}
}

// canSetRTPolicy probes whether the current process can set SCHED_FIFO.
// Used to gate the live RT test on systems without CAP_SYS_NICE.
func canSetRTPolicy(t *testing.T) bool {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "1")
	if err := cmd.Start(); err != nil {
		return false
	}
	defer func() {
		cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	// Give Linux a moment to let the child enter sleep.
	time.Sleep(20 * time.Millisecond)

	attr := unix.SchedAttr{
		Size:     uint32(unsafe.Sizeof(unix.SchedAttr{})),
		Policy:   unix.SCHED_FIFO,
		Priority: 1,
	}
	err := unix.SchedSetAttr(cmd.Process.Pid, &attr, 0)
	if err == nil {
		return true
	}
	// EPERM is the canonical "no privilege" answer.
	if strings.Contains(err.Error(), "permission denied") ||
		strings.Contains(err.Error(), "operation not permitted") {
		return false
	}
	// Anything else (e.g. ENOSYS on a stripped kernel) — treat as "no".
	return false
}

// SCHED_DEADLINE without reset-on-fork keeps a process from starting a
// thread, and slinit-runner's Go runtime may not have its own yet when slinit
// sets the policy: the runner takes the flag off itself.
func TestDeadlineKeptOnForkIsLeftToTheRunner(t *testing.T) {
	var flags uint64
	old := schedSetAttr
	schedSetAttr = func(_ int, a *unix.SchedAttr, _ uint) error { flags = a.Flags; return nil }
	defer func() { schedSetAttr = old }()
	dl := ExecParams{Command: []string{"/bin/true"}, SchedPolicy: unix.SCHED_DEADLINE,
		SchedRuntime: 1e6, SchedDeadline: 5e6, SchedPeriod: 1e7}
	fifo := ExecParams{Command: []string{"/bin/true"}, SchedPolicy: unix.SCHED_FIFO, SchedPriority: 1}
	for _, c := range []struct {
		what         string
		p            ExecParams
		runner       string
		reset        bool
		flag, passed bool
	}{
		{"deadline", dl, "/r", false, true, true},
		{"deadline, reset", dl, "/r", true, true, false},
		{"deadline, no runner", dl, "", false, false, false},
		{"fifo", fifo, "/r", false, false, false},
	} {
		c.p.RunnerPath, c.p.SchedResetOnFork = c.runner, c.reset
		if err := applySched(os.Getpid(), c.p); err != nil {
			t.Errorf("%s: %v", c.what, err)
		}
		if got := flags&unix.SCHED_FLAG_RESET_ON_FORK != 0; got != c.flag {
			t.Errorf("%s: set with reset-on-fork: %v, want %v", c.what, got, c.flag)
		}
		if got := slices.Contains(wrapWithRunner(c.p), "--sched-keep-on-fork"); got != c.passed {
			t.Errorf("%s: left to the runner: %v, want %v", c.what, got, c.passed)
		}
	}
}
