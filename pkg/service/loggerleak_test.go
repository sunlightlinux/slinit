package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// liveProcs lists the live processes whose command line contains marker.
func liveProcs(t *testing.T, marker string) []string {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	var pids []string
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err == nil && strings.Contains(string(b), marker) {
			if st, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat")); err == nil &&
				strings.Contains(string(st), ") Z ") {
				continue // a zombie is gone
			}
			pids = append(pids, e.Name())
		}
	}
	return pids
}

// With log-type = command, every start of the service spawned a new
// output-logger and overwrote s.loggerSup, but only a stop for good
// (BecomingInactive) stopped it: an auto-restart left the previous
// logger supervisor and its process behind, one more per restart.
func TestOutputLoggerNotLeakedAcrossRestarts(t *testing.T) {
	// The time the logger sleeps is what tells it from any other process:
	// "exec -a NAME" is bash's, and where sh is dash there was no logger to
	// count.
	marker := "1000.7" + strconv.Itoa(os.Getpid())
	set, _ := newTestSet()
	p := NewProcessService(set, "flaky")
	p.SetCommand([]string{"/bin/sh", "-c", "echo hi; sleep 0.2; exit 1"})
	p.SetLogType(LogToCommand)
	// A logger that ignores EOF on its input, as a real one may linger.
	p.SetOutputLogger([]string{"/bin/sh", "-c", "exec sleep " + marker})
	p.SetRestartDelay(50 * time.Millisecond)
	p.Record().SetAutoRestart(RestartAlways)
	set.AddService(p)
	set.StartService(p)
	t.Cleanup(func() {
		set.StopService(p)
		time.Sleep(200 * time.Millisecond)
	})

	// Several loggers one after the other, or there is nothing to leak.
	seen := map[string]bool{}
	deadline := time.Now().Add(30 * time.Second)
	for len(seen) < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("saw %d output-loggers in 30s, want one per start", len(seen))
		}
		for _, pid := range liveProcs(t, marker) {
			seen[pid] = true
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The previous one may take a moment to go; a leaked one never does.
	n := 0
	for deadline = time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if n = len(liveProcs(t, marker)); n <= 1 {
			return
		}
	}
	t.Errorf("%d output-logger processes alive after restarts, want 1", n)
}

// A restart used to kill the previous instance's output-logger at once,
// before it had read what that instance wrote last — often the line
// saying why it died. The logger here only starts reading after 300 ms,
// longer than the restart delay.
func TestOutputLoggerGetsDyingInstanceLines(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	set, _ := newTestSet()
	p := NewProcessService(set, "dying")
	p.SetCommand([]string{"/bin/sh", "-c", "echo last-words; exit 1"})
	p.SetLogType(LogToCommand)
	p.SetOutputLogger([]string{"/bin/sh", "-c", "sleep 0.3; exec cat >>" + out})
	p.SetRestartDelay(50 * time.Millisecond)
	p.Record().SetAutoRestart(RestartAlways)
	set.AddService(p)
	set.StartService(p)
	t.Cleanup(func() {
		set.StopService(p)
		time.Sleep(200 * time.Millisecond)
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(out); strings.Contains(string(b), "last-words") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no output-logger got the line of an instance that was restarted")
}
