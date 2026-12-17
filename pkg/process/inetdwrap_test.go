package process

import (
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The command the child actually execs is the only thing that decides
// whether inetd semantics happen at all, and getting the composition
// wrong is silent: the service starts either way. These tests pin the
// argv.

func TestSocketAcceptFailsClosedWithoutTheHelper(t *testing.T) {
	// Starting with the listener on stdio instead is a different
	// protocol, not a degraded one, so it must be refused.
	_, _, err := StartProcess(ExecParams{
		ServiceName:  "svc",
		Command:      []string{"/bin/true"},
		SocketAccept: true,
		InetdPath:    "",
	})
	if err == nil {
		t.Fatal("socket-accept started without slinit-inetd")
	}
	if !strings.Contains(err.Error(), "slinit-inetd") {
		t.Errorf("error does not name the missing helper: %v", err)
	}
	if !strings.Contains(err.Error(), "socket-accept") {
		t.Errorf("error does not name the directive: %v", err)
	}
}

func TestInetdWrapOrderPutsTheRunnerOutside(t *testing.T) {
	// runner -> slinit-inetd -> program. The order matters: the
	// hardening has to land on the helper so the per-connection
	// children inherit it.
	p := ExecParams{
		Command:       []string{"/usr/bin/myserver", "-x"},
		SocketAccept:  true,
		InetdPath:     "/sbin/slinit-inetd",
		RunnerPath:    "/sbin/slinit-runner",
		MlockallFlags: 1,
	}
	// Mirror what StartProcess does before wrapping.
	p.Command = append([]string{p.InetdPath, "--"}, p.Command...)
	got := wrapWithRunner(p)

	if got[0] != "/sbin/slinit-runner" {
		t.Errorf("argv[0] = %q, want the runner outermost", got[0])
	}
	joined := strings.Join(got, " ")
	ri := strings.Index(joined, "slinit-runner")
	ii := strings.Index(joined, "slinit-inetd")
	pi := strings.Index(joined, "myserver")
	if !(ri < ii && ii < pi) {
		t.Errorf("order is wrong: %v", got)
	}
	if !strings.HasSuffix(joined, "/usr/bin/myserver -x") {
		t.Errorf("the real command is not last: %v", got)
	}
}

func TestNoInetdWrapWhenNotRequested(t *testing.T) {
	p := ExecParams{
		Command:    []string{"/usr/bin/myserver"},
		InetdPath:  "/sbin/slinit-inetd",
		RunnerPath: "/sbin/slinit-runner",
		// SocketAccept deliberately false: a discovered helper must not
		// wrap a service that never asked for it.
		MlockallFlags: 1,
	}
	got := strings.Join(wrapWithRunner(p), " ")
	if strings.Contains(got, "slinit-inetd") {
		t.Errorf("the helper was used without socket-accept: %s", got)
	}
}

// instanceLimits starts p, a socket-accept service whose instances print
// their limits, connects and returns what the instance said.
func instanceLimits(t *testing.T, p ExecParams) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	lf, err := l.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	// No fork: rlimit-nproc may be 1.
	p.Command = []string{"/bin/sh", "-c", `[ "${LISTEN_PID:-$$}" = $$ ] && echo pid ok; while read -r l; do echo "$l"; done < /proc/self/limits`}
	if p.SocketAcceptFDs == "listen-fds" {
		p.Command[2] = "{ " + p.Command[2] + "; } >&3"
	}
	p.ServiceName, p.SocketAccept, p.SocketFD = "svc", true, lf
	pid, _, err := StartProcess(p)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Kill(pid, unix.SIGKILL)
	conn, err := net.DialTimeout("tcp", l.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	b, err := io.ReadAll(conn)
	if err != nil {
		t.Error(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// rlimit-as, rlimit-data and rlimit-nproc are the instance's. Set on
// slinit-inetd, a Go program, 64M of address space kept it from starting.
func TestSocketAcceptRunsInstancesUnderSmallLimits(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not in PATH")
	}
	dir := t.TempDir()
	for _, n := range []string{"slinit-runner", "slinit-inetd"} {
		build := exec.Command("go", "build", "-o", filepath.Join(dir, n), "../../cmd/"+n)
		build.Env = append(build.Environ(), "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", n, err, out)
		}
	}
	small := []Rlimit{
		{Resource: unix.RLIMIT_AS, Soft: 64 << 20, Hard: 64 << 20},
		{Resource: unix.RLIMIT_DATA, Soft: 32 << 20, Hard: 32 << 20},
		{Resource: unix.RLIMIT_NPROC, Soft: 1, Hard: 2},
		{Resource: unix.RLIMIT_STACK, Soft: 1 << 20, Hard: 2 << 20},
	}
	smallText := []string{"pid ok", "Max address space 67108864 67108864 ",
		"Max data size 33554432 33554432 ", "Max processes 1 2 ", "Max stack size 1048576 2097152 "}
	nofile := func(soft uint64) []Rlimit {
		return append(small[:4:4], Rlimit{Resource: unix.RLIMIT_NOFILE, Soft: soft, Hard: 400})
	}
	runner := filepath.Join(dir, "slinit-runner")
	var warned string
	for name, c := range map[string]struct {
		p    ExecParams
		want []string
		warn bool
	}{
		"stdio": {ExecParams{RunnerPath: runner, Rlimits: nofile(345)}, append(smallText[:5:5], "Max open files 345 400 "), false},
		// One below the hard limit is what the Go runtime sets for itself.
		"listen-fds":     {ExecParams{RunnerPath: runner, SocketAcceptFDs: "listen-fds", Rlimits: nofile(399)}, append(smallText[:5:5], "Max open files 399 400 "), false},
		"without runner": {ExecParams{Rlimits: small}, smallText, false},
		// Neither is a reason to leave the limits on the helper, nor for
		// the helper to call what the filter kills it for.
		"getrlimit kills": {ExecParams{RunnerPath: runner, SeccompFilter: []string{"~getrlimit"}, SeccompErrorAction: "kill",
			Rlimits: small}, smallText, false},
		"prlimit64 logged": {ExecParams{RunnerPath: runner, SeccompFilter: []string{"~prlimit64"}, SeccompErrorAction: "log",
			Rlimits: small}, smallText, false},
		// The instance could not set them: as before, they bind the
		// helper, which has to fit in them.
		"prlimit64 refused": {ExecParams{RunnerPath: runner, SeccompFilter: []string{"~prlimit64"}, SeccompErrorAction: "EPERM",
			Rlimits: []Rlimit{{Resource: unix.RLIMIT_AS, Soft: 4 << 30, Hard: 4 << 30}}},
			[]string{"Max address space 4294967296 4294967296 "}, true},
	} {
		warned = ""
		c.p.InetdPath = filepath.Join(dir, "slinit-inetd")
		c.p.Warn = func(s string) { warned += s }
		got := instanceLimits(t, c.p)
		for _, want := range c.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in %q", name, want, got)
			}
		}
		if strings.Contains(warned, "prlimit64") != c.warn {
			t.Errorf("%s: warned %q", name, warned)
		}
	}
}
