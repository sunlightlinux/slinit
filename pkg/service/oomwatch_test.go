package service

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// --- ParseOOMPolicy ---

func TestParseOOMPolicy(t *testing.T) {
	cases := []struct {
		in   string
		want OOMPolicy
		ok   bool
	}{
		{"", OOMContinue, true},
		{"continue", OOMContinue, true},
		{"stop", OOMStop, true},
		{"kill", OOMKill, true},
		{"crash", OOMContinue, false},
		{"STOP", OOMContinue, false},
	}
	for _, c := range cases {
		got, err := ParseOOMPolicy(c.in)
		if (err == nil) != c.ok {
			t.Errorf("%q: ok=%v want %v err=%v", c.in, err == nil, c.ok, err)
			continue
		}
		if c.ok && got != c.want {
			t.Errorf("%q: got %v want %v", c.in, got, c.want)
		}
	}
}

// --- readOOMCounters parses the kernel-format text file ---

func writeMemoryEvents(t *testing.T, path string, oomKill, oomGroupKill uint64) {
	t.Helper()
	body := "low 0\nhigh 0\nmax 0\noom 0\n" +
		"oom_kill " + itoa(oomKill) + "\noom_group_kill " + itoa(oomGroupKill) + "\n"
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func itoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestReadOOMCountersHappyPath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "memory.events")
	writeMemoryEvents(t, p, 3, 1)
	got, _ := readOOMCounters(p)
	if got.oomKill != 3 || got.oomGroupKill != 1 {
		t.Errorf("got %+v want {3 1}", got)
	}
}

func TestReadOOMCountersMissing(t *testing.T) {
	got, err := readOOMCounters("/nonexistent/memory.events")
	if err != nil || got.oomKill != 0 || got.oomGroupKill != 0 {
		t.Errorf("missing file should yield zeros, got %+v, %v", got, err)
	}
}

// --- Integration: oom watcher reacts when counter increments ---

func TestOOMWatcherStopsServiceOnPolicyStop(t *testing.T) {
	// 30ms poll so the test isn't slow.
	restore := setOOMPollIntervalForTesting(30 * time.Millisecond)
	defer restore()

	set, _ := newTestSet()
	svc := NewInternalService(set, "oomtest")
	set.AddService(svc)

	cgDir := t.TempDir()
	eventsPath := filepath.Join(cgDir, "memory.events")
	writeMemoryEvents(t, eventsPath, 0, 0)

	svc.Record().SetCgroupPath(cgDir)
	svc.Record().SetOOMPolicy(OOMStop)

	set.StartService(svc)
	if svc.State() != StateStarted {
		t.Fatalf("setup: expected STARTED, got %v", svc.State())
	}

	// Simulate the kernel reporting an OOM kill.
	writeMemoryEvents(t, eventsPath, 1, 0)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svc.State() == StateStopped {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if svc.State() != StateStopped {
		t.Errorf("OOMStop should drive svc to STOPPED, got %v", svc.State())
	}
}

// The result of a run oom-policy = kill ended was "signal", as if anything
// had killed the process.
func TestOOMWatcherKillResult(t *testing.T) {
	restore := setOOMPollIntervalForTesting(10 * time.Millisecond)
	defer restore()
	set, _ := newTestSet()
	svc := NewInternalService(set, "oomkill")
	set.AddService(svc)
	cgDir := t.TempDir() // no process in it: nothing is killed
	eventsPath := filepath.Join(cgDir, "memory.events")
	writeMemoryEvents(t, eventsPath, 0, 0)
	svc.Record().SetCgroupPath(cgDir)
	svc.Record().SetOOMPolicy(OOMKill)
	set.StartService(svc)

	writeMemoryEvents(t, eventsPath, 1, 0)
	result := ""
	for end := time.Now().Add(5 * time.Second); result == "" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		set.queueMu.Lock()
		result = svc.Record().failedBySlinitResult
		set.queueMu.Unlock()
	}
	if result != "oom-kill" {
		t.Errorf("result %q, want oom-kill", result)
	}
}

func TestOOMWatcherInactiveOnPolicyContinue(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "oomcont")
	set.AddService(svc)

	cgDir := t.TempDir()
	svc.Record().SetCgroupPath(cgDir)
	svc.Record().SetOOMPolicy(OOMContinue)

	set.StartService(svc)
	if svc.Record().oomWatch != nil {
		t.Error("OOMContinue should not arm a watcher")
	}
}

func TestOOMWatcherInactiveWithoutCgroup(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "nocg")
	set.AddService(svc)
	svc.Record().SetOOMPolicy(OOMStop) // policy set but no cgroup

	set.StartService(svc)
	if svc.Record().oomWatch != nil {
		t.Error("missing cgroup path should not arm a watcher")
	}
}

// oomRun is a running service with oom-policy = kill on a directory that
// stands in for its cgroup. oomKill ends its main process as the kernel's
// OOM killer does: the count goes up, and SIGKILL.
func oomRun(t *testing.T, smooth bool) (set *ServiceSet, svc *ProcessService, oomKill func()) {
	t.Helper()
	set, _ = newTestSet()
	dir, cg := t.TempDir(), t.TempDir()
	events := filepath.Join(cg, "memory.events")
	writeMemoryEvents(t, events, 2, 0) // of earlier runs
	svc = NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir))
	svc.SetRestartDelay(0)
	svc.Record().SetSmoothRecovery(smooth)
	pid := startStopTest(t, set, svc, dir)
	set.queueMu.Lock()
	svc.Record().SetOOMPolicy(OOMKill)
	svc.Record().SetCgroupPath(cg)
	svc.Record().runCgroup.Store(nil)
	svc.Record().enterCgroup()
	svc.Record().armOOMWatcher()
	set.queueMu.Unlock()
	return set, svc, func() {
		writeMemoryEvents(t, events, 3, 0)
		killIfAlive(pid)
	}
}

func oomResult(set *ServiceSet, svc *ProcessService) string {
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	return svc.Record().failedBySlinitResult
}

// The kernel's OOM killer takes the main process itself: its exit comes
// before the next poll, and the run's result was "signal".
func TestOOMKillOfTheMainProcessIsTheResult(t *testing.T) {
	defer setOOMPollIntervalForTesting(time.Hour)()
	set, svc, oomKill := oomRun(t, false)
	oomKill()
	mustReachState(t, svc, StateStopped)
	if got := oomResult(set, svc); got != "oom-kill" {
		t.Errorf("result %q, want oom-kill", got)
	}
}

// Any other SIGKILL is not one.
func TestKillOfTheMainProcessIsNoOOMKill(t *testing.T) {
	defer setOOMPollIntervalForTesting(time.Hour)()
	set, svc, _ := oomRun(t, false)
	killIfAlive(svc.PID())
	mustReachState(t, svc, StateStopped)
	if got := oomResult(set, svc); got != "" {
		t.Errorf("result %q, want none", got)
	}
}

// With smooth recovery the next process runs in the same state: the poll
// that came after took the old kill for one of it, and killed it.
func TestOOMKillIsNotHeldAgainstTheRecoveredProcess(t *testing.T) {
	const poll = 300 * time.Millisecond
	defer setOOMPollIntervalForTesting(poll)()
	set, svc, oomKill := oomRun(t, true)
	old := svc.PID()
	oomKill()
	waitUntil(t, "the recovered process", func() bool { pid := svc.PID(); return pid > 0 && pid != old })
	for end := time.Now().Add(3 * poll); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if got := oomResult(set, svc); got != "" {
			t.Fatalf("the recovered process was given the result %q", got)
		}
	}
}

// A reload may give a running service another cgroup for its next start: the
// counts there are not this run's, nor are the processes.
func TestOOMKillIsLookedForInTheCgroupOfTheRun(t *testing.T) {
	defer setOOMPollIntervalForTesting(time.Hour)()
	for _, oom := range []bool{false, true} {
		set, svc, oomKill := oomRun(t, false)
		other := t.TempDir()
		if !oom {
			writeMemoryEvents(t, filepath.Join(other, "memory.events"), 9, 0)
		}
		runsIn(svc.Record(), other)
		want := ""
		if oom {
			want = "oom-kill"
			oomKill()
		} else {
			killIfAlive(svc.PID())
		}
		mustReachState(t, svc, StateStopped)
		if got := oomResult(set, svc); got != want {
			t.Errorf("OOM kill %v: result %q, want %q", oom, got, want)
		}
	}
}

// An on-demand service is STARTED before it has a process, and before the
// launch of the first makes its cgroup. Its watcher had found no file then,
// and looked again up to ten seconds later.
func TestOOMWatcherLooksAgainAtTheLaunch(t *testing.T) {
	defer setOOMPollIntervalForTesting(time.Hour)()
	set, _ := newTestSet()
	dir := t.TempDir()
	cg, sock := filepath.Join(dir, "cg"), filepath.Join(dir, "sock")
	svc := newOnDemand(t, set, "od", sock, []string{"/bin/sleep", "60"})
	svc.Record().SetCgroupPath(cg)
	svc.Record().SetOOMPolicy(OOMStop)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)

	if err := os.Mkdir(cg, 0755); err != nil {
		t.Fatal(err)
	}
	writeMemoryEvents(t, filepath.Join(cg, "memory.events"), 1, 0)
	time.Sleep(50 * time.Millisecond) // time for a wrong reaction
	if st := svc.State(); st != StateStarted {
		t.Fatalf("state %v before the launch", st)
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	mustReachState(t, svc, StateStopped)
}

// A policy that cannot act, for want of the memory controller, was silent
// about it. It is told once, not at each start.
func TestOOMPolicyWithoutMemoryControllerIsToldOnce(t *testing.T) {
	defer setOOMPollIntervalForTesting(time.Millisecond)()
	const told = "has no memory controller"
	log := &recordingLogger{}
	set := NewServiceSet(log)
	run := func(name, cgDir string, p OOMPolicy) *InternalService {
		svc := NewInternalService(set, name)
		set.AddService(svc)
		svc.Record().SetCgroupPath(cgDir)
		svc.Record().SetOOMPolicy(p)
		return svc
	}
	ranOut := func(svc *InternalService, cgDir string) {
		t.Helper()
		set.StartService(svc)
		writeMemoryEvents(t, filepath.Join(cgDir, "memory.events"), 1, 0)
		mustReachState(t, svc, StateStopped)
	}

	bare := t.TempDir()
	svc := run("bare", bare, OOMStop)
	set.StartService(svc)
	if n := log.count(told); n != 1 {
		t.Fatalf("told %d times at the first start, want once", n)
	}
	set.StopService(svc)
	mustReachState(t, svc, StateStopped)
	ranOut(svc, bare)
	if n := log.count(told); n != 1 {
		t.Errorf("told %d times, want once", n)
	}

	// An on-demand service's cgroup is there from the first launch only.
	late := filepath.Join(t.TempDir(), "cg")
	od := run("late", late, OOMStop)
	set.StartService(od)
	launched := func() {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		od.Record().oomWatchLaunched()
	}
	if err := os.Mkdir(late, 0755); err != nil {
		t.Fatal(err)
	}
	launched()
	launched()
	if n := log.count("'late': oom-policy"); n != 1 {
		t.Errorf("told %d times of one whose cgroup came with the launch, want once", n)
	}

	// Not for one with the controller, one whose policy is to do nothing,
	// and a cgroup that is not there.
	full := t.TempDir()
	writeMemoryEvents(t, filepath.Join(full, "memory.events"), 0, 0)
	ranOut(run("full", full, OOMStop), full)
	set.StartService(run("continue", t.TempDir(), OOMContinue))
	if !hasMemoryEvents(filepath.Join(t.TempDir(), "gone")) {
		t.Error("a cgroup that is not there is one without the controller")
	}
	if n := log.count(told); n != 2 {
		t.Errorf("told %d times, want twice: also of another service", n)
	}
}
