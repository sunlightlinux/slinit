package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// fullSink refuses events while err is set.
type fullSink struct {
	err  error
	evts []*journal.Event
}

func (f *fullSink) Handle(e *journal.Event) error {
	if f.err != nil {
		return f.err
	}
	f.evts = append(f.evts, e)
	return nil
}
func (f *fullSink) Close() error { return nil }

func captureWarnings(t *testing.T) *[]string {
	var said []string
	was := warnLost
	warnLost = func(s string) { said = append(said, s) }
	t.Cleanup(func() { warnLost = was })
	return &said
}

// Events the disk had no room for were counted, and the number shown when
// the daemon stopped: the journal had a gap that nothing told of.
func TestLostEventsAreNoted(t *testing.T) {
	if err := journal.InitIDs("testhost"); err != nil {
		t.Skipf("journal IDs: %v", err)
	}
	said := captureWarnings(t)
	sink := &fullSink{}
	g := &guardedSink{inner: sink, flushDelay: time.Hour}
	defer g.Close()
	send := func(msg string) { g.Handle(&journal.Event{Msg: msg, Ts: 1e9}) }
	send("before")
	sink.err = &os.PathError{Op: "write", Path: "x", Err: unix.ENOSPC}
	for range 7 {
		send("lost")
	}
	if len(*said) != 1 || !strings.Contains((*said)[0], "no space left") {
		t.Errorf("said on stderr: %q, want the reason, once", *said)
	}
	sink.err = nil
	send("after")
	send("later")
	var got []string
	for _, e := range sink.evts {
		got = append(got, e.Msg)
	}
	if len(got) != 4 || got[1] != "after" || got[3] != "later" ||
		!strings.Contains(got[2], "7 events") || !strings.Contains(got[2], "no space left") {
		t.Fatalf("stored %q, want one note of 7 events after \"after\"", got)
	}
	if e := sink.evts[2]; e.Prio != journal.PriorityWarning || e.Pid != os.Getpid() || e.Ts == 0 {
		t.Errorf("the note: %+v", e)
	}
	// A disk that fills up again and again does not fill stderr too.
	for range 5 {
		g.lost.noted = time.Time{}
		sink.err = errors.New("again")
		send("lost")
		sink.err = nil
		send("ok")
	}
	if len(*said) != 1 {
		t.Errorf("said %d times within a minute: %q", len(*said), *said)
	}
}

// On a real full disk: the events in the journal and the numbers in its
// notes add up to what was sent. The jsonl format loses events in batches,
// some of them in the delayed flush, and a note can be lost with one.
func TestLostEventsAddUp(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts, only inside a namespace of the test's own")
	}
	if err := journal.InitIDs("testhost"); err != nil {
		t.Skipf("journal IDs: %v", err)
	}
	captureWarnings(t)
	for _, format := range []string{"jsonl", "binary"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			if err := unix.Mount("small", dir, "tmpfs", 0, "size=1m"); err != nil {
				t.Skipf("mount a tmpfs: %v", err)
			}
			defer unix.Unmount(dir, unix.MNT_DETACH)
			f := sinkFactory{fileOpts: journald.FileSinkOptions{FsyncEvery: 32, MaxSize: 1 << 18}}
			open := f.jsonl
			if format == "binary" {
				open = f.binary
			}
			s, _, err := open(dir)
			if err != nil {
				t.Fatal(err)
			}
			g := &guardedSink{inner: s, currentDir: dir, primaryDir: dir, flushDelay: time.Hour}
			sent := 0
			send := func(n int) {
				for range n {
					sent++
					g.Handle(&journal.Event{Ts: int64(sent) * 1e9, Msg: fmt.Sprintf("event %d %s", sent, strings.Repeat("x", 300))})
				}
			}
			for round := range 8 {
				send(20 + round)
				filler := filepath.Join(dir, "other")
				b := make([]byte, 4096)
				o, err := os.Create(filler)
				if err != nil {
					t.Fatal(err)
				}
				for err == nil {
					_, err = o.Write(b)
				}
				o.Close()
				send(40 + 7*round)
				g.lost.noted = time.Time{}
				if round%2 == 0 {
					g.Flush() // what the delayed flush does
					g.lost.noted = time.Time{}
					g.Flush() // nothing to write but the note, which is lost
				}
				if err := os.Remove(filler); err != nil {
					t.Fatal(err)
				}
				send(5)
				g.lost.noted = time.Time{}
			}
			g.Flush()
			g.lost.noted = time.Time{}
			send(1)
			if err := g.Close(); err != nil {
				t.Fatal(err)
			}
			stored, missing := 0, 0
			seen := func(e *journal.Event) bool {
				n := 0
				if _, err := fmt.Sscanf(e.Msg, "%d events may not", &n); err == nil {
					missing += n
				} else {
					stored++
				}
				return true
			}
			if format == "binary" {
				mr, err := journalbin.OpenDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer mr.Close()
				if err := mr.Iter(seen); err != nil {
					t.Fatal(err)
				}
			} else {
				files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
				for _, p := range files {
					b, err := os.ReadFile(p)
					if err != nil {
						t.Fatal(err)
					}
					for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
						e, err := journal.UnmarshalEvent([]byte(l))
						if err != nil {
							t.Fatal(err)
						}
						seen(e)
					}
				}
			}
			if missing == 0 {
				t.Fatal("nothing was lost; the test proves nothing")
			}
			if stored+missing != sent {
				t.Errorf("%d stored and %d noted as missing, of %d sent", stored, missing, sent)
			}
		})
	}
}
