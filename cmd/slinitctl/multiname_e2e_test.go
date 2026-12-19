package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// e2eDaemon builds slinit and slinitctl, starts slinit -u over svcs in a
// fresh user, PID and mount namespace (everything it starts dies with
// the test) and returns a runner for slinitctl against it, and the
// services directory. Skipped under -short and where user namespaces
// are not permitted.
func e2eDaemon(t *testing.T, svcs map[string]string) (func(args ...string) (int, string, string), string) {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e test skipped under -short")
	}
	if err := exec.Command("unshare", "-Urpfm", "--mount-proc", "true").Run(); err != nil {
		t.Skipf("unshare -Urpfm not permitted here: %v", err)
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	bin := t.TempDir()
	for pkg, name := range map[string]string{"../slinit": "slinit", ".": "slinitctl"} {
		if out, err := exec.Command(gobin, "build", "-o", filepath.Join(bin, name), pkg).CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, out)
		}
	}
	dir := t.TempDir()
	sd := filepath.Join(dir, "sd")
	if err := os.MkdirAll(filepath.Join(sd, "boot.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range svcs {
		if err := os.WriteFile(filepath.Join(sd, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rd.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	daemon := exec.CommandContext(ctx, "unshare", "-Urpfm", "--mount-proc", "--kill-child", "sh", "-c",
		`"$B/slinit" -u -d "$D/sd" -p "$D/sock" -B --log-file "$D/log" -F 3 & wait`)
	daemon.Env = append(os.Environ(), "B="+bin, "D="+dir)
	daemon.ExtraFiles = []*os.File{wr}
	if err := daemon.Start(); err != nil {
		cancel()
		t.Fatalf("start slinit: %v", err)
	}
	wr.Close()
	t.Cleanup(func() { cancel(); daemon.Wait() })
	rd.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := rd.Read(make([]byte, 256)); err != nil {
		log, _ := os.ReadFile(filepath.Join(dir, "log"))
		t.Fatalf("slinit not ready: %v\n%s", err, log)
	}
	env := append(os.Environ(), "DINIT_SOCKET_PATH=", "SLINIT_SOCKET_PATH="+filepath.Join(dir, "sock"),
		"XDG_RUNTIME_DIR="+dir, "HOME="+dir, "XDG_CONFIG_HOME="+dir)
	return func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(filepath.Join(bin, "slinitctl"), args...)
		cmd.Env = env
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		done := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			t.Fatalf("slinitctl %v: %v", args, err)
		}
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-done
			return -1, stdout.String(), stderr.String()
		}
		return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	}, sd
}

// The verbs that act on every name since 4.15.0, against a live slinit:
// each name is acted on (not only the first), an option after a name is
// ignored as it was before, enable checks every name before it enables
// any, and --now starts (stops) every service once all are enabled
// (disabled).
func TestMultiNameVerbsE2E(t *testing.T) {
	const sleeper = "type = process\ncommand = /bin/sleep 1000\n"
	svcs := map[string]string{
		"boot": "type = internal\nwaits-for.d = boot.d\n",
		"r1":   "type = internal\n", "r2": "type = internal\n",
		"u1": "type = internal\n", "u2": "type = internal\n",
		"t1": "type = triggered\n", "t2": "type = triggered\n",
	}
	for _, n := range []string{"k1", "k2", "k3", "w1", "w2", "e1", "e2", "n1", "n2", "d1", "d2", "v1", "o1", "o2", "o3"} {
		svcs[n] = sleeper
	}
	for _, n := range []string{"f1", "f2", "f3", "f4"} {
		svcs[n] = "type = scripted\ncommand = /bin/false\n"
	}
	ctl, sd := e2eDaemon(t, svcs)

	must := func(want int, args ...string) string {
		t.Helper()
		rc, out, errOut := ctl(args...)
		if rc != want {
			t.Fatalf("slinitctl %q: exit %d, want %d\n%s%s", args, rc, want, out, errOut)
		}
		return out
	}
	// state polls is-started (0 STARTED, 1 not) until it is want.
	state := func(name string, want int) {
		t.Helper()
		rc := -1
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if rc, _, _ = ctl("is-started", name); rc == want {
				return
			}
		}
		t.Errorf("is-started %s: %d, want %d", name, rc, want)
	}
	linked := func(name string, want bool) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(sd, "boot.d", name)); (err == nil) != want {
			t.Errorf("boot.d/%s: link there %v, want %v", name, err == nil, want)
		}
	}

	// signal / kill: every name; an option after the first is ignored,
	// as it was (it used to be a usage error in 4.15.0's first cut).
	for _, n := range []string{"k1", "k2", "k3", "w1"} {
		must(0, "start", n)
	}
	must(0, "signal", "KILL", "k1", "k2")
	state("k1", 1)
	state("k2", 1)
	must(0, "signal", "CONT", "w1", "-l")
	must(0, "signal", "CONT", "w1", "--list")
	must(2, "kill", "--kill-whom=control", "w1")
	must(0, "kill", "--kill-whom", "all", "-s", "CONT", "w1")
	must(0, "signal", "--kill-whom=main", "CONT", "w1")
	must(0, "kill", "--kill-whom=main", "-s", "KILL", "k3", "--list")
	state("k3", 1)
	state("w1", 0)

	// show: every name, a blank line between them.
	if out := must(0, "show", "-p", "Id", "w1", "w2"); out != "Id=w1\n\nId=w2\n" {
		t.Errorf("show -p Id w1 w2: %q", out)
	}

	// reload: the second description is re-read too.
	must(1, "is-started", "r1")
	must(1, "is-started", "r2")
	if err := os.WriteFile(filepath.Join(sd, "r2"), []byte("type = internal\ndescription = changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	must(0, "reload", "r1", "r2")
	if out := must(0, "show", "-p", "Description", "r2"); out != "Description=changed\n" {
		t.Errorf("reload r1 r2 left r2's description: %q", out)
	}

	// trigger: both start.
	must(0, "--no-wait", "start", "t1")
	must(0, "--no-wait", "start", "t2")
	must(0, "trigger", "t1", "t2")
	state("t1", 0)
	state("t2", 0)

	// unload: both go.
	must(1, "is-started", "u1")
	must(1, "is-started", "u2")
	must(0, "unload", "u1", "u2")
	if out := must(0, "list"); regexp.MustCompile(`\bu[12]\b`).MatchString(out) {
		t.Errorf("unload u1 u2 left:\n%s", out)
	}

	// reset-failed: every name; --all after a name means nothing, as
	// it never did.
	for _, n := range []string{"f1", "f2", "f3", "f4"} {
		must(1, "start", n)
	}
	must(0, "reset-failed", "f1", "f2")
	must(1, "is-failed", "f2")
	must(0, "reset-failed", "f3", "--all")
	must(1, "is-failed", "f3")
	must(0, "is-failed", "f4")

	// enable / disable: every name, the link of each made and removed.
	must(0, "enable", "e1", "e2")
	state("e2", 0)
	linked("e2", true)
	must(0, "disable", "e1", "e2")
	linked("e2", false)

	// enable --now: both enabled and stopped; --now starts them.
	must(0, "enable", "n1")
	must(0, "enable", "n2")
	must(0, "stop", "n1")
	must(0, "stop", "n2")
	state("n2", 1)
	must(0, "enable", "--now", "n1", "n2")
	state("n1", 0)
	state("n2", 0)

	// disable --now: started by hand as well, so disable alone leaves
	// them running; --now stops them.
	must(0, "enable", "d1", "d2")
	must(0, "start", "d1")
	must(0, "start", "d2")
	must(0, "disable", "--now", "d1", "d2")
	state("d1", 1)
	state("d2", 1)

	// enable checks every name first: a missing one enables nothing.
	must(1, "enable", "--now", "nosuch", "v1")
	must(1, "enable", "v1", "nosuch")
	state("v1", 1)
	linked("v1", false)

	// Offline the same: no link for o1, and with good names, a link each.
	must(1, "-o", "-d", sd, "enable", "nosuch", "o1")
	must(1, "-o", "-d", sd, "enable", "o1", "nosuch")
	linked("o1", false)
	must(0, "-o", "-d", sd, "enable", "o2", "o3")
	linked("o2", true)
	linked("o3", true)
	must(0, "-o", "-d", sd, "disable", "o2", "o3")
	linked("o2", false)
	linked("o3", false)

	// disable goes on past a name it cannot disable, as systemctl's.
	must(0, "-o", "-d", sd, "enable", "o2")
	ctl("-o", "-d", sd, "disable", "nosuch", "o2")
	linked("o2", false)
}
