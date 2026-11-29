package main

import (
	"bytes"
	"net"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// listen points syslogSocket at a fresh datagram socket and returns a
// function collecting what arrived, parsed as slinit's /dev/log reader
// parses it.
func listen(t *testing.T) func() []*journal.Event {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	saved := syslogSocket
	syslogSocket = path
	t.Cleanup(func() { syslogSocket = saved })
	return func() []*journal.Event {
		var out []*journal.Event
		buf := make([]byte, 65536)
		for {
			conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			n, err := conn.Read(buf)
			if err != nil {
				return out
			}
			out = append(out, journal.ParseSyslog(buf[:n]))
		}
	}
}

func TestStdin(t *testing.T) {
	got := listen(t)
	in := strings.NewReader("first\n<3>broken\n<9>not a level\nno newline")
	var errb bytes.Buffer
	if code := run([]string{"/usr/bin/slinit-cat", "-t", "ops", "-p", "warning"}, in, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	want := []struct {
		msg  string
		prio journal.Priority
	}{
		{"first", 4}, {"broken", 3}, {"<9>not a level", 4}, {"no newline", 4},
	}
	evs := got()
	if len(evs) != len(want) {
		t.Fatalf("got %d messages, want %d", len(evs), len(want))
	}
	for i, w := range want {
		e := evs[i]
		if e.Msg != w.msg || e.Prio != w.prio || e.SyslogIdentifier != "ops" {
			t.Errorf("message %d = %q prio %d ident %q, want %q prio %d ident ops", i, e.Msg, e.Prio, e.SyslogIdentifier, w.msg, w.prio)
		}
	}
}

func TestLevelPrefixOff(t *testing.T) {
	got := listen(t)
	run([]string{"slinit-cat", "--level-prefix=no"}, strings.NewReader("<3>kept\n"), &bytes.Buffer{})
	evs := got()
	if len(evs) != 1 || evs[0].Msg != "<3>kept" || evs[0].Prio != 6 || evs[0].SyslogIdentifier != "slinit-cat" {
		t.Fatalf("got %+v", evs[0])
	}
}

// A line longer than maxLine arrives whole, in pieces, not cut short.
func TestLongLine(t *testing.T) {
	got := listen(t)
	long := strings.Repeat("x", 2*maxLine+10)
	run([]string{"slinit-cat"}, strings.NewReader(long+"\n"), &bytes.Buffer{})
	var b strings.Builder
	evs := got()
	for _, e := range evs {
		b.WriteString(e.Msg)
	}
	if len(evs) != 3 || b.String() != long {
		t.Fatalf("%d pieces, %d bytes; want 3 pieces, %d bytes", len(evs), b.Len(), len(long))
	}
}

func TestCommand(t *testing.T) {
	got := listen(t)
	code := run([]string{"slinit-cat", "--stderr-priority=err", "sh", "-c", "echo out; echo err >&2; exit 7"}, nil, &bytes.Buffer{})
	if code != 7 {
		t.Fatalf("exit %d, want the command's 7", code)
	}
	var lines []string
	for _, e := range got() {
		lines = append(lines, e.SyslogIdentifier+"/"+string(rune('0'+e.Prio))+"/"+e.Msg)
	}
	sort.Strings(lines) // two pipes: no order between them
	if strings.Join(lines, ",") != "sh/3/err,sh/6/out" {
		t.Fatalf("got %q", lines)
	}

	if code := run([]string{"slinit-cat", "sh", "-c", "kill -TERM $$"}, nil, &bytes.Buffer{}); code != 128+15 {
		t.Fatalf("killed command: exit %d", code)
	}
}

func TestNoSocket(t *testing.T) {
	saved := syslogSocket
	syslogSocket = filepath.Join(t.TempDir(), "none")
	defer func() { syslogSocket = saved }()
	var errb bytes.Buffer
	if code := run([]string{"slinit-cat"}, strings.NewReader("x\n"), &errb); code != 1 || strings.Count(errb.String(), "\n") != 1 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestParseArgs(t *testing.T) {
	o, err := parseArgs([]string{"-tfoo", "-p3", "cmd", "-p", "x"})
	if err != nil || o.ident != "foo" || o.prio != 3 || o.stderrPrio != 3 || strings.Join(o.command, " ") != "cmd -p x" {
		t.Fatalf("%+v %v", o, err)
	}
	for _, bad := range [][]string{
		{"-p", "8"}, {"--priority=loud"}, {"--level-prefix=maybe"}, {"-t", "two words"}, {"--bogus"}, {"-t"},
	} {
		if _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q) accepted", bad)
		}
	}
}

// A log that went away does not stop the command: the line is retried
// on a fresh socket, then dropped and counted, never returned as an
// error that would close the command's pipe.
func TestLogGoneDropsLines(t *testing.T) {
	dir := t.TempDir()
	prev := syslogSocket
	syslogSocket = dir + "/absent"
	t.Cleanup(func() { syslogSocket = prev })
	a, b := net.Pipe()
	b.Close()
	l := &logConn{c: a}
	w := &lineWriter{conn: l, ident: "t", prio: 6}
	if n, err := w.Write([]byte("one\ntwo\n")); err != nil || n != 8 {
		t.Fatalf("Write = %d, %v; want 8, nil", n, err)
	}
	if l.dropped != 2 {
		t.Errorf("dropped %d, want 2", l.dropped)
	}
}
