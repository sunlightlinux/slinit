package shutdown

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// withSleepHook installs an executable hook and points the lookup at it,
// returning the path the hook appends its arguments to.
func withSleepHook(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	hook := filepath.Join(dir, "sleep-hook")
	log := filepath.Join(dir, "calls")
	body := "#!/bin/sh\n" + strings.ReplaceAll(script, "@LOG@", log) + "\n"
	if err := os.WriteFile(hook, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	prev := sleepHookPaths
	sleepHookPaths = []string{hook}
	t.Cleanup(func() { sleepHookPaths = prev })
	return log
}

// withFakePowerState points the sysfs write at a temp file that already
// advertises the state, so Suspend's support check passes and the write
// lands somewhere harmless.
func withFakePowerState(t *testing.T, supported string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(f, []byte(supported+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	prev := powerStatePath
	powerStatePath = f
	t.Cleanup(func() { powerStatePath = prev })
	return f
}

// The hook has to bracket the kernel write: "pre" before, "post" after.
// For suspend-to-RAM the post call is the first thing that runs after
// the machine wakes, which is the whole reason it exists.
func TestSleepHookBracketsTheWrite(t *testing.T) {
	state := withFakePowerState(t, "freeze mem disk")
	log := withSleepHook(t, `echo "$1 $2 $3" >> @LOG@; cat `+state+` >> @LOG@`)

	if err := Suspend("mem", nil); err != nil {
		t.Fatalf("Suspend: %v", err)
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("hook never ran: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected two hook calls with a state read each, got %q", lines)
	}
	if lines[0] != "pre suspend mem" {
		t.Errorf("first call: got %q, want \"pre suspend mem\"", lines[0])
	}
	if lines[2] != "post suspend mem" {
		t.Errorf("second call: got %q, want \"post suspend mem\"", lines[2])
	}
	// The pre hook must see the file before the write, the post hook
	// after it — that is what proves the ordering rather than just the
	// argument strings.
	if strings.TrimSpace(lines[1]) == "mem" {
		t.Error("pre hook already saw the written state; it ran too late")
	}
	if strings.TrimSpace(lines[3]) != "mem" {
		t.Errorf("post hook did not see the written state, saw %q", lines[3])
	}
}

// Hibernate gets systemd's operation name, so a script lifted from
// /usr/lib/systemd/system-sleep/ branches correctly on $2.
func TestSleepHookOperationArgMatchesSystemd(t *testing.T) {
	withFakePowerState(t, "freeze mem disk")
	log := withSleepHook(t, `echo "$1 $2 $3" >> @LOG@`)

	if err := Suspend("disk", nil); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "pre hibernate disk") {
		t.Errorf("hibernate should map to the hibernate operation, got %q", got)
	}

	// s2idle is still a suspend as far as a script is concerned, but the
	// raw kernel token is passed too for anything that cares.
	withFakePowerState(t, "freeze mem disk")
	log2 := withSleepHook(t, `echo "$1 $2 $3" >> @LOG@`)
	if err := Suspend("freeze", nil); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	got2, _ := os.ReadFile(log2)
	if !strings.Contains(string(got2), "pre suspend freeze") {
		t.Errorf("freeze should be operation=suspend state=freeze, got %q", got2)
	}
}

// A failing hook must not abort the suspend. A laptop whose lid is shut
// and which stays awake because a script exited non-zero overheats in a
// bag; systemd logs and continues, and so do we.
func TestSleepHookFailureDoesNotAbortSuspend(t *testing.T) {
	state := withFakePowerState(t, "mem")
	withSleepHook(t, `exit 3`)

	if err := Suspend("mem", nil); err != nil {
		t.Fatalf("a failing hook must not fail the suspend, got: %v", err)
	}
	data, _ := os.ReadFile(state)
	if strings.TrimSpace(string(data)) != "mem" {
		t.Errorf("the kernel write did not happen, file holds %q", data)
	}
}

// The post hook still runs when the write itself fails, so a pre hook
// that stopped something always gets its counterpart.
func TestSleepHookPostRunsAfterAFailedWrite(t *testing.T) {
	// A directory cannot be written to, which fails the write while
	// leaving the support check satisfied.
	dir := t.TempDir()
	prev := powerStatePath
	powerStatePath = dir
	t.Cleanup(func() { powerStatePath = prev })

	log := withSleepHook(t, `echo "$1" >> @LOG@`)
	// Reading a directory succeeds but yields no state list, so the
	// support check is skipped and the write is reached.
	if err := Suspend("mem", nil); err == nil {
		t.Fatal("expected the write to fail")
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("hook never ran: %v", err)
	}
	calls := strings.Fields(string(data))
	if len(calls) != 2 || calls[0] != "pre" || calls[1] != "post" {
		t.Errorf("expected pre then post even on failure, got %q", calls)
	}
}

// A non-executable hook is skipped rather than reported, matching the
// shutdown hook's rule.
func TestSleepHookIgnoredWhenNotExecutable(t *testing.T) {
	withFakePowerState(t, "mem")
	dir := t.TempDir()
	hook := filepath.Join(dir, "sleep-hook")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	prev := sleepHookPaths
	sleepHookPaths = []string{hook}
	t.Cleanup(func() { sleepHookPaths = prev })

	if err := Suspend("mem", nil); err != nil {
		t.Fatalf("Suspend should ignore a non-executable hook, got: %v", err)
	}
}

// A sleep hook runs on the suspend path, before the kernel is asked to
// sleep. Its output went to a pipe, and Wait waits for EOF on it: a hook
// that started anything in the background (a helper restarted for
// resume, a `sleep 60 &`) kept the suspend waiting for as long as that
// child lived, and a hook that hung kept it waiting for ever.
func TestRunSleepHookBackgroundChildDoesNotWedge(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "child.pid")
	withSleepHook(t, "echo pre\nsleep 60 &\necho $! > "+pidPath+"\nexit 0")
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidPath); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	done := make(chan struct{})
	go func() { runSleepHook("pre", "mem", logging.New(logging.LevelDebug)); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runSleepHook still waiting on a pipe held by the hook's background child")
	}
}

func TestRunSleepHookIsBounded(t *testing.T) {
	prev := sleepHookTimeout
	sleepHookTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sleepHookTimeout = prev })
	withSleepHook(t, "exec sleep 60")
	done := make(chan struct{})
	go func() { runSleepHook("pre", "mem", logging.New(logging.LevelDebug)); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runSleepHook did not bound a hook that never exits")
	}
}

// The system-sleep directories: scripts run with systemd's
// arguments, /etc overriding /usr/lib by name, an empty file or a
// /dev/null link masking, and only executables running.
func TestSleepHookDirs(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	script := func(dir, name, tag string) {
		body := "#!/bin/sh\necho " + tag + " \"$@\" $SYSTEMD_SLEEP_ACTION >> " + log + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script(lib, "20-b", "lib-b")
	script(lib, "10-a", "lib-a")
	script(etc, "20-b", "etc-b") // overrides lib's 20-b
	script(lib, "30-masked", "masked")
	if err := os.WriteFile(filepath.Join(etc, "30-masked"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	script(lib, "40-nulled", "nulled")
	if err := os.Symlink("/dev/null", filepath.Join(etc, "40-nulled")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, "50-noexec"), []byte("#!/bin/sh\necho noexec >> "+log+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := sleepHookDirs
	sleepHookDirs = []string{etc, lib}
	t.Cleanup(func() { sleepHookDirs = prev })

	runSleepHookDirs("pre", "hybrid", nil)
	b, _ := os.ReadFile(log)
	// They run side by side, as systemd runs them, so in any order.
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	sort.Strings(lines)
	if got, want := strings.Join(lines, "\n"), "etc-b pre hybrid-sleep hybrid-sleep\nlib-a pre hybrid-sleep hybrid-sleep"; got != want {
		t.Errorf("ran:\n%s\nwant:\n%s", got, want)
	}
}

// system-shutdown scripts get the kind as $1, and a soft-reboot, which
// is not the machine going down, runs none.
func TestShutdownHookDirs(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(filepath.Join(dir, "led"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := shutdownHookDirs
	shutdownHookDirs = []string{dir}
	t.Cleanup(func() { shutdownHookDirs = prev })
	l := logging.New(logging.LevelError)

	runShutdownHookDirs(service.ShutdownSoftReboot, l)
	runShutdownHookDirs(service.ShutdownPoweroff, l)
	b, _ := os.ReadFile(log)
	if string(b) != "poweroff\n" {
		t.Errorf("ran with %q, want only poweroff", b)
	}
}

// Backup and editor leftovers are not run, and the pass shares one time
// budget: a script left without time is skipped.
func TestHookDirBackupsAndBudget(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	for _, n := range []string{"10-run", "20-run~", "30-run.rpmsave", "40-run.dpkg-old"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\necho "+n+" >> "+log+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := hookDirScripts([]string{dir})
	if len(got) != 1 || filepath.Base(got[0]) != "10-run" {
		t.Errorf("scripts %v, want only 10-run", got)
	}

	slow := filepath.Join(dir, "05-slow")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Side by side under one budget, as systemd's EXEC_DIR_PARALLEL: the
	// hung script is killed at the budget, and does not keep the one
	// after it from running.
	slow2 := filepath.Join(dir, "06-slow")
	if err := os.WriteFile(slow2, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	runHookDir([]string{slow, slow2, filepath.Join(dir, "10-run")}, nil, 300*time.Millisecond, nil)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the pass took %s past its 300ms budget", took)
	}
	if b, _ := os.ReadFile(log); string(b) != "10-run\n" {
		t.Errorf("the script after two hung ones did not run: %q", b)
	}
}

// PID 1 refuses a hook a user could edit.
func TestHookFileTrusted(t *testing.T) {
	prev := hookFileTrusted
	t.Cleanup(func() { hookFileTrusted = prev })
	hookFileTrusted = trustedHook // the real check, not TestMain's stand-in
	dir := t.TempDir()
	p := filepath.Join(dir, "hook")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		t.Skip("as root the test files are root's")
	}
	if got := hookDirScripts([]string{dir}); len(got) != 0 {
		t.Errorf("a hook owned by uid %d was accepted: %v", os.Getuid(), got)
	}
}

// A machine on its way down does not go to sleep: not when the shutdown is
// under way already, and not when it begins while the pre hooks run. Those
// get their post call then, as after a sleep that failed.
func TestNoSleepDuringAShutdown(t *testing.T) {
	for _, c := range []struct {
		name  string
		using []string
		asked int // the question that is answered with a refusal
		hooks string
	}{
		{"begun before", nil, 1, ""},
		{"begun during the hooks", nil, 2, "pre\npost\n"},
		// The program itself is not trusted, or not there: none sleeps.
		{"begun during the programs", []string{"/nonexistent/sleep-tool"}, 3, "pre\npost\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := withFakePowerState(t, "freeze mem disk")
			log := withSleepHook(t, `echo "$1" >> @LOG@`)
			prev := suspendBusy
			t.Cleanup(func() { suspendBusy = prev })
			busy, asked := errors.New("a shutdown is under way"), 0
			SetSuspendBusy(func() error {
				if asked++; asked >= c.asked {
					return busy
				}
				return nil
			})
			if err := SuspendUsing("mem", c.using, testLogger()); !errors.Is(err, busy) {
				t.Errorf("got %v, want the refusal", err)
			}
			if b, _ := os.ReadFile(state); string(b) != "freeze mem disk\n" {
				t.Errorf("the kernel was asked for %q", b)
			}
			if b, _ := os.ReadFile(log); string(b) != c.hooks {
				t.Errorf("hooks %q, want %q", b, c.hooks)
			}
		})
	}
}
