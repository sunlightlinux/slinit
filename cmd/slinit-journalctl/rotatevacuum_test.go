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

// rotatedName is a name the daemon gives a rotated file.
const rotatedName = "2026-11-22.1795300000000000000.jsonl"

// rotateVacuumRig is a directory with one rotated file, and the options of
// --rotate --vacuum-size=1 -q on it with the test process as the daemon.
func rotateVacuumRig(t *testing.T) (rotated string, opts options) {
	t.Helper()
	dir := t.TempDir()
	rotated = filepath.Join(dir, rotatedName)
	if err := os.WriteFile(rotated, []byte("xxxx"), 0o644); err != nil {
		t.Fatal(err)
	}
	pid := asJournald(t, func() {})
	return rotated, options{rotate: true, vacuumSet: true, vacuumSize: 1, directory: dir, pidFile: pid, quiet: true}
}

// compressSlowly does to an open src what the daemon's compression does,
// taking its time; the file may have been removed meanwhile.
func compressSlowly(t *testing.T, f *os.File) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(100 * time.Millisecond)
		if err := os.WriteFile(f.Name()+".gz", []byte("zzzz"), 0o644); err != nil {
			t.Error(err)
		}
		os.Remove(f.Name())
		f.Close()
	}()
	return done
}

func wantNoRotated(t *testing.T, dir string) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(dir, "2026-11-22.*")); len(left) != 0 {
		t.Errorf("rotated files left: %q", left)
	}
}

// The daemon has a rotated file open to compress it when the vacuum is
// about to start: the vacuum passed over it, and the .gz stayed.
func TestRotateThenVacuumWhileCompressing(t *testing.T) {
	rotated, opts := rotateVacuumRig(t)
	f, err := os.Open(rotated)
	if err != nil {
		t.Fatal(err)
	}
	done := compressSlowly(t, f)
	if err := runQuery(opts); err != nil {
		t.Error(err)
	}
	<-done
	wantNoRotated(t, opts.directory)
}

// The daemon opens the rotated file after the vacuum looked: the vacuum
// removes it under the compression, whose .gz must go too.
func TestRotateThenVacuumCompressionStartsLate(t *testing.T) {
	rotated, opts := rotateVacuumRig(t)
	saved := vacuumJournal
	t.Cleanup(func() { vacuumJournal = saved })
	var done <-chan struct{}
	vacuumJournal = func(dir string, o journald.VacuumOptions, exclude ...string) (int, error) {
		if done == nil {
			f, err := os.Open(rotated)
			if err != nil {
				t.Fatal(err)
			}
			done = compressSlowly(t, f)
		}
		return saved(dir, o, exclude...)
	}
	if err := runQuery(opts); err != nil {
		t.Error(err)
	}
	<-done
	wantNoRotated(t, opts.directory)
}

// The daemon's new file appears after the vacuum looked for active ones:
// it is the one being written, and must stay.
func TestVacuumSparesNewActiveFile(t *testing.T) {
	_, opts := rotateVacuumRig(t)
	saved := vacuumJournal
	t.Cleanup(func() { vacuumJournal = saved })
	var active []string
	vacuumJournal = func(dir string, o journald.VacuumOptions, exclude ...string) (int, error) {
		if active == nil {
			day := filepath.Join(dir, time.Now().UTC().Format("2006-01-02"))
			active = []string{day + ".jsonl", day + ".journal"}
			for _, p := range active {
				if err := os.WriteFile(p, []byte("new"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		return saved(dir, o, exclude...)
	}
	if err := runQuery(opts); err != nil {
		t.Error(err)
	}
	for _, p := range active {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("the new active file was vacuumed: %v", err)
		}
	}
	wantNoRotated(t, opts.directory)
}

// A compression that does not end is an error, not a vacuum that left the
// file without a word.
func TestRotateThenVacuumCompressionStuck(t *testing.T) {
	rotated, opts := rotateVacuumRig(t)
	f, err := os.Open(rotated)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	saved := rotateWait
	rotateWait = 50 * time.Millisecond
	t.Cleanup(func() { rotateWait = saved })
	if err := runQuery(opts); err == nil || !strings.Contains(err.Error(), "not complete") {
		t.Errorf("error = %v, want the vacuum reported as not complete", err)
	}
}

func TestIsRotatedJournalFile(t *testing.T) {
	for name, want := range map[string]bool{
		rotatedName:                              true,
		rotatedName + ".gz":                      true,
		rotatedName + ".idx":                     true,
		rotatedName + " (deleted)":               true,
		"2026-11-22.1795300000000000000.journal": true,
		"2026-11-22.jsonl":                       false,
		"2026-11-22.jsonl.idx":                   false,
		"2026-11-22.journal":                     false,
		"fss.key":                                false,
	} {
		if got := isRotatedJournalFile("/d/" + name); got != want {
			t.Errorf("isRotatedJournalFile(%q) = %v, want %v", name, got, want)
		}
	}
}
