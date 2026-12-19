package service

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func shortageRotator(t *testing.T, path string) (*LogRotator, *bytes.Buffer, *recordingLogger) {
	t.Helper()
	log, sink := &recordingLogger{}, &bytes.Buffer{}
	lr, err := NewLogRotator(LogRotatorConfig{
		FilePath: path, FilePerms: 0o600, FileUID: -1, FileGID: -1,
		LogLevelMax: -1, DefaultLevel: -1, AlertLevel: -1,
		ServiceName: "svc", Logger: log, Sink: sink,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lr.Close)
	return lr, sink, log
}

func wantFile(t *testing.T, path, want string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Errorf("%s = %q, %v; want %q", filepath.Base(path), b, err, want)
	}
}

// Lines whose logfile cannot be opened still reach the other
// destinations, and the file is used once it can be.
func TestLogfileThatCannotBeOpened(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	path := filepath.Join(dir, "log")
	lr, sink, log := shortageRotator(t, path)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	lr.processLine([]byte("one\n"))
	lr.processLine([]byte("two\n"))
	if n := log.count("logfile open failed"); n != 1 {
		t.Errorf("the failure was logged %d times, want once", n)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lr.processLine([]byte("three\n"))
	wantFile(t, path, "three\n")
	if sink.String() != "one\ntwo\nthree\n" {
		t.Errorf("the logger beside the file got %q, want all three lines", sink)
	}
}

// The alert file is tried again too.
func TestAlertFileThatCannotBeOpened(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "d")
	lr, _, log := shortageRotator(t, filepath.Join(base, "log"))
	lr.alertFilePath, lr.alertLevel, lr.defaultLevel = filepath.Join(dir, "alert"), 3, 3
	lr.processLine([]byte("one\n"))
	lr.processLine([]byte("two\n"))
	if n := log.count("alert-file open failed"); n != 1 {
		t.Errorf("the failure was logged %d times, want once", n)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lr.processLine([]byte("three\n"))
	wantFile(t, lr.alertFilePath, "three\n")
	wantFile(t, lr.filePath, "one\ntwo\nthree\n")
}

// A logfile that cannot be renamed for rotation (here the new name is too
// long; a read-only or full filesystem does the same) goes on growing:
// every line after log-max-size was lost, each with an error.
func TestLogfileThatCannotBeRotated(t *testing.T) {
	path := filepath.Join(t.TempDir(), strings.Repeat("l", 250))
	lr, _, log := shortageRotator(t, path)
	lr.maxSize = 8
	var want string
	for _, l := range []string{"first\n", "second\n", "third\n", "fourth\n"} {
		lr.processLine([]byte(l))
		want += l
	}
	wantFile(t, path, want)
	if n := log.count("rotate rename failed"); n != 1 {
		t.Errorf("the failure was logged %d times, want once", n)
	}
	// And rotation is tried again later.
	lr.rotateRetryAt = time.Now()
	lr.processLine([]byte("fifth\n"))
	if n := log.count("rotate rename failed"); n != 2 {
		t.Errorf("rotation attempts = %d, want a second one", n)
	}
}

// shortWrites writes to f, the i-th write (from 0) at most room[i] bytes
// of what it is given, with err for the rest; those after it whole.
func shortWrites(err error, room ...int) func(*os.File, []byte) (int, error) {
	return func(f *os.File, b []byte) (int, error) {
		if len(room) == 0 {
			return f.Write(b)
		}
		keep := min(room[0], len(b))
		room = room[1:]
		n, werr := f.Write(b[:keep])
		if werr == nil && keep < len(b) {
			werr = &os.PathError{Op: "write", Path: f.Name(), Err: err}
		}
		return n, werr
	}
}

// Lines a full filesystem did not take are reported once, until one is
// written again, and the part of a line it did take is not joined to the
// next one.
func TestLogfileThatCannotBeWritten(t *testing.T) {
	for _, batched := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "log")
		lr, sink, log := shortageRotator(t, path)
		feed := func(lines ...string) {
			lr.batching = batched
			for _, l := range lines {
				lr.processLine([]byte(l))
			}
			lr.flushBatch()
			lr.batching = false
		}
		lr.writeFile = shortWrites(syscall.ENOSPC, 2, 0, 0)
		if batched { // the lines before the failure are written
			lr.writeFile = shortWrites(syscall.ENOSPC, 6, 0, 0)
			feed("zer\n", "one\n", "two\n", "three\n")
		} else {
			feed("one\n", "two\n", "three\n")
		}
		if n := log.count("logfile write failed"); n != 1 {
			t.Errorf("batched %v: the failure was logged %d times, want once", batched, n)
		}
		feed("four\n")
		want := "on\nfour\n"
		if batched {
			want = "zer\n" + want
		}
		wantFile(t, path, want)
		if lr.currentSize != int64(len(want)) {
			t.Errorf("batched %v: the size is taken for %d, want %d", batched, lr.currentSize, len(want))
		}
		if !strings.HasSuffix(sink.String(), "one\ntwo\nthree\nfour\n") {
			t.Errorf("batched %v: the logger beside the file got %q, want every line", batched, sink)
		}
		// The next time is another.
		lr.writeFile = shortWrites(syscall.ENOSPC, 0)
		feed("five\n")
		if n := log.count("logfile write failed"); n != 2 {
			t.Errorf("batched %v: logged %d times, want a second one", batched, n)
		}
	}
}

// log-min-files makes room for the rest of the line, when the owner of the
// files is over quota too.
func TestLogfileRestOfLineAfterDrain(t *testing.T) {
	for _, full := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		path := filepath.Join(t.TempDir(), "log")
		lr, _, log := shortageRotator(t, path)
		lr.minFiles = 1
		for _, stamp := range []string{"20260101-000000", "20260102-000000"} {
			if err := os.WriteFile(path+"."+stamp, []byte("old\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		lr.writeFile = shortWrites(full, 2)
		lr.processLine([]byte("one\n"))
		lr.processLine([]byte("two\n"))
		wantFile(t, path, "one\ntwo\n")
		if _, err := os.Stat(path + ".20260101-000000"); err == nil {
			t.Errorf("%v: the oldest file was not removed", full)
		}
		if n := log.count("write failed"); n != 0 {
			t.Errorf("%v: %d failures logged for a line that was written", full, n)
		}
	}
}

// An alert file on a full filesystem: one message, not one per line.
func TestAlertFileThatCannotBeWritten(t *testing.T) {
	lr, _, log := shortageRotator(t, filepath.Join(t.TempDir(), "log"))
	lr.alertFilePath, lr.alertLevel, lr.defaultLevel = "/dev/full", 3, 3
	for range 3 {
		lr.processLine([]byte("line\n"))
	}
	if lr.alertFile == nil {
		t.Skip("/dev/full cannot be opened here")
	}
	if n := log.count("alert-file write failed"); n != 1 {
		t.Errorf("the failure was logged %d times, want once", n)
	}
	wantFile(t, lr.filePath, "line\nline\nline\n")
}

// Room that log-min-files makes for a line completes that line only: the
// part of an earlier one the file ends in stays a line of its own.
func TestLogfileDrainDoesNotJoinAnEarlierLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	lr, _, _ := shortageRotator(t, path)
	lr.minFiles = 1
	old := func(stamp string) {
		if err := os.WriteFile(path+"."+stamp, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old("20260101-000000")
	lr.writeFile = shortWrites(syscall.ENOSPC, 2, 0)
	lr.processLine([]byte("one\n")) // nothing to remove: cut off for good
	old("20260102-000000")
	lr.processLine([]byte("two\n"))
	wantFile(t, path, "on\ntwo\n")
	if lr.currentSize != 7 {
		t.Errorf("the size is taken for %d, want 7", lr.currentSize)
	}
}
