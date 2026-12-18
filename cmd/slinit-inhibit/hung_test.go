package main

import (
	"bytes"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// shortTimeout makes a question end at once.
func shortTimeout(t *testing.T) {
	t.Helper()
	prev := queryTimeout
	queryTimeout = 20 * time.Millisecond
	t.Cleanup(func() { queryTimeout = prev })
}

// endsUnanswered wants f to end by itself, saying that nobody answered.
func endsUnanswered(t *testing.T, what string, f func() string) {
	t.Helper()
	done := make(chan string, 1)
	go func() { done <- f() }()
	select {
	case msg := <-done:
		if !strings.Contains(msg, "did not answer") {
			t.Errorf("%s: %q, want that nobody answered", what, msg)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("%s does not end", what)
	}
}

// A login manager or bus daemon that takes the call and says nothing must
// not hang the command with it.
func TestQuestionsToAHungDaemonEnd(t *testing.T) {
	shortTimeout(t)
	conn, _ := dbustest.Peer(t) // nobody reads, nobody answers
	b := systemBus{conn: conn, obj: conn.Object(login1Dest, login1Path)}
	text := func(err error) string {
		if err == nil {
			return ""
		}
		return err.Error()
	}
	endsUnanswered(t, "ListInhibitors", func() string { _, err := b.ListInhibitors(); return text(err) })
	endsUnanswered(t, "Inhibit", func() string { _, err := b.Inhibit("sleep", "me", "test", "block"); return text(err) })
	endsUnanswered(t, "WatchPrepare", func() string { _, err := b.WatchPrepare("sleep"); return text(err) })
}

func TestConnectToAHungBusEnds(t *testing.T) {
	shortTimeout(t)
	dir, err := os.MkdirTemp("", "si") // short enough for a socket's path
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", dir+"/bus")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path="+dir+"/bus")
	endsUnanswered(t, "slinit-inhibit --list", func() string {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"--list"}, &stdout, &stderr, connect); code != 1 {
			t.Errorf("exit status %d, want 1", code)
		}
		return stderr.String()
	})
}
