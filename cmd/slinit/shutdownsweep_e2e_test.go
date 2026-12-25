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
)

// The final sweep SIGKILLs every process, and the event loop that reaped
// them has returned by then. Nothing collected the killed: each stayed a
// zombie holding a task slot. With the system at its task limit (here a
// respawning loop filling RLIMIT_NPROC once slinit is up, as a fork bomb
// would) the shutdown hook's fork then failed with EAGAIN and the hook
// never ran.
//
// The limit is prlimit's: dash has no `ulimit -u`, said so and went on, and
// the loop then had only the machine's limit, which on a CI runner took the
// machine. The loop has a bound of its own as well.
func TestShutdownHookRunsAfterSweepAtTaskLimit(t *testing.T) {
	const limit = 150
	if _, err := exec.LookPath("prlimit"); err != nil {
		t.Skip("prlimit not available")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sd"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sd", "boot"),
		[]byte("type = process\ncommand = /bin/sleep 1000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// "command eval" keeps dash's loop going where a fork fails.
	r := startNS(t, dir, fmt.Sprintf(`limit=%d`, limit)+`
mount -t tmpfs none /run && mount -t tmpfs none /etc || exit 1
mkdir /etc/slinit
printf '#!/bin/sh\necho "$1" >"$D/hook"\nexit 1\n' >/etc/slinit/shutdown-hook
chmod 755 /etc/slinit/shutdown-hook
prlimit --pid $$ --nproc=$limit:$limit || exit 1
( until [ -e "$D/go" ]; do sleep 0.05; done; trap '' TERM
  n=0; while [ $n -lt $((2*limit)) ]; do command eval 'sleep 1000 &' && n=$((n+1)); done ) 2>/dev/null &
exec "$B/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/log" -B
`)
	sock := filepath.Join(dir, "sock")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	logged := func() string { b, _ := os.ReadFile(filepath.Join(dir, "log")); return string(b) }
	pollUntil := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) || r.wait(0) {
				t.Fatalf("%s: not so\nstderr:\n%s\nlog:\n%s", what, r.stderr.String(), logged())
			}
		}
	}
	pollUntil("boot started", func() bool {
		return exec.Command(ctl, "-p", sock, "is-started", "boot").Run() == nil
	})
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	pollUntil("the loop reaches the task limit", func() bool {
		n := nsTasks(t, r)
		if n > limit {
			t.Fatalf("%d tasks in the namespace: the limit of %d does not hold", n, limit)
		}
		return n == limit
	})
	if err := exec.Command(ctl, "-p", sock, "poweroff").Run(); err != nil {
		t.Fatalf("slinitctl poweroff: %v\nlog:\n%s", err, logged())
	}
	ended := r.wait(20 * time.Second)
	log := logged()
	hook, _ := os.ReadFile(filepath.Join(dir, "hook"))
	if !ended {
		t.Fatalf("PID 1 still up 20s after poweroff\nlog:\n%s", log)
	}
	if strings.TrimSpace(string(hook)) != "poweroff" {
		t.Errorf("the shutdown hook did not run after the sweep (hook=%q)\nlog:\n%s", hook, log)
	}
}

// nsTasks counts the tasks, threads too, that r's namespaces hold: those in
// its PID namespace, and unshare, which is in the user namespace alone.
func nsTasks(t *testing.T, r *nsRun) (n int) {
	t.Helper()
	unshare := strconv.Itoa(r.cmd.Process.Pid)
	kids, err := os.ReadFile("/proc/" + unshare + "/task/" + unshare + "/children")
	if err != nil {
		t.Skipf("no list of children in /proc: %v", err)
	}
	init := strings.TrimSpace(string(kids))
	ns, err := os.Readlink("/proc/" + init + "/ns/pid")
	if err != nil {
		t.Fatalf("the namespace of %q: %v", init, err)
	}
	n = 1
	links, _ := filepath.Glob("/proc/[0-9]*/ns/pid")
	for _, l := range links {
		if to, err := os.Readlink(l); err != nil || to != ns {
			continue
		}
		tasks, _ := os.ReadDir(filepath.Join(filepath.Dir(filepath.Dir(l)), "task"))
		n += len(tasks)
	}
	return n
}
