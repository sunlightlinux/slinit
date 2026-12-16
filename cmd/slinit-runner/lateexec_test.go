package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func buildLateRunner(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH")
	}
	runner := filepath.Join(t.TempDir(), "slinit-runner")
	build := exec.Command(gobin, "build", "-o", runner, ".")
	build.Env = append(build.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v\n%s", err, out)
	}
	return runner
}

// 64 MiB of address space, 32 MiB of data, one process.
var lateLimitArgs = []string{
	fmt.Sprintf("--rlimit-late=%d:67108864:67108864", unix.RLIMIT_AS),
	fmt.Sprintf("--rlimit-late=%d:33554432:33554432", unix.RLIMIT_DATA),
	fmt.Sprintf("--rlimit-late=%d:1:1", unix.RLIMIT_NPROC),
}

// Nothing may be allocated once the limits are set. Copying the
// environment for the execve was: with 1 MB of it two starts in three
// failed, with a small one a few in a thousand.
func TestLateLimitsWithALargeEnvironment(t *testing.T) {
	runner := buildLateRunner(t)
	env := []string{"PATH=/usr/bin:/bin", "GOMEMLIMIT=1MiB"}
	for i := 0; i < 10000; i++ {
		env = append(env, fmt.Sprintf("V%05d=%s", i, strings.Repeat("x", 80)))
	}
	for name, extra := range map[string][]string{"plain": nil, "filter": {"--syscall-filter=@system-service"}} {
		t.Run(name, func(t *testing.T) {
			for i := 0; i < 25; i++ {
				cmd := exec.Command(runner, append(append(extra[:len(extra):len(extra)], lateLimitArgs...),
					"--", "/bin/sh", "-c", `ulimit -v; ulimit -d; [ "$V09999" ]`)...)
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				if err != nil || string(out) != "65536\n32768\n" {
					t.Fatalf("start %d: %v, %.300q", i, err, out)
				}
			}
		})
	}
}

// An execve that fails is reported as without the limits, though nothing
// can be allocated for it.
func TestLateLimitsExecFailure(t *testing.T) {
	runner := buildLateRunner(t)
	long := "/" + strings.Repeat("n", 2000)
	for _, c := range []struct {
		args []string
		want string
	}{
		{append(lateLimitArgs[:3:3], "--", "/nonexistent/x"), "slinit-runner: exec /nonexistent/x: no such file or directory\n"},
		{append(lateLimitArgs[:3:3], "--", "/etc/passwd"), "slinit-runner: exec /etc/passwd: permission denied\n"},
		{append(lateLimitArgs[:3:3], "--", long), ": file name too long\n"},
		{[]string{"--rlimit-late=9:200:100", "--", "/bin/true"}, "slinit-runner: setrlimit(9, 200, 100): invalid argument\n"},
	} {
		cmd := exec.Command(runner, c.args...)
		out, _ := cmd.CombinedOutput()
		if !strings.HasSuffix(string(out), c.want) || cmd.ProcessState.ExitCode() != 2 {
			t.Errorf("exit %d, %.200q, want 2, %q", cmd.ProcessState.ExitCode(), out, c.want)
		}
	}
}

// The Go runtime raises the soft limit of open files for itself; the
// service gets back the one the runner was started with.
func TestLateLimitsGiveBackNofile(t *testing.T) {
	runner := buildLateRunner(t)
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil || rl.Max < 400 {
		t.Skip("hard RLIMIT_NOFILE too low")
	}
	out, err := exec.Command("/bin/sh", append([]string{"-c", `ulimit -Sn 300; exec "$@"`, "sh", runner},
		append(lateLimitArgs[:3:3], "--", "/bin/sh", "-c", "ulimit -Sn; ulimit -Hn")...)...).CombinedOutput()
	if want := "300\n" + strconv.FormatUint(rl.Max, 10) + "\n"; err != nil || string(out) != want {
		t.Errorf("%v, %q, want %q", err, out, want)
	}
}
