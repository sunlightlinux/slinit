package service

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// slowJournal is a journal listener that takes one event each time per, with
// lines of other services always waiting for their turn to be sent.
func slowJournal(t *testing.T, per time.Duration, others int) {
	t.Helper()
	if err := journal.InitIDs("h"); err != nil {
		t.Skip(err)
	}
	path := filepath.Join(t.TempDir(), "ev.sock")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		buf := make([]byte, 4096)
		for {
			if _, err := l.Read(buf); err != nil {
				return
			}
			time.Sleep(per)
		}
	})
	e := journal.NewEmitter(journal.NewEventBuffer(64), path)
	journal.SetGlobal(e)
	var stop atomic.Bool
	for i := range others {
		wg.Go(func() {
			for !stop.Load() {
				emitJournalLogLine("other-"+strconv.Itoa(i), 6, []byte("a line of another service"), 0)
			}
		})
	}
	t.Cleanup(func() {
		stop.Store(true)
		l.Close()
		wg.Wait()
		journal.SetGlobal(nil)
		e.Close()
	})
}

// The output a run has left in its pipe goes to the journal in turn with that
// of all services. With a slow listener that took a minute here, and the next
// run's output had to wait for it.
func TestNextRunDoesNotWaitForTheJournal(t *testing.T) {
	const lines = 6000 // 29 KB, which the pipe is to hold
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	room := pipeRoom(t, pw)
	pr.Close()
	pw.Close()
	if room < 32<<10 {
		t.Skipf("pipes take %d bytes now: this user has many (fs.pipe-user-pages-soft)", room)
	}
	slowJournal(t, 100*time.Microsecond, 100)
	defer func(d time.Duration) { turnJournalWait = d }(turnJournalWait)
	turnJournalWait = 200 * time.Millisecond
	dir := t.TempDir()
	first, logFile := filepath.Join(dir, "first"), filepath.Join(dir, "log")
	set, _ := newTestSet()
	svc := NewProcessService(set, "busy")
	svc.SetCommand([]string{"/bin/sh", "-c", "if [ -e " + first + " ]; then echo second; else seq " +
		strconv.Itoa(lines) + "; : > " + first + "; fi; exec sleep 1000"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(logFile, 0o600, -1, -1)
	svc.SetLogRotation(1<<30, 1, 0) // without it the service writes to the file itself
	set.AddService(svc)
	wait := func(what string, d time.Duration, there func() bool) time.Duration {
		at := time.Now()
		for !there() {
			if time.Since(at) > d {
				t.Fatalf("no %s after %v", what, d)
			}
			time.Sleep(time.Millisecond)
		}
		return time.Since(at)
	}
	set.StartService(svc)
	t.Cleanup(func() {
		set.StopService(svc)
		waitForState(t, svc, StateStopped, 30*time.Second)
	})
	wait("output of the first run", 20*time.Second, func() bool { _, err := os.Stat(first); return err == nil })
	if _, ok := set.RestartService(svc); !ok {
		t.Fatal("no restart")
	}
	var log string
	took := wait("output of the second run in the log", 20*time.Second, func() bool {
		b, _ := os.ReadFile(logFile)
		log = string(b)
		return strings.HasSuffix(log, "second\n")
	})
	t.Logf("the second run's output was in the log after %v", took)
	// After all of the first run's.
	n := 0
	for l := range strings.Lines(log) {
		if n++; n <= lines && l != strconv.Itoa(n)+"\n" {
			t.Fatalf("line %d is %q", n, l)
		}
	}
	if n != lines+1 {
		t.Errorf("%d lines, want %d", n, lines+1)
	}
}

// With the journal alone the lines are nowhere else, so nothing hurries them.
func TestNextRunWaitsForTheJournalAlone(t *testing.T) {
	for _, file := range []string{"", filepath.Join(t.TempDir(), "log")} {
		set, _ := newTestSet()
		svc := NewProcessService(set, "s")
		svc.SetLogFileDetails(file, 0o600, -1, -1)
		run := startTurnRun(t, svc, nil)
		turn := run.lr.retire()
		if got := turn.hurry != nil; got != (file != "") {
			t.Errorf("log-file %q: hurried: %v", file, got)
		}
		run.w.Close()
		<-run.done
	}
}
