package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMainHelper is main for runMain.
func TestMainHelper(t *testing.T) {
	args, ok := os.LookupEnv("SLINITCTL_TEST_ARGS")
	if !ok {
		t.Skip("runs in a child of the others")
	}
	os.Args = append([]string{"slinitctl"}, strings.Split(args, "\x1f")...)
	main()
	os.Exit(0)
}

// runMain runs the command line against the daemon behind sock.
func runMain(t *testing.T, stdout *os.File, sock string, args ...string) (rc int, out, errs string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainHelper$")
	cmd.Env = []string{"SLINITCTL_TEST_ARGS=" + strings.Join(append([]string{"--socket-path", sock}, args...), "\x1f")}
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	if stdout != nil {
		cmd.Stdout = stdout
	}
	err := cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), o.String(), e.String()
}

// Every variable and every service named counts, or the call fails: the
// second and later ones were left out with exit status 0.
func TestEveryArgumentCounts(t *testing.T) {
	set, conn := editTestDaemon(t)
	sock := conn.RemoteAddr().String()
	for _, n := range []string{"a", "b"} {
		addEditTestService(set, n, t.TempDir())
	}
	getenv := func(name string) string {
		_, out, _ := runMain(t, nil, sock, "getallenv", name)
		return strings.ReplaceAll(strings.TrimSpace(out), "\n", ",")
	}
	run := func(want int, args ...string) {
		t.Helper()
		if rc, out, errs := runMain(t, nil, sock, args...); rc != want {
			t.Errorf("%q: exit %d, want %d: %s%s", args, rc, want, out, errs)
		}
	}
	run(0, "setenv", "a", "A=1", "B=2", "C=x y")
	if got := getenv("a"); got != "A=1,B=2,C=x y" {
		t.Errorf("setenv of three: %q", got)
	}
	run(2, "setenv", "a", "A=two", "words") // and sets nothing
	run(2, "setenv", "a", "A=3", "=1")
	run(0, "unsetenv", "a", "B", "C")
	if got := getenv("a"); got != "A=1" {
		t.Errorf("after unsetenv of two: %q", got)
	}
	run(0, "setenv-global", "G=1", "H=2")
	run(2, "setenv-global", "G=5", "H")
	run(2, "set-environment", "G=5", "H")
	if _, out, _ := runMain(t, nil, sock, "getallenv-global"); out != "G=1\nH=2\n" {
		t.Errorf("setenv-global of two: %q", out)
	}
	run(0, "unsetenv-global", "G", "H")
	if _, out, _ := runMain(t, nil, sock, "getallenv-global"); strings.Contains(out, "=") {
		t.Errorf("unsetenv-global of two: %q", out)
	}
	run(0, "setenv", "b", "B=1")
	run(0, "reset-env", "a", "b")
	if got := getenv("b"); strings.Contains(got, "=") {
		t.Errorf("reset-env of two left b %q", got)
	}
	run(0, "unpin", "a", "b")
	for _, verb := range []string{"unpin", "pause", "continue", "freeze", "thaw", "once", "untrigger", "reload-signal", "reset-env"} {
		if rc, _, errs := runMain(t, nil, sock, verb, "a", "nosuch"); rc != 1 || !strings.Contains(errs, "nosuch") {
			t.Errorf("%s a nosuch: exit %d, %q", verb, rc, errs)
		}
	}
	if _, _, errs := runMain(t, nil, sock, "status", "nosuch1", "nosuch2"); !strings.Contains(errs, "nosuch1") || !strings.Contains(errs, "nosuch2") {
		t.Errorf("status of two unknown ones: %q", errs)
	}
}

// What a script saves and a full disk loses is a failure.
func TestFullDiskFails(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer full.Close()
	set, conn := editTestDaemon(t)
	addEditTestService(set, "a", t.TempDir())
	set.GlobalSetEnv("X", "1")
	for _, args := range [][]string{
		{"list"}, {"list", "--json=short"}, {"status", "a", "--json=short"}, {"status"}, {"getallenv-global"},
		{"graph"}, {"list-dependencies", "a"},
		{"status", "a"}, {"status5", "a"}, {"show", "a"}, {"boot-time"}, {"list5"}, {"dependents", "a"},
		{"query-name", "a"}, {"query-load-mech"}, {"log-level"}, {"getallenv", "a"},
		{"platform"}, {"help"}, {"--help"}, {"--version"}, {"status", "--help"}, {"completion", "bash"},
	} {
		if rc, _, errs := runMain(t, full, conn.RemoteAddr().String(), args...); rc != 1 || !strings.Contains(errs, "no space left") {
			t.Errorf("%q to a full disk: exit %d, %q", args, rc, errs)
		}
	}
}

// The exit status of an is-* query is its answer, and a command that did
// what it was asked did it, wherever the words went.
func TestFullDiskKeepsAnswers(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer full.Close()
	set, conn := editTestDaemon(t)
	addEditTestService(set, "a", t.TempDir())
	for want, args := range map[int][]string{0: {"setenv", "a", "A=1"}, 3: {"is-active", "a"}} {
		if rc, _, errs := runMain(t, full, conn.RemoteAddr().String(), args...); rc != want {
			t.Errorf("%q to a full disk: exit %d, want %d: %s", args, rc, want, errs)
		}
	}
}

func TestRefusalsInWords(t *testing.T) {
	set, conn := editTestDaemon(t)
	for _, n := range []string{"a", "b"} {
		addEditTestService(set, n, t.TempDir())
	}
	sock := conn.RemoteAddr().String()
	if rc, _, errs := runMain(t, nil, sock, "add-dep", "a", "waits-for", "b"); rc != 0 {
		t.Fatalf("add-dep: exit %d, %s", rc, errs)
	}
	for _, c := range []struct {
		rc   int
		want string
		args []string
	}{
		{1, "a service cannot depend on itself", []string{"add-dep", "a", "waits-for", "a"}},
		{1, "cycle", []string{"add-dep", "b", "waits-for", "a"}},
		{2, `bad depth "x"`, []string{"list-dependencies", "--depth", "x", "a"}},
		{2, `bad depth "-1"`, []string{"list-dependencies", "a", "--depth=-1"}},
	} {
		if rc, _, errs := runMain(t, nil, sock, c.args...); rc != c.rc || !strings.Contains(errs, c.want) {
			t.Errorf("%q: exit %d, want %d and %q: %s", c.args, rc, c.rc, c.want, errs)
		}
	}
}

// A value with a newline is one line, and cannot pass for a variable.
func TestEnvironmentOneLineEach(t *testing.T) {
	set, conn := editTestDaemon(t)
	addEditTestService(set, "a", t.TempDir())
	sock := conn.RemoteAddr().String()
	const want = "A=x y 'z'\nB=$'1\\nC=2'\n"
	set.GlobalSetEnv("A", "x y 'z'")
	set.GlobalSetEnv("B", "1\nC=2")
	if rc, _, errs := runMain(t, nil, sock, "setenv", "a", "A=x y 'z'", "B=1\nC=2"); rc != 0 {
		t.Fatal(errs)
	}
	for _, args := range [][]string{{"show-environment"}, {"getallenv-global"}, {"getallenv", "a"}} {
		if _, out, _ := runMain(t, nil, sock, args...); out != want {
			t.Errorf("%q: %q, want %q", args, out, want)
		}
	}
}

// systemctl takes a command's options before it too: --failed alone
// lists the failed, --now disable x is disable --now x. Each was
// "Unknown command".
func TestVerbOptionsBeforeTheCommand(t *testing.T) {
	set, conn := editTestDaemon(t)
	sock := conn.RemoteAddr().String()
	addEditTestService(set, "a", t.TempDir())
	_, want, _ := runMain(t, nil, sock, "list", "--failed")
	for _, args := range [][]string{
		{"--failed"}, {"--failed", "list"}, {"--state=failed"}, {"--state", "failed", "list-units"},
	} {
		if rc, out, errs := runMain(t, nil, sock, args...); rc != 0 || out != want {
			t.Errorf("%q: exit %d, %q %q; want %q", args, rc, out, errs, want)
		}
	}
	if rc, out, errs := runMain(t, nil, sock, "-t", "service"); rc != 0 || !strings.Contains(out, "a") {
		t.Errorf("-t service: exit %d, %q %q", rc, out, errs)
	}
	if rc, out, errs := runMain(t, nil, sock, "--value", "--property", "ActiveState", "show", "a"); rc != 0 || out != "inactive\n" {
		t.Errorf("--value --property ActiveState show a: exit %d, %q %q", rc, out, errs)
	}
	// A command that has not got the option refuses it, as before.
	if rc, _, errs := runMain(t, nil, sock, "--now", "status", "a"); rc != exitUsage || !strings.Contains(errs, "--now") {
		t.Errorf("--now status a: exit %d, %q", rc, errs)
	}
}

// -q after a command without an option of its own, as systemctl takes it:
// it was a usage error, so `enable --quiet x` in a package hook did
// nothing.
func TestQuietAfterAnyCommand(t *testing.T) {
	set, conn := editTestDaemon(t)
	sock := conn.RemoteAddr().String()
	addEditTestService(set, "a", t.TempDir())
	if _, out, _ := runMain(t, nil, sock, "unpin", "a"); out == "" {
		t.Fatal("unpin says nothing, so it cannot show that -q silences it")
	}
	for _, args := range [][]string{{"unpin", "a", "-q"}, {"unpin", "--quiet", "a"}} {
		if rc, out, errs := runMain(t, nil, sock, args...); rc != 0 || out != "" {
			t.Errorf("%q: exit %d, %q %q; want a silent success", args, rc, out, errs)
		}
	}
}
