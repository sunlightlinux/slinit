package main

import (
	"errors"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// badClose is a sink whose Close closes it and fails, as one does whose
// last write or fsync found the disk full or broken.
type badClose struct{ journald.Sink }

func (b badClose) Close() error {
	b.Sink.Close()
	return errors.New("no space left on device")
}

// --relinquish-var and --flush gave up when the file they left could not be
// closed properly. It was closed all the same, and every event after that
// was refused until the daemon was restarted.
func TestSwapGoesOnWhenCloseFails(t *testing.T) {
	if err := journal.InitIDs("testhost"); err != nil {
		t.Skipf("journal IDs: %v", err)
	}
	for _, cmd := range []string{"relinquish-var", "flush"} {
		t.Run(cmd, func(t *testing.T) {
			primary, volatile := t.TempDir(), t.TempDir()
			f := sinkFactory{
				volatileDir: volatile,
				vacuum:      journald.VacuumOptions{Suffixes: []string{".journal"}},
				fileOpts:    journald.FileSinkOptions{FsyncEvery: 1, MaxSize: 1 << 20},
			}
			from, to := primary, volatile
			if cmd == "flush" {
				from, to = volatile, primary
			}
			s, _, err := f.binary(from)
			if err != nil {
				t.Fatal(err)
			}
			g := &guardedSink{inner: badClose{s}, currentDir: from, primaryDir: primary, volatileDir: volatile, factory: f.binary}
			defer g.Close()
			if err := g.Handle(&journal.Event{Ts: 1e9, Msg: "before"}); err != nil {
				t.Fatal(err)
			}
			if cmd == "flush" {
				err = g.FlushVolatile()
			} else {
				err = g.RelinquishVar()
			}
			if err == nil {
				t.Error("the failed close is not reported")
			}
			if err := g.Handle(&journal.Event{Ts: 2e9, Msg: "after"}); err != nil {
				t.Errorf("event after the command: %v", err)
			}
			if g.CurrentDir() != to {
				t.Errorf("writes to %s, want %s", g.CurrentDir(), to)
			}
		})
	}
}
