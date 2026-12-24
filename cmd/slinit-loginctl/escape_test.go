package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// Text another user chose — a process's name and command line, a
// session's display, the remote user — is shown with its control
// characters escaped, so it cannot act on the terminal of whoever looks,
// nor write lines of its own into the output.
func TestStatusEscapesControls(t *testing.T) {
	oldProc, oldCg := procRoot, cgroupRoot
	t.Cleanup(func() { procRoot, cgroupRoot = oldProc, oldCg })
	dir := t.TempDir()
	procRoot, cgroupRoot = filepath.Join(dir, "proc"), filepath.Join(dir, "cg")
	write := func(path, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const bad = "x\x1b]0;t\x07\nState: gone\ty\u009b1m"
	const shown = `x\x1b]0;t\x07\x0aState: gone\x09y\xc2\x9b1m`
	write(filepath.Join(procRoot, "4242", "comm"), bad+"\n")
	write(filepath.Join(procRoot, "4242", "cmdline"), bad+"\x00--ż\x00")
	write(filepath.Join(cgroupRoot, "c2", "cgroup.procs"), "4242\n")

	b := newFakeBus()
	c2 := b.props["/org/freedesktop/login1/session/c2"]
	c2["Scope"] = dbus.MakeVariant(filepath.Join(cgroupRoot, "c2"))
	c2["Display"] = dbus.MakeVariant(bad)
	c2["TTY"] = dbus.MakeVariant(bad)
	c2["Remote"], c2["RemoteUser"] = dbus.MakeVariant(true), dbus.MakeVariant(bad)
	c2["RemoteHost"] = dbus.MakeVariant("h")

	st := run(t, b, "session-status", "c2")
	for _, want := range []string{
		"Leader: 4242 (" + shown + ")\n", "Display: " + shown + "\n", "TTY: " + shown + "\n",
		"Remote: " + shown + "@h\n", "4242 " + shown + " --ż\n",
	} {
		if !strings.Contains(st, want) {
			t.Errorf("session-status has no %q:\n%q", want, st)
		}
	}
	for name, out := range map[string]string{"session-status": st, "list-sessions": run(t, b, "list-sessions")} {
		if strings.ContainsAny(out, "\x1b\x07\t\u009b") || strings.Contains(out, "\nState: gone") {
			t.Errorf("%s passes control characters on:\n%q", name, out)
		}
	}

	// show is read by programs: as systemd's, a value is as it is, but
	// one of several lines is not shown.
	if got := run(t, b, "show-session", "c2", "-p", "Display"); got != "Display=[unprintable]\n" {
		t.Errorf("show-session -p Display: %q", got)
	}
	if got := run(t, b, "show-session", "c2"); !strings.Contains(got, "Display=[unprintable]\n") {
		t.Errorf("show-session leaves the display out:\n%s", got)
	}
	c2["Display"] = dbus.MakeVariant("a\tb")
	if got := run(t, b, "show-session", "c2", "-p", "Display", "--value"); got != "a\tb\n" {
		t.Errorf("show-session -p Display --value: %q", got)
	}
}

// A refusal quotes the inhibitor in the way, which any user may have
// taken.
func TestErrorsEscapeControls(t *testing.T) {
	err := fmt.Errorf("PowerOff: %w", dbus.MakeFailedError(errors.New("held by x\x1b]0;t\x07\ny")))
	if got := errText(err); got != `PowerOff: held by x\x1b]0;t\x07\x0ay` {
		t.Errorf("errText: %q", got)
	}
}
