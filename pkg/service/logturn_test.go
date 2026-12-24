package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// turnRun is one run of a service as its rotators see it: w is the
// process's end of the pipe.
type turnRun struct {
	lr   *LogRotator
	w    *os.File
	done chan struct{}
}

// startTurnRun does what a start does with the rotator of the run before
// already retired. write, when not nil, stands in for the file's Write.
func startTurnRun(t *testing.T, svc *ProcessService, write func(*os.File, []byte) (int, error)) turnRun {
	t.Helper()
	lr, err := NewLogRotator(svc.rotatorConfigFor(svc.logFile))
	if err != nil {
		t.Fatal(err)
	}
	lr.writeFile = write
	lr.turn = svc.logTurns[svc.logFile]
	w, err := lr.CreatePipe()
	if err != nil {
		t.Fatal(err)
	}
	// The process's own copy, as after the fork.
	fd, err := syscall.Dup(int(w.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	lr.CloseWriteEnd()
	lr.StartReader()
	svc.logRotator = lr
	r := turnRun{lr, os.NewFile(uintptr(fd), "stdout"), lr.doneCh}
	t.Cleanup(func() { r.w.Close() })
	return r
}

func turnService(t *testing.T) (*ProcessService, string, *recordingLogger) {
	t.Helper()
	set, _ := newTestSet()
	log := &recordingLogger{}
	set.logger = log
	svc := NewProcessService(set, "turn")
	path := filepath.Join(t.TempDir(), "log")
	svc.SetLogFileDetails(path, 0o600, -1, -1)
	return svc, path, log
}

func waitDone(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s did not end", what)
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func lineOf(b byte, n int) []byte { return append(bytes.Repeat([]byte{b}, n-1), '\n') }

// pipeRoom is what an empty pipe takes for certain in small writes: 64 KiB
// as a rule, one page for a user with many pipes (fs.pipe-user-pages-soft).
func pipeRoom(t *testing.T, w *os.File) int {
	t.Helper()
	size := 0
	c, err := w.SyscallConn()
	if err == nil {
		c.Control(func(fd uintptr) { size, err = unix.FcntlInt(fd, unix.F_GETPIPE_SZ, 0) })
	}
	if err != nil {
		t.Fatal(err)
	}
	return size - size/16 // a write is not split over two pages
}

// A write to the log-file that takes its time, or never returns: the
// rotator is retired at once, the next run's output waits, and in the end
// the file has every line of both, in order, from one writer at a time.
func TestRetiredRotatorWritesWhatThePipeHolds(t *testing.T) {
	svc, path, _ := turnService(t)
	release, writing := make(chan struct{}), make(chan struct{}, 100)
	var active, overlap atomic.Int32
	write := func(f *os.File, b []byte) (int, error) {
		if active.Add(1) > 1 {
			overlap.Add(1)
		}
		defer active.Add(-1)
		writing <- struct{}{}
		<-release
		return f.Write(b)
	}
	first := startTurnRun(t, svc, write)
	line := lineOf('a', 100)
	first.w.Write(line)
	<-writing // the reader is in the write, with the rotator's lock
	n := min(600, pipeRoom(t, first.w)/len(line))
	for range n {
		first.w.Write(line)
	}
	first.w.Close()
	if el, ok := runWithin(2*time.Second, func() { svc.retireRotator(&svc.logRotator) }); !ok {
		close(release)
		t.Fatalf("retiring waited %v for the write", el)
	}
	second := startTurnRun(t, svc, write)
	second.w.Write(lineOf('b', 100))
	second.w.Close()
	select {
	case <-second.done:
		t.Error("the second reader did not wait for the first")
	case <-first.done:
		t.Error("the first reader ended with a write in progress")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitDone(t, "the first reader", first.done)
	waitDone(t, "the second reader", second.done)
	want := strings.Repeat(string(line), n+1) + string(lineOf('b', 100))
	if got := readFileString(t, path); got != want {
		t.Errorf("the log-file has %d bytes, want %d in the order they were written", len(got), len(want))
	}
	if n := overlap.Load(); n > 0 {
		t.Errorf("%d writes overlapped another rotator's", n)
	}
}

// A child that outlived the run holds the pipe open and goes on writing:
// what it had written is kept, the pipe is closed under it, and the next
// run's rotator gets its turn.
func TestRetiredRotatorWithSurvivingChild(t *testing.T) {
	for _, flood := range []bool{false, true} {
		t.Run(fmt.Sprintf("flood=%v", flood), func(t *testing.T) {
			svc, path, _ := turnService(t)
			first := startTurnRun(t, svc, nil)
			first.w.Write([]byte("early\n"))
			gone := make(chan error, 1)
			if flood {
				go func() {
					for {
						if _, err := first.w.Write(lineOf('c', 1000)); err != nil {
							gone <- err
							return
						}
					}
				}()
			}
			svc.retireRotator(&svc.logRotator)
			waitDone(t, "the first reader", first.done)
			if !flood {
				_, err := first.w.Write([]byte("late\n"))
				gone <- err
			}
			if err := <-gone; !errors.Is(err, syscall.EPIPE) {
				t.Errorf("the child's write after the end: %v, want EPIPE", err)
			}
			second := startTurnRun(t, svc, nil)
			second.w.Write([]byte("next\n"))
			second.w.Close()
			waitDone(t, "the second reader", second.done)
			got := readFileString(t, path)
			if !strings.HasPrefix(got, "early\n") || !strings.HasSuffix(got, "next\n") {
				t.Errorf("the log-file has %d bytes, without the first or the last line", len(got))
			}
		})
	}
}

// A log-file that takes no writes while the service keeps restarting: a
// bounded number of runs is kept waiting, the rest is given up and said
// to be, and none of it writes out of turn.
func TestRetiredRotatorsAreBounded(t *testing.T) {
	svc, path, log := turnService(t)
	release, writing := make(chan struct{}), make(chan struct{}, 100)
	write := func(f *os.File, b []byte) (int, error) {
		writing <- struct{}{}
		<-release
		return f.Write(b)
	}
	const runs = maxLogTurns + 8
	var all []turnRun
	for i := range runs {
		r := startTurnRun(t, svc, write)
		fmt.Fprintf(r.w, "run %d\n", i)
		r.w.Close()
		if i == 0 {
			<-writing
		}
		all = append(all, r)
		if i < runs-1 {
			svc.retireRotator(&svc.logRotator)
		}
	}
	// Runs 0 to maxLogTurns-1 and the last wait; those between are over.
	for i := maxLogTurns; i < runs-1; i++ {
		waitDone(t, fmt.Sprintf("dropped reader %d", i), all[i].done)
	}
	if got := readFileString(t, path); got != "" {
		t.Errorf("written before the first write returned: %q", got)
	}
	close(release)
	want := ""
	for i, r := range all {
		waitDone(t, fmt.Sprintf("reader %d", i), r.done)
		if i < maxLogTurns || i == runs-1 {
			want += fmt.Sprintf("run %d\n", i)
		}
	}
	if got := readFileString(t, path); got != want {
		t.Errorf("the log-file has %q, want %q", got, want)
	}
	if n := log.count("the output of the run that ended is lost"); n != runs-1-maxLogTurns {
		t.Errorf("%d losses reported, want %d", n, runs-1-maxLogTurns)
	}
	svc.retireRotator(&svc.logRotator)
	if len(svc.logTurns) != 0 {
		t.Errorf("turns left with every rotator ended: %v", svc.logTurns)
	}
}

// A start that fails before it has a process leaves the turn as it was,
// and a log-file of another name does not wait.
func TestLogTurnAcrossFailedStartAndOtherFile(t *testing.T) {
	svc, path, _ := turnService(t)
	release, writing := make(chan struct{}), make(chan struct{}, 100)
	first := startTurnRun(t, svc, func(f *os.File, b []byte) (int, error) {
		writing <- struct{}{}
		<-release
		return f.Write(b)
	})
	first.w.Write([]byte("one\n"))
	first.w.Close()
	<-writing
	svc.retireRotator(&svc.logRotator)

	failed, err := NewLogRotator(svc.rotatorConfigFor(path))
	if err != nil {
		t.Fatal(err)
	}
	svc.logRotator = failed
	svc.retireRotator(&svc.logRotator)

	svc.logFile = path + ".other"
	other := startTurnRun(t, svc, nil)
	other.w.Write([]byte("other\n"))
	other.w.Close()
	waitDone(t, "the reader of the other file", other.done)
	svc.retireRotator(&svc.logRotator)

	svc.logFile = path
	last := startTurnRun(t, svc, nil)
	last.w.Write([]byte("two\n"))
	last.w.Close()
	select {
	case <-last.done:
		t.Error("the turn was lost: two rotators on one file")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitDone(t, "the last reader", last.done)
	if got := readFileString(t, path); got != "one\ntwo\n" {
		t.Errorf("the log-file has %q", got)
	}
}

// A FIFO whose reader stopped reading does not hold up the runs that
// follow for good.
func TestRetiredRotatorStalledFIFO(t *testing.T) {
	defer func(d time.Duration) { retireWriteGrace = d }(retireWriteGrace)
	retireWriteGrace = 50 * time.Millisecond
	fifo := mkfifo(t)
	r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	svc, _, _ := turnService(t)
	svc.logFile = fifo
	run := startTurnRun(t, svc, nil)
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		for range 200 { // more than the FIFO and the pipe hold
			if _, err := run.w.Write(lineOf('a', 1024)); err != nil {
				return
			}
		}
	}()
	waitUntil(t, "the log-file to open", func() bool { return run.lr.openFiles[0].Load() != nil })
	svc.retireRotator(&svc.logRotator)
	waitDone(t, "the reader", run.done)
	<-wrote
}

// Lines read after the next run has begun are not put down to its pid.
func TestRetiredRotatorKeepsThePid(t *testing.T) {
	events := cronJournal(t)
	svc, _, _ := turnService(t)
	var pid atomic.Int64
	pid.Store(1111)
	release, writing := make(chan struct{}), make(chan struct{}, 100)
	run := startTurnRun(t, svc, func(f *os.File, b []byte) (int, error) {
		writing <- struct{}{}
		<-release
		return f.Write(b)
	})
	run.lr.mu.Lock()
	run.lr.getPID = func() int { return int(pid.Load()) }
	run.lr.mu.Unlock()
	run.w.Write([]byte("first\n"))
	<-writing
	run.w.Write([]byte("second\n"))
	svc.retireRotator(&svc.logRotator)
	pid.Store(2222)
	close(release)
	waitDone(t, "the reader", run.done)
	seen := 0
	for _, e := range events("turn") {
		if e.Msg == "first" || e.Msg == "second" {
			seen++
			if got := e.Fields["SLINIT_TARGET_PID"]; got != "1111" {
				t.Errorf("line %q has pid %q", e.Msg, got)
			}
		}
	}
	if seen != 2 {
		t.Errorf("%d of 2 lines in the journal", seen)
	}
}

// The whole of it: a service that writes 60000 bytes and exits, restarted
// at once each time, has every byte in its log-file.
func TestImmediateRestartLosesNoOutput(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "burst")
	path := filepath.Join(t.TempDir(), "log")
	// Short lines and small reads: the reader is still busy when the
	// process is reaped.
	svc.SetCommand([]string{"/bin/sh", "-c", "yes | head -c 60000"})
	svc.SetLogReadBufferSize(512)
	svc.SetLogTimestamp("iso8601")
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(path, 0o600, -1, -1)
	svc.SetLogRotation(1<<30, 0, 0)
	svc.Record().SetAutoRestart(RestartAlways)
	svc.SetRestartDelay(0)
	svc.SetRestartLimits(time.Hour, 5)
	set.AddService(svc)
	set.StartService(svc)
	waitUntil(t, "the last run", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.Record().RestartCount() == 5 && svc.Record().state.Load() == StateStopped
	})
	waitDone(t, "the last reader", svc.logRotator.doneCh)
	if got, want := strings.Count(readFileString(t, path), " y\n"), 6*30000; got != want {
		t.Errorf("the log-file has %d of %d lines", got, want)
	}
}
