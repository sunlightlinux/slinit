package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
		{[]string{"--rlimit-late=9:200:100", "--", "/bin/true"}, "slinit-runner: rlimit-as = 200:100: invalid argument\n"},
	} {
		cmd := exec.Command(runner, c.args...)
		out, _ := cmd.CombinedOutput()
		if !strings.HasSuffix(string(out), c.want) || cmd.ProcessState.ExitCode() != 2 {
			t.Errorf("exit %d, %.200q, want 2, %q", cmd.ProcessState.ExitCode(), out, c.want)
		}
	}
}

// The seccomp filters and no-new-privs go in together with the limits, and
// no differently than without them. Nothing else would show a service that
// starts unfiltered.
func TestLateLimitsInstallTheFilters(t *testing.T) {
	runner := buildLateRunner(t)
	field := func(status, name string) int {
		for _, l := range strings.Split(status, "\n") {
			if v, ok := strings.CutPrefix(l, name+":"); ok {
				n, err := strconv.Atoi(strings.TrimSpace(v))
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		return -1
	}
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skip(err)
	}
	have := field(string(b), "Seccomp_filters")
	if have < 0 || field(string(b), "NoNewPrivs") != 0 {
		t.Skip("no Seccomp_filters in /proc/self/status, or no-new-privs set already")
	}
	for _, c := range []struct {
		name    string
		args    []string
		filters int
		denied  bool
	}{
		{"none", nil, 0, false},
		{"filter", []string{"--syscall-filter=~mkdir", "--syscall-filter=mkdirat", "--syscall-action=EPERM"}, 1, true},
		// The io_uring filters, which go in first, set no-new-privs too,
		// but not for a list that refuses io_uring altogether.
		{"filter without io_uring", []string{"--syscall-filter=~mkdir", "--syscall-filter=mkdirat",
			"--syscall-filter=io_uring_setup", "--syscall-action=EPERM"}, 1, true},
		{"filter and log", []string{"--syscall-filter=~mkdir", "--syscall-filter=mkdirat", "--syscall-action=EPERM", "--syscall-log=umask"}, 2, true},
	} {
		for _, late := range [][]string{nil, lateLimitArgs[:2]} {
			dir := filepath.Join(t.TempDir(), "d")
			args := append(append(c.args[:len(c.args):len(c.args)], late...),
				"--", "/bin/sh", "-c", `cat /proc/self/status; exec mkdir "$1"`, "sh", dir)
			cmd := exec.Command(runner, args...)
			var out, errOut strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &errOut
			err := cmd.Run()
			if out.Len() == 0 {
				t.Fatalf("%s, late %v: %v, %q", c.name, late != nil, err, errOut.String())
			}
			nnp := 0
			if c.filters > 0 {
				nnp = 1
			}
			if got := field(out.String(), "Seccomp_filters") - have; got != c.filters {
				t.Errorf("%s, late %v: %d filters installed, want %d", c.name, late != nil, got, c.filters)
			}
			if got := field(out.String(), "NoNewPrivs"); got != nnp {
				t.Errorf("%s, late %v: NoNewPrivs %d, want %d", c.name, late != nil, got, nnp)
			}
			_, serr := os.Stat(dir)
			if denied := serr != nil; denied != c.denied || (err != nil) != c.denied ||
				c.denied && !strings.Contains(errOut.String(), "not permitted") &&
					!strings.Contains(errOut.String(), "Permission denied") { // uutils' mkdir, for EPERM too
				t.Errorf("%s, late %v: mkdir denied %v, want %v: %v, %q", c.name, late != nil, denied, c.denied, err, errOut.String())
			}
		}
	}
}

// A limit above the hard one that the kernel refuses to raise is the
// nearest it allows, with a word about it, as systemd has it. It kept the
// service from starting. (With the capability, the container suite's case
// 37.)
func TestLateLimitAboveTheHardOne(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may raise it")
	}
	runner := buildLateRunner(t)
	for _, c := range []struct{ spec, want string }{
		{"524288000:18446744073709551615", "512000\n1048576\n"},
		{"18446744073709551615:18446744073709551615", "1048576\n1048576\n"},
		{"524288000:1073741824", "512000\n1048576\n"},
	} {
		cmd := exec.Command("/bin/sh", "-c", `ulimit -d 1048576; exec "$@"`, "sh", runner,
			fmt.Sprintf("--rlimit-late=%d:%s", unix.RLIMIT_DATA, c.spec), "--", "/bin/sh", "-c", "ulimit -Sd; ulimit -Hd")
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		warned := strings.Contains(errOut.String(), "rlimit-data = ") && strings.Contains(errOut.String(), "stays 1073741824")
		if err != nil || out.String() != c.want || warned == strings.HasSuffix(c.spec, ":1073741824") {
			t.Errorf("%s: %v, %q, %q, want %q", c.spec, err, out.String(), errOut.String(), c.want)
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

// slinit sets rlimit-nofile on the runner from outside, before it opens
// the start gate. When the runner's runtime had already started, what it
// gave back at the exec was the limit from before that.
func TestNofileSetWhileAtTheGate(t *testing.T) {
	runner := buildLateRunner(t)
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil || rl.Max < 1000 {
		t.Skip("hard RLIMIT_NOFILE too low")
	}
	for name, args := range map[string][]string{"plain": nil, "late": lateLimitArgs} {
		for _, want := range []unix.Rlimit{{Cur: 345, Max: rl.Max}, {Cur: 400, Max: 500}, {Cur: 500, Max: 500}} {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/sh", append([]string{"-c", `ulimit -Sn 300; exec "$@"`, "sh", runner},
				append(args[:len(args):len(args)], "--", "/bin/sh", "-c", "ulimit -Sn; ulimit -Hn")...)...)
			cmd.Env = append(os.Environ(), startGateEnv+"=3")
			cmd.ExtraFiles = []*os.File{r}
			var out strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			r.Close()
			// The runtime has started once it has raised the soft limit.
			for i := 0; ; i++ {
				var cur unix.Rlimit
				if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_NOFILE, nil, &cur); err != nil {
					t.Fatal(err)
				}
				if cur.Cur > 300 && cur.Cur == rl.Max-1 {
					break
				}
				if i == 1000 {
					t.Fatalf("the runner did not raise its soft limit: %+v", cur)
				}
				time.Sleep(5 * time.Millisecond)
			}
			if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_NOFILE, &want, nil); err != nil {
				t.Fatal(err)
			}
			w.Close()
			err = cmd.Wait()
			if got := fmt.Sprintf("%d\n%d\n", want.Cur, want.Max); err != nil || out.String() != got {
				t.Errorf("%s: %v, %q, want %q", name, err, out.String(), got)
			}
		}
	}
}

// --rlimit-nofile is the limit the service gets, also one the runtime could
// have set itself (soft one below hard) and whatever the runtime's startup
// made of the one slinit set from outside. A refused one changes nothing.
func TestRlimitNofileFlag(t *testing.T) {
	runner := buildLateRunner(t)
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil || rl.Max < 1000 || rl.Max == unix.RLIM_INFINITY {
		t.Skip("hard RLIMIT_NOFILE out of range")
	}
	max := strconv.FormatUint(rl.Max, 10)
	below := strconv.FormatUint(rl.Max-1, 10)
	for name, args := range map[string][]string{"plain": nil, "late": lateLimitArgs} {
		for _, c := range []struct{ spec, want string }{
			{below + ":" + max, below + "\n" + max + "\n"},
			{"499:500", "499\n500\n"},
			{"345:" + max, "345\n" + max + "\n"},
			{"500:500", "500\n500\n"},
			{"600:500", "300\n" + max + "\n"},
		} {
			cmd := exec.Command("/bin/sh", append([]string{"-c", `ulimit -Sn 300; exec "$@"`, "sh", runner, "--rlimit-nofile=" + c.spec},
				append(args[:len(args):len(args)], "--", "/bin/sh", "-c", "ulimit -Sn; ulimit -Hn")...)...)
			var out, errOut strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &errOut
			err := cmd.Run()
			if err != nil || out.String() != c.want || (errOut.Len() != 0) != (c.spec == "600:500") {
				t.Errorf("%s %s: %v, %q, %q, want %q", name, c.spec, err, out.String(), errOut.String(), c.want)
			}
		}
	}
}
