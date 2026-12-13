package logging

import (
	"io"
	"sync"
	"testing"
)

type journalRec struct {
	level Level
	msg   string
}

func journalCapture(l *Logger) *[]journalRec {
	var got []journalRec
	l.SetJournal(func(level Level, msg string) { got = append(got, journalRec{level, msg}) })
	return &got
}

// The journal follows the main log level, not the console's: the boot
// console shows warnings and up while the main log keeps info.
func TestJournalGetsMessagesAtMainLevel(t *testing.T) {
	l := New(LevelWarn)
	l.SetOutput(io.Discard)
	l.SetMainLevel(LevelInfo)
	got := journalCapture(l)

	l.Debug("d %d", 1)
	l.Info("i %d", 2)
	l.Warn("w %d", 3)
	l.Error("e %d", 4)

	want := []journalRec{{LevelInfo, "i 2"}, {LevelWarn, "w 3"}, {LevelError, "e 4"}}
	if len(*got) != len(want) {
		t.Fatalf("journal got %v, want %v", *got, want)
	}
	for i, w := range want {
		if (*got)[i] != w {
			t.Errorf("journal[%d] = %v, want %v", i, (*got)[i], w)
		}
	}
}

// A service's started/stopped/failed line is a state event in the
// journal already; the log line must not put it there a second time,
// with the boot console or without.
func TestJournalSkipsServiceStateLines(t *testing.T) {
	for _, boot := range []bool{false, true} {
		l := New(LevelInfo)
		l.SetOutput(io.Discard)
		l.SetBootConsole(boot, false)
		got := journalCapture(l)

		l.ServiceStarted("a")
		l.ServiceStopped("a")
		l.ServiceFailed("a", false)
		l.ServiceFailed("a", true)
		if len(*got) != 0 {
			t.Errorf("bootConsole=%v: journal got %v, want nothing", boot, *got)
		}
		l.Warn("still here")
		if len(*got) != 1 {
			t.Errorf("bootConsole=%v: journal got %v, want the warning", boot, *got)
		}
	}
}

func TestJournalDetach(t *testing.T) {
	l := New(LevelInfo)
	l.SetOutput(io.Discard)
	got := journalCapture(l)
	l.SetJournal(nil)
	l.Error("gone")
	if len(*got) != 0 {
		t.Errorf("journal got %v after detach", *got)
	}
}

// SetJournal while others log: -race catches a plain field.
func TestSetJournalWhileLogging(t *testing.T) {
	l := New(LevelInfo)
	l.SetOutput(io.Discard)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			l.Info("x %d", i)
		}
	}()
	for i := 0; i < 2000; i++ {
		l.SetJournal(func(Level, string) {})
		l.SetJournal(nil)
	}
	wg.Wait()
}
