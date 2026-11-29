package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakeBus struct {
	fd       int
	err      error
	got      []string // what, who, why, mode of the last Inhibit
	inhibits []inhibitor
}

func (f *fakeBus) Inhibit(what, who, why, mode string) (int, error) {
	f.got = []string{what, who, why, mode}
	return f.fd, f.err
}

func (f *fakeBus) ListInhibitors() ([]inhibitor, error) { return f.inhibits, f.err }

func connectTo(b login1) func() (login1, error) {
	return func() (login1, error) { return b, nil }
}

func TestParseArgs(t *testing.T) {
	o, _, err := parseArgs([]string{"--what=sleep", "--why", "backup", "--mode=delay", "rsync", "-a", "x"})
	if err != nil {
		t.Fatal(err)
	}
	if o.what != "sleep" || o.why != "backup" || o.mode != "delay" || o.who != "rsync -a x" ||
		strings.Join(o.command, " ") != "rsync -a x" {
		t.Fatalf("parsed %+v", o)
	}
	// Defaults, and options after the command belong to the command.
	o, _, err = parseArgs([]string{"--", "sleep", "--what=x"})
	if err != nil {
		t.Fatal(err)
	}
	if o.what != "idle:sleep:shutdown" || o.mode != "block" || o.why != "Unknown reason" || len(o.command) != 2 {
		t.Fatalf("defaults %+v", o)
	}
	for _, bad := range [][]string{
		nil,                         // no command
		{"--mode=block-weak", "sh"}, // slinit-logind refuses it
		{"--what"},                  // missing value
		{"--bogus", "sh"},
		{"--list", "sh"},
	} {
		if _, _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q) accepted", bad)
		}
	}
}

// The lock is held while the command runs, released when it exits, and
// never seen by the command: godbus hands the descriptor over without
// close-on-exec.
func TestLockHeldNotInherited(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil { // no O_CLOEXEC, as godbus delivers it
		t.Fatal(err)
	}
	ours := os.NewFile(uintptr(p[0]), "ours")
	defer ours.Close()
	bus := &fakeBus{fd: p[1]}
	script := "test -e /proc/self/fd/" + strconv.Itoa(p[1]) + " && exit 9; exit 3"
	var errb bytes.Buffer
	code := run([]string{"--what=sleep", "sh", "-c", script}, io.Discard, &errb, connectTo(bus))
	if code != 3 {
		t.Fatalf("exit %d (stderr %q), want 3: 9 means the command inherited the lock", code, errb.String())
	}
	if bus.got[0] != "sleep" || bus.got[1] != "sh -c "+script || bus.got[3] != "block" {
		t.Fatalf("Inhibit args %q", bus.got)
	}
	// Our end sees EOF: the lock's descriptor was closed on the way out.
	ours.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := ours.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("lock still held after exit: %d %v", n, err)
	}
}

func TestExitStatus(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   int
	}{
		{"exit 0", 0},
		{"exit 42", 42},
		{"kill -TERM $$", 128 + 15},
	} {
		var p [2]int
		if err := syscall.Pipe(p[:]); err != nil {
			t.Fatal(err)
		}
		code := run([]string{"sh", "-c", tc.script}, io.Discard, io.Discard, connectTo(&fakeBus{fd: p[1]}))
		syscall.Close(p[0])
		if code != tc.want {
			t.Errorf("%q: exit %d, want %d", tc.script, code, tc.want)
		}
	}
	if code := run([]string{"/nonexistent/cmd"}, io.Discard, io.Discard, connectTo(&fakeBus{fd: -1})); code != 1 {
		t.Errorf("missing command: exit %d, want 1", code)
	}
}

// A bus error is one line, and the command does not run without the lock.
func TestBusError(t *testing.T) {
	var errb bytes.Buffer
	bus := &fakeBus{err: errors.New("Inhibit: access\ndenied")}
	code := run([]string{"sh", "-c", "exit 0"}, io.Discard, &errb, connectTo(bus))
	if code != 1 || strings.Count(errb.String(), "\n") != 1 || !strings.Contains(errb.String(), "access denied") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestList(t *testing.T) {
	bus := &fakeBus{inhibits: []inhibitor{
		{What: "sleep", Who: "GNOME Shell", Why: "Locking screen", Mode: "delay", UID: 0, PID: 1},
	}}
	var out bytes.Buffer
	if code := run([]string{"--list"}, &out, io.Discard, connectTo(bus)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(out.String(), "\n")
	if f := strings.Fields(lines[0]); strings.Join(f, " ") != "WHO UID USER PID COMM WHAT WHY MODE" {
		t.Fatalf("header %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "GNOME Shell ") || !strings.HasSuffix(strings.TrimSpace(lines[1]), "Locking screen delay") {
		t.Fatalf("row %q", lines[1])
	}
	if !strings.Contains(out.String(), "\n1 inhibitors listed.\n") {
		t.Fatalf("no footer in %q", out.String())
	}

	out.Reset()
	run([]string{"--list", "--no-legend"}, &out, io.Discard, connectTo(bus))
	if strings.Count(out.String(), "\n") != 1 || strings.Contains(out.String(), "WHO") {
		t.Fatalf("--no-legend printed %q", out.String())
	}

	out.Reset()
	run([]string{"--list"}, &out, io.Discard, connectTo(&fakeBus{}))
	if out.String() != "No inhibitors.\n" {
		t.Fatalf("empty list printed %q", out.String())
	}
}
