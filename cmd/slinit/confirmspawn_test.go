//go:build linux

package main

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// The confirm-spawn prompt runs in BringUp with the scheduling lock
// held. It used to read the console with no limit, so a boot with
// slinit.confirm-spawn and nobody at the console stopped there for
// ever, the whole state machine and control socket with it.
func TestConfirmSpawnGivesUpAndProceeds(t *testing.T) {
	con := newPtyConsole(t)
	ask := makeConfirmSpawnPrompt(logging.New(logging.LevelError), con.path, 200*time.Millisecond)

	answer := make(chan bool, 1)
	go func() { answer <- ask("svc") }()
	select {
	case yes := <-answer:
		if !yes {
			t.Error("an unanswered prompt skipped the service; the default is yes")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the prompt waited past its timeout for an answer nobody gave")
	}
	con.waitFor(t, 0, "defaulting to yes")
}

// An answer within the time still counts.
func TestConfirmSpawnHonoursAnAnswer(t *testing.T) {
	con := newPtyConsole(t)
	ask := makeConfirmSpawnPrompt(logging.New(logging.LevelError), con.path, 5*time.Second)

	answer := make(chan bool, 1)
	go func() { answer <- ask("svc") }()
	con.waitFor(t, 0, "[Y/n]")
	con.key(t, 'n')
	select {
	case yes := <-answer:
		if yes {
			t.Error("'n' did not skip the service")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the prompt did not take the answer")
	}
}

// On a console that has stopped (Ctrl-S, Scroll Lock, XOFF) the prompt
// itself could not be written, and the timeout, which is for the answer,
// was never reached.
func TestConfirmSpawnProceedsOnAStoppedConsole(t *testing.T) {
	con := newPtyConsole(t)
	ctl, err := os.OpenFile(con.path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	if err := unix.IoctlSetInt(int(ctl.Fd()), unix.TCXONC, unix.TCOOFF); err != nil {
		t.Fatal(err)
	}
	defer unix.IoctlSetInt(int(ctl.Fd()), unix.TCXONC, unix.TCOON)
	ask := makeConfirmSpawnPrompt(logging.New(logging.LevelError), con.path, 200*time.Millisecond)
	answer := make(chan bool, 1)
	go func() { answer <- ask("svc") }()
	select {
	case yes := <-answer:
		if !yes {
			t.Error("an unanswered prompt skipped the service")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the prompt is still being written, with the scheduling lock held")
	}
}
