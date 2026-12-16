package service

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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
