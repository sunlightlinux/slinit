package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const stackStarts = 30 // one start in seven kept the limit by luck

// The execve of a program takes a stack limit set from outside back. The
// runner sets it before its own, so the program has it from the start.
func TestStackLimitReachesTheService(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not in PATH")
	}
	dir := t.TempDir()
	runner := filepath.Join(dir, "slinit-runner")
	build := exec.Command("go", "build", "-o", runner, "../../cmd/slinit-runner")
	build.Env = append(build.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	var own unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_STACK, &own); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "limits")
	run := func(soft, hard uint64, cmd string) string {
		t.Helper()
		_, ch, err := StartProcess(ExecParams{RunnerPath: runner, Command: []string{"/bin/sh", "-c", "{ " + cmd + "; } > " + out},
			Rlimits: []Rlimit{{Resource: unix.RLIMIT_STACK, Soft: soft, Hard: hard}}})
		if err != nil {
			t.Fatal(err)
		}
		if ex := <-ch; ex.Status.ExitStatus() != 0 {
			t.Fatalf("status %v", ex.Status)
		}
		b, _ := os.ReadFile(out)
		return strings.Join(strings.Fields(string(b)), " ")
	}
	lost := 0
	for range stackStarts {
		if got := run(1<<20, 2<<20, "ulimit -Ss; ulimit -Hs"); got != "1024 2048" {
			lost++
		}
	}
	if lost > 0 {
		t.Errorf("the limit was lost in %d of %d starts", lost, stackStarts)
	}
	if own.Max == unix.RLIM_INFINITY {
		if got := run(unix.RLIM_INFINITY, unix.RLIM_INFINITY, "ulimit -Ss"); got != "unlimited" {
			t.Errorf("unlimited: %q", got)
		}
	}
}

// Without the runner the limit is set again once the execve is over.
func TestStackLimitWithoutTheRunner(t *testing.T) {
	lost, warned := 0, 0
	for range stackStarts {
		pid, ch, err := StartProcess(ExecParams{Command: []string{"/bin/sleep", "60"},
			Rlimits: []Rlimit{{Resource: unix.RLIMIT_STACK, Soft: 1 << 20, Hard: 2 << 20}},
			Warn: func(m string) {
				if strings.Contains(m, "rlimit-stack") {
					warned++
				}
			}})
		if err != nil {
			t.Fatal(err)
		}
		var got unix.Rlimit
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if _ = unix.Prlimit(pid, unix.RLIMIT_STACK, nil, &got); got.Cur == 1<<20 && comm(pid) == "sleep" {
				// Past the execve: a second look, in case it was not.
				time.Sleep(20 * time.Millisecond)
				_ = unix.Prlimit(pid, unix.RLIMIT_STACK, nil, &got)
				if got.Cur == 1<<20 {
					break
				}
			}
		}
		if got != (unix.Rlimit{Cur: 1 << 20, Max: 2 << 20}) {
			lost++
		}
		_ = unix.Kill(pid, unix.SIGKILL)
		<-ch
	}
	if lost > 0 || warned != stackStarts {
		t.Errorf("the limit was lost in %d of %d starts, with %d warnings", lost, stackStarts, warned)
	}
}

func comm(pid int) string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	return strings.TrimSpace(string(b))
}

// A hard limit is raised from outside for slinit-inetd, once its execve is
// over (lowered here, which needs no privilege).
func TestWaitForGoProgram(t *testing.T) {
	if os.Getenv("SLINIT_TEST_SLEEP") != "" {
		time.Sleep(time.Minute)
	}
	lost := 0
	for range stackStarts {
		c := exec.Command(os.Args[0], "-test.run=^TestWaitForGoProgram$")
		c.Env = append(os.Environ(), "SLINIT_TEST_SLEEP=1")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		pid := c.Process.Pid
		waitForGoProgram(pid)
		want, got := unix.Rlimit{Cur: 1 << 20, Max: 2 << 20}, unix.Rlimit{}
		_ = unix.Prlimit(pid, unix.RLIMIT_STACK, &want, nil)
		time.Sleep(10 * time.Millisecond)
		_ = unix.Prlimit(pid, unix.RLIMIT_STACK, nil, &got)
		if got != want {
			lost++
		}
		_ = c.Process.Kill()
		_ = c.Wait()
	}
	if lost > 0 {
		t.Errorf("the limit was lost in %d of %d starts", lost, stackStarts)
	}
}
