package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// log-type = journal on a scripted service: what the start and the stop
// command print reaches the journal, under the pid of the command that wrote
// it. A systemd oneshot's output was dropped.
func TestScriptedOutputToJournal(t *testing.T) {
	events := cronJournal(t)
	set, _ := newTestSet()
	svc := NewScriptedService(set, "jscr")
	svc.SetStartCommand([]string{"/bin/sh", "-c", "echo up $$; echo warn >&2"})
	svc.SetStopCommand([]string{"/bin/sh", "-c", "echo down $$"})
	svc.SetLogType(LogToJournal)
	set.AddService(svc)
	set.StartService(svc)
	waitForState(t, svc, StateStarted, 5*time.Second)
	if got := journalMsgs(t, events, "jscr", 2); len(got) != 2 || !strings.HasPrefix(got[0], "up ") || got[1] != "warn" {
		t.Fatalf("journal holds %q after the start, want the start command's two lines", got)
	}
	set.StopService(svc)
	waitForState(t, svc, StateStopped, 5*time.Second)
	if got := journalMsgs(t, events, "jscr", 3); len(got) != 3 || !strings.HasPrefix(got[2], "down ") {
		t.Fatalf("journal holds %q after the stop, want the stop command's line last", got)
	}
	// $$ in the line is the writer's pid, which may be gone by the time
	// the line is read.
	for _, e := range events("jscr") {
		if e.Transport != journal.TransportStdout {
			continue
		}
		if w, pid, ok := strings.Cut(e.Msg, " "); ok && e.Fields["SLINIT_TARGET_PID"] != pid {
			t.Errorf("line %q carries pid %q, want %q", w, e.Fields["SLINIT_TARGET_PID"], pid)
		}
	}
}

// The filters and the metadata apply as for a process service, and a logfile
// gets the lines too.
func TestScriptedJournalFiltersAndLogfile(t *testing.T) {
	events := cronJournal(t)
	set, _ := newTestSet()
	logPath := filepath.Join(t.TempDir(), "out.log")
	svc := NewScriptedService(set, "jfil")
	svc.SetStartCommand([]string{"/bin/sh", "-c", "echo '<7>detail'; echo '<4>careful'"})
	svc.SetLogType(LogToJournal)
	svc.SetLogFileDetails(logPath, 0o600, -1, -1)
	svc.SetJournalOutput(LogRotatorConfig{LogLevelMax: 6, DefaultLevel: -1, ExtraFields: map[string]string{"SITE": "lab"}})
	set.AddService(svc)
	set.StartService(svc)
	waitForState(t, svc, StateStarted, 5*time.Second)
	if got := journalMsgs(t, events, "jfil", 1); len(got) != 1 || got[0] != "careful" {
		t.Fatalf("journal holds %q, want [careful]: log-level-max = 6 drops the debug line", got)
	}
	for _, e := range events("jfil") {
		if e.Msg == "careful" && (e.Fields["SITE"] != "lab" || int(e.Prio) != 4) {
			t.Errorf("the line has fields %v and level %d", e.Fields, e.Prio)
		}
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(logPath)
		if string(b) == "<4>careful\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("logfile holds %q", b)
		}
	}
}

// A command that cannot be started fails the start and leaves no pipe open
// behind it.
func TestScriptedJournalStartFailure(t *testing.T) {
	cronJournal(t)
	set, _ := newTestSet()
	svc := NewScriptedService(set, "jbad")
	svc.SetStartCommand([]string{filepath.Join(t.TempDir(), "none")})
	svc.SetLogType(LogToJournal)
	set.AddService(svc)
	openFDs := func() int {
		ents, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skip(err)
		}
		return len(ents)
	}
	before := openFDs()
	const tries = 20
	for range tries {
		set.StartService(svc)
		waitForState(t, svc, StateStopped, 5*time.Second)
		if !svc.Record().startFailed {
			t.Fatal("the start did not fail")
		}
	}
	if after := openFDs(); after >= before+tries {
		t.Errorf("%d descriptors open after %d failed starts, %d before", after, tries, before)
	}
}

// A daemon that forks: what the launcher says, and what the daemon says after
// it on the same stdout, reach the journal.
func TestBGProcessOutputToJournal(t *testing.T) {
	events := cronJournal(t)
	set, _ := newTestSet()
	dir := t.TempDir()
	pidFile, goOn := filepath.Join(dir, "pid"), filepath.Join(dir, "go")
	svc := NewBGProcessService(set, "jbg")
	svc.SetCommand([]string{"/bin/sh", "-c", "echo launching; (trap 'exit 0' TERM; while [ ! -e " + goOn +
		" ]; do sleep 0.05; done; echo daemon; while :; do sleep 0.05; done) & echo $! > " + pidFile})
	svc.SetPIDFile(pidFile)
	svc.SetLogType(LogToJournal)
	set.AddService(svc)
	set.StartService(svc)
	defer func() {
		set.StopService(svc)
		waitForState(t, svc, StateStopped, 10*time.Second)
	}()
	waitForState(t, svc, StateStarted, 5*time.Second)
	if err := os.WriteFile(goOn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := journalMsgs(t, events, "jbg", 2); strings.Join(got, "|") != "launching|daemon" {
		t.Fatalf("journal holds %q, want the launcher's and the daemon's line", got)
	}
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events("jbg") {
		if e.Msg == "daemon" && e.Fields["SLINIT_TARGET_PID"] != strings.TrimSpace(string(pid)) {
			t.Errorf("the daemon's line carries pid %q, want %s", e.Fields["SLINIT_TARGET_PID"], pid)
		}
	}
}
