package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// asJournald makes the test process pass for slinit-journald: its name,
// a PID file naming it, and SIGUSR2 handled by onRotate. Returns the PID
// file.
func asJournald(t *testing.T, onRotate func()) string {
	t.Helper()
	saved, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		t.Skip("no /proc")
	}
	if err := os.WriteFile("/proc/self/comm", []byte("slinit-journald"), 0); err != nil {
		t.Skipf("cannot rename the test process: %v", err)
	}
	t.Cleanup(func() { os.WriteFile("/proc/self/comm", saved, 0) })
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGUSR2)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ch:
				onRotate()
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() { signal.Stop(ch); close(stop); <-done })
	pid := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(pid, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	return pid
}

// --rotate with a vacuum option does both, as journalctl's: the active
// file is rotated, and then vacuumed with the rest. The vacuum used to
// be dropped without a word.
func TestRotateThenVacuum(t *testing.T) {
	dir := t.TempDir()
	sink, err := journald.NewFileSink(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	if err := sink.Handle(&journal.Event{Ts: 1e18, Mts: 1, BootID: testBoot1, Msg: "secret"}); err != nil {
		t.Fatal(err)
	}
	pid := asJournald(t, func() {
		if err := sink.Rotate(); err != nil {
			t.Errorf("rotate: %v", err)
		}
	})
	opts, err := parseArgs([]string{"--rotate", "--vacuum-size=1", "-D", dir, "--pid-file", pid})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := captureStdout(t, func() error { return runQuery(opts) }); err != nil || !strings.Contains(out, "removed 1 file(s)") {
		t.Errorf("--rotate --vacuum-size=1: %q, %v; want the rotated file vacuumed", out, err)
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(names) != 1 || !isUnrotatedJournalName(filepath.Base(names[0]), ".jsonl") {
		t.Fatalf("journal files left = %q, want the new active one alone", names)
	}
	if b, _ := os.ReadFile(names[0]); len(b) != 0 {
		t.Errorf("the active file still holds %q", b)
	}
}

// A daemon that does not rotate: an error, and nothing is vacuumed.
func TestRotateThenVacuumNotRotated(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "2026-11-23.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := filepath.Join(dir, "2026-11-22.1795300000000000000.jsonl")
	if err := os.WriteFile(old, []byte("xxxx"), 0o644); err != nil {
		t.Fatal(err)
	}
	pid := asJournald(t, func() {})
	saved := rotateWait
	rotateWait = 50 * time.Millisecond
	t.Cleanup(func() { rotateWait = saved })
	opts := options{rotate: true, vacuumSet: true, vacuumSize: 1, directory: dir, pidFile: pid, quiet: true}
	if err := runQuery(opts); err == nil || !strings.Contains(err.Error(), "nothing was vacuumed") {
		t.Errorf("error = %v, want the rotation's failure", err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("vacuumed although the rotation failed: %v", err)
	}
}

// No daemon: --rotate's own error, and nothing is vacuumed.
func TestRotateThenVacuumNoDaemon(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "2026-11-22.1795300000000000000.jsonl")
	if err := os.WriteFile(old, []byte("xxxx"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := options{rotate: true, vacuumSet: true, vacuumSize: 1, directory: dir, pidFile: filepath.Join(dir, "none"), quiet: true}
	if err := runQuery(opts); err == nil {
		t.Error("no error without a daemon")
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("vacuumed without a rotation: %v", err)
	}
}
