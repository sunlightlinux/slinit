package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStartLoggerRoutesData(t *testing.T) {
	// Use `tee SINK` as a whitespace-splittable "logger": it reads its
	// stdin (our pipe) and writes to a file we can assert on. Widely
	// available on Alpine/Void/Debian without shell redirection tricks.
	dir := t.TempDir()
	sink := filepath.Join(dir, "sink")

	w, err := startLogger("tee " + sink)
	if err != nil {
		t.Fatalf("startLogger: %v", err)
	}
	msg := "hello from producer\n"
	if _, err := w.Write([]byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	// Close the write end so tee sees EOF and exits.
	w.Close()

	// Poll for the file with a short timeout; logger runs in a goroutine.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(sink)
		if err == nil && string(data) == msg {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	got, _ := os.ReadFile(sink)
	t.Errorf("timed out waiting for logger sink; got %q, want %q", string(got), msg)
}

func TestStartLoggerRejectsEmpty(t *testing.T) {
	if _, err := startLogger(""); err == nil {
		t.Error("empty spec should fail")
	}
	if _, err := startLogger("   "); err == nil {
		t.Error("whitespace-only spec should fail")
	}
}

// TestStartLoggerLeavesOurOutput: the logger held the caller's stdout, so
// a caller that read it, $(start-stop-daemon ...), waited for the daemon.
func TestStartLoggerLeavesOurOutput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	in, err := startLogger("cat")
	os.Stdout, os.Stderr = oldOut, oldErr
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close() // the daemon: still there
	if _, err := in.WriteString("x"); err != nil {
		t.Fatal(err)
	}
	r.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := r.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("read %d, %v from our output; want an end with the logger running", n, err)
	}
}

// TestStartLoggerQuotes: a command with quotes is the shell's to split.
func TestStartLoggerQuotes(t *testing.T) {
	sink := filepath.Join(t.TempDir(), "a b")
	w, err := startLogger("cat > '" + sink + "'")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("x"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if b, _ := os.ReadFile(sink); string(b) == "x" {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the logger did not write to the quoted name")
		}
	}
}
