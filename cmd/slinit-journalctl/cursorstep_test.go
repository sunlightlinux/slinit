package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// The wall clock set back during a boot (chronyd, after a clock that ran
// ahead) gave the entries after it earlier times than the cursor, and
// reading on from it showed none of them until the clock had caught up.
func TestCursorAfterTheClockIsSetBack(t *testing.T) {
	// Not on a whole microsecond: a binary journal drops the rest.
	base := time.Now().Add(-5 * time.Hour).Truncate(time.Second).UnixNano() + 123
	mk := func(msg string, mts int64, at time.Duration) *journal.Event {
		return &journal.Event{Ts: base + int64(at), Mts: mts * 1e9, BootID: testBoot2, Unit: "u", Msg: msg, Prio: 6}
	}
	events := []*journal.Event{
		mk("before", 1, 3*time.Hour), mk("cursor", 2, 3*time.Hour+time.Second),
		mk("set back", 3, time.Hour), mk("later", 4, time.Hour+time.Second),
	}
	for _, format := range []string{"binary", "jsonl"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			var s journald.Sink
			var err error
			if format == "binary" {
				s, err = journald.NewBinarySink(journald.BinarySinkOptions{Dir: dir})
			} else {
				s, err = journald.NewFileSink(dir, 1)
			}
			if err != nil {
				t.Fatal(err)
			}
			buf := journal.NewEventBuffer(10)
			for _, e := range events {
				if err := s.Handle(e); err != nil {
					t.Fatal(err)
				}
				buf.Push(e)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			systemJournalIn(t, dir)
			currentBootIs(t, testBoot2)
			sock := serveJournalBuffer(t, buf)
			old := defaultSystemSocket
			defaultSystemSocket = sock
			t.Cleanup(func() { defaultSystemSocket = old })

			fromRing := formatCursor(refOf(events[1]))
			onDisk := fromRing
			if format == "binary" {
				onDisk = strings.Replace(fromRing, "123;", "000;", 1)
			}
			for _, token := range []string{fromRing, onDisk} {
				cf := filepath.Join(t.TempDir(), "cursor")
				for _, where := range [][]string{{"-D", dir}, nil} { // the files, the live journal
					for _, c := range []struct {
						opt, want string
					}{
						{"-c", "cursor\nset back\nlater\n"},
						{"--after-cursor", "set back\nlater\n"},
						{"--cursor-file", "set back\nlater\n"},
					} {
						arg := token
						if c.opt == "--cursor-file" {
							if arg = cf; writeCursorFile(cf, token) != nil {
								t.Fatal("cannot write the cursor file")
							}
						}
						got, err := queryLive(t, sock, append([]string{c.opt, arg}, where...)...)
						if err != nil || got != c.want {
							t.Errorf("%s %s %v: %q, %v; want %q", c.opt, token, where, got, err, c.want)
						}
					}
				}
			}
		})
	}
}
