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
	prepare  chan string // WatchPrepare's announcements
	watched  string
}

func (f *fakeBus) Inhibit(what, who, why, mode string) (int, error) {
	f.got = []string{what, who, why, mode}
	return f.fd, f.err
}

func (f *fakeBus) ListInhibitors() ([]inhibitor, error) { return f.inhibits, f.err }

func (f *fakeBus) WatchPrepare(what string) (<-chan string, error) {
	f.watched = what
	if f.prepare == nil {
		f.prepare = make(chan string, 1)
	}
	return f.prepare, nil
}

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
		nil,                   // no command
		{"--mode=weak", "sh"}, // not a mode
		{"--what"},            // missing value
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

// --signal: the command gets the signal when logind announces the
// operation, and its exit ends the run (releasing the delay lock).
func TestSignalOnPrepare(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil {
		t.Fatal(err)
	}
	ours := os.NewFile(uintptr(p[0]), "ours")
	defer ours.Close()
	bus := &fakeBus{fd: p[1], prepare: make(chan string, 1)}
	go func() {
		time.Sleep(300 * time.Millisecond)
		bus.prepare <- "sleep"
	}()
	var errb bytes.Buffer
	start := time.Now()
	code := run([]string{"--what=sleep", "--mode=delay", "--signal=USR1", "sh", "-c",
		"trap 'kill $!; exit 7' USR1; sleep 10 & wait $!"}, io.Discard, &errb, connectTo(bus))
	if code != 7 || time.Since(start) > 5*time.Second {
		t.Fatalf("exit %d after %v (stderr %q), want 7 from the USR1 trap", code, time.Since(start), errb.String())
	}
	if bus.watched != "sleep" || !strings.Contains(errb.String(), "SIGUSR1") {
		t.Errorf("watched %q, stderr %q", bus.watched, errb.String())
	}
}

func TestSignalParsing(t *testing.T) {
	for in, want := range map[string]syscall.Signal{"TERM": syscall.SIGTERM, "SIGusr1": syscall.SIGUSR1, "9": syscall.SIGKILL} {
		o, _, err := parseArgs([]string{"--mode=delay", "--signal", in, "sh"})
		if err != nil || o.signal != want {
			t.Errorf("--signal %s: %v %v", in, o.signal, err)
		}
	}
	for _, bad := range [][]string{
		{"--signal=TERM", "sh"},                  // needs --mode=delay
		{"--mode=delay", "--signal=BOGUS", "sh"}, // unknown
		{"--mode=delay", "--signal=0", "sh"},
		{"--list", "--signal=TERM"},
	} {
		if _, _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q) accepted", bad)
		}
	}
}

// A PrepareFor* signal counts only from logind's connection.
func TestFromLogind(t *testing.T) {
	if !fromLogind(":1.5", ":1.5") || !fromLogind("org.freedesktop.login1", ":1.5") {
		t.Error("logind's own signal refused")
	}
	if fromLogind(":1.99", ":1.5") || fromLogind("", ":1.5") || fromLogind("", "") {
		t.Error("a signal from another client accepted")
	}
}

// --list --json=short|pretty prints the list as systemd-inhibit --json
// does: an array of objects keyed by the column names, uid and pid as
// numbers, no legend; an empty list prints nothing, as there. --json=off
// is the table.
func TestListJSON(t *testing.T) {
	bus := &fakeBus{inhibits: []inhibitor{
		{What: "sleep", Who: "GNOME Shell", Why: "Locking screen", Mode: "delay", UID: 4294967294, PID: 4294967294},
	}}
	var out bytes.Buffer
	if code := run([]string{"--list", "--json=short"}, &out, io.Discard, connectTo(bus)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := `[{"who":"GNOME Shell","uid":4294967294,"user":"n/a","pid":4294967294,"comm":"n/a","what":"sleep","why":"Locking screen","mode":"delay"}]` + "\n"
	if out.String() != want {
		t.Fatalf("--json=short printed\n%s\nwant\n%s", out.String(), want)
	}

	out.Reset()
	if code := run([]string{"--json", "pretty", "--list"}, &out, io.Discard, connectTo(bus)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(out.String(), "[\n  {\n    \"who\": \"GNOME Shell\",\n") || strings.Contains(out.String(), "listed") {
		t.Fatalf("--json pretty printed %q", out.String())
	}

	out.Reset()
	run([]string{"--list", "--json=short"}, &out, io.Discard, connectTo(&fakeBus{}))
	if out.String() != "" {
		t.Fatalf("empty list as JSON printed %q", out.String())
	}

	out.Reset()
	run([]string{"--list", "--json=short", "--json=off"}, &out, io.Discard, connectTo(bus))
	if !strings.HasPrefix(out.String(), "WHO ") {
		t.Fatalf("--json=off printed %q", out.String())
	}

	for _, bad := range [][]string{{"--list", "--json=yaml"}, {"--list", "--json"}} {
		if _, _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q) accepted", bad)
		}
	}
}

// logind takes delay locks on shutdown and sleep alone, so without
// --what= a delay lock is on those two (systemd 04693ada95); it was asked
// for with idle as well and always refused.
func TestDelayDefaultWhat(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"true"}, "idle:sleep:shutdown"},
		{[]string{"--mode=block-weak", "true"}, "idle:sleep:shutdown"},
		{[]string{"--mode=delay", "true"}, "sleep:shutdown"},
		{[]string{"--mode=delay", "--what=sleep", "true"}, "sleep"},
		{[]string{"--what=idle:sleep:shutdown", "--mode=delay", "true"}, "idle:sleep:shutdown"},
	} {
		o, _, err := parseArgs(c.args)
		if err != nil {
			t.Fatal(err)
		}
		if o.what != c.want {
			t.Errorf("%q asks for %q, want %q", c.args, o.what, c.want)
		}
	}
}
