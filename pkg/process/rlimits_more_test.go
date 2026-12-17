package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The rlimits added in 4.1 (nproc, rttime, nice, ...) go the same way
// as the old five: set from outside behind the start gate, before the
// service's own code runs.
//
// Through the runner, because the start gate is the runner's: started
// without one, the child reads its limits while slinit is still about
// to set them. On a developer's machine slinit won that race every
// time; on the Sunlight build machine the child did, and read the
// limits it was born with.
func TestMoreRlimitsReachTheService(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH")
	}
	dir := t.TempDir()
	runner := filepath.Join(dir, "slinit-runner")
	build := exec.Command(gobin, "build", "-o", runner, "../../cmd/slinit-runner")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v\n%s", err, out)
	}
	out := filepath.Join(dir, "limits")
	_, ch, err := StartProcess(ExecParams{
		RunnerPath: runner,
		Rlimits: []Rlimit{
			{Resource: unix.RLIMIT_NPROC, Soft: 4000, Hard: 4001},
			{Resource: unix.RLIMIT_RTTIME, Soft: 500000, Hard: 500000},
			{Resource: unix.RLIMIT_NICE, Soft: 0, Hard: 0},
		},
		// exec, so that nothing is forked under the limit of 4000: it
		// counts every process and thread of the user, and the suite
		// run in parallel on a 16-processor machine has more than
		// that. The shell could then not start cat, and the file was
		// empty.
		Command: []string{"/bin/sh", "-c", "exec cat /proc/self/limits > " + out},
	})
	if err != nil {
		t.Fatalf("StartProcess: %v", err)
	}
	<-ch
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{
		{"Max processes", "4000", "4001"},
		{"Max realtime timeout", "500000", "500000"},
		{"Max nice priority", "0", "0"},
	} {
		found := false
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(strings.TrimPrefix(line, want[0]))
			if strings.HasPrefix(line, want[0]) && len(f) >= 2 && f[0] == want[1] && f[1] == want[2] {
				found = true
			}
		}
		if !found {
			t.Errorf("%s is not %s %s:\n%s", want[0], want[1], want[2], b)
		}
	}
}

// RLIMIT_NPROC is set by the runner just before its exec, as AS and DATA
// are: prlimit'ed onto the multi-threaded runner after it drops to the
// service's user, a small limit would refuse the runtime its next thread.
func TestNprocIsARunnerRlimit(t *testing.T) {
	for _, r := range []int{unix.RLIMIT_AS, unix.RLIMIT_DATA, unix.RLIMIT_NPROC, unix.RLIMIT_STACK} {
		if !runnerRlimit(r) {
			t.Errorf("resource %d is not set by the runner", r)
		}
	}
	if runnerRlimit(unix.RLIMIT_NOFILE) {
		t.Error("RLIMIT_NOFILE moved to the runner")
	}
}

// RLIMIT_NOFILE is set from outside and passed to the runner as well: what
// the runner's Go runtime does to it at startup may come after slinit's.
func TestNofileIsPassedToTheRunner(t *testing.T) {
	args := wrapWithRunner(ExecParams{RunnerPath: "/r", Command: []string{"/bin/true"},
		Rlimits: []Rlimit{{Resource: unix.RLIMIT_CORE}, {Resource: unix.RLIMIT_NOFILE, Soft: 1023, Hard: 1024}}})
	if got := strings.Join(args, " "); got != "/r --rlimit-nofile=1023:1024 -- /bin/true" {
		t.Errorf("runner command line %q", got)
	}
}

// Every limit is set, also after one the kernel refuses.
func TestApplyRlimitsGoesOn(t *testing.T) {
	c := exec.Command("sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	pid := c.Process.Pid
	bad := Rlimit{Resource: unix.RLIMIT_CORE, Soft: 2, Hard: 1} // EINVAL
	errs := applyRlimits(pid, []Rlimit{bad, {Resource: unix.RLIMIT_FSIZE, Soft: 1 << 20, Hard: 1 << 20}, {Resource: 99}})
	if len(errs) != 2 || !strings.Contains(errs[0].Error(), "rlimit-core = 2:1: ") || !strings.Contains(errs[1].Error(), "rlimit 99 = 0:0: ") {
		t.Errorf("errors %v; want both refusals", errs)
	}
	var got unix.Rlimit
	if err := unix.Prlimit(pid, unix.RLIMIT_FSIZE, nil, &got); err != nil || got.Cur != 1<<20 {
		t.Errorf("the limit after the refused one: %+v, %v", got, err)
	}
}
