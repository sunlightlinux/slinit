package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/logindpower"
)

// asUserWithLogind makes the caller a user who is not root, with login as
// the login manager (nil: none).
func asUserWithLogind(t *testing.T, login *logindpower.Fake) {
	t.Helper()
	old, oldQuiet, oldPre := getuid, quiet, shutdownPre
	restore := logindpower.Use(login)
	t.Cleanup(func() { getuid, quiet, shutdownPre = old, oldQuiet, oldPre; restore() })
	getuid = func() int { return 1000 }
	quiet = true
	t.Setenv("DINIT_SOCKET_PATH", "")
	t.Setenv("SLINIT_SOCKET_PATH", "")
}

// What a user types to take the machine down goes to the login manager.
func TestAUsersRebootAsksTheLoginManager(t *testing.T) {
	for _, tc := range []struct {
		line string
		want string
	}{
		{"reboot", "RebootWithFlags[0]"},
		{"poweroff", "PowerOffWithFlags[0]"},
		{"halt", "HaltWithFlags[0]"},
		{"reboot now", "RebootWithFlags[0]"},
		{"shutdown reboot", "RebootWithFlags[0]"},
		{"shutdown poweroff now", "PowerOffWithFlags[0]"},
	} {
		login := &logindpower.Fake{}
		asUserWithLogind(t, login)
		words := strings.Fields(tc.line)
		full, ok := machineShutdownArgs(words[0], words[1:], false)
		if !ok {
			t.Errorf("%q: not taken as the machine's shutdown", tc.line)
			continue
		}
		handled, err := shutdownViaLogind(full)
		if !handled || err != nil || !reflect.DeepEqual(login.Calls, []string{tc.want}) {
			t.Errorf("%q: handled=%v err=%v calls=%v; want %s alone", tc.line, handled, err, login.Calls, tc.want)
		}
	}
}

func TestAUsersScheduledRebootAsksTheLoginManager(t *testing.T) {
	login := &logindpower.Fake{}
	asUserWithLogind(t, login)
	full, _ := machineShutdownArgs("reboot", []string{"+5", "back", "soon"}, false)
	handled, err := shutdownViaLogind(full)
	if !handled || err != nil || len(login.Calls) != 2 ||
		login.Calls[0] != "SetWallMessage[back soon true]" || !strings.HasPrefix(login.Calls[1], "ScheduleShutdown[reboot ") {
		t.Errorf("handled=%v err=%v calls=%v", handled, err, login.Calls)
	}
}

// Root, a named manager or socket, the user's own slinit (a plain
// shutdown), and what the login manager has no call for stay on the
// socket; so does a command line with a mistake, which is reported there.
func TestWhatStaysOnTheSocket(t *testing.T) {
	login := &logindpower.Fake{}
	asUserWithLogind(t, login)
	for _, line := range []string{
		"shutdown", "shutdown now", "shutdown +5", "soft-reboot", "softreboot",
		"shutdown softreboot", "reboot --fast", "reboot --superfast", "shutdown -k reboot",
		"reboot wobble", "start reboot",
	} {
		words := strings.Fields(line)
		full, ok := machineShutdownArgs(words[0], words[1:], false)
		if !ok {
			continue
		}
		if handled, err := shutdownViaLogind(full); handled || err != nil {
			t.Errorf("%q: handled=%v err=%v; want it left to the socket", line, handled, err)
		}
	}
	for _, line := range []string{"list", "softreboot", "suspend"} {
		words := strings.Fields(line)
		if _, ok := machineShutdownArgs(words[0], words[1:], false); ok {
			t.Errorf("%q is taken as the machine's shutdown", line)
		}
	}
	if _, ok := machineShutdownArgs("reboot", nil, true); ok {
		t.Error("--user, --system, a socket path or a passed socket: still the login manager")
	}
	t.Setenv("SLINIT_SOCKET_PATH", "/run/somewhere")
	if _, ok := machineShutdownArgs("reboot", nil, false); ok {
		t.Error("SLINIT_SOCKET_PATH names a socket: still the login manager")
	}
	t.Setenv("SLINIT_SOCKET_PATH", "")
	getuid = func() int { return 0 }
	if _, ok := machineShutdownArgs("reboot", nil, false); ok {
		t.Error("root asks the login manager")
	}
	if len(login.Calls) != 0 {
		t.Errorf("the login manager was called: %v", login.Calls)
	}
}

// The login manager's refusal is the answer; without one the socket is
// tried as before.
func TestRefusedAndAbsentLoginManager(t *testing.T) {
	asUserWithLogind(t, &logindpower.Fake{Answers: map[string]error{
		"RebootWithFlags": dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied", Body: []any{"Permission denied"}},
	}})
	if handled, err := shutdownViaLogind([]string{"reboot"}); !handled || err == nil || err.Error() != "Permission denied" {
		t.Errorf("refused: handled=%v err=%v", handled, err)
	}
	asUserWithLogind(t, nil)
	if handled, err := shutdownViaLogind([]string{"reboot"}); handled || err != nil {
		t.Errorf("no login manager: handled=%v err=%v; want the socket to be tried", handled, err)
	}
}

// The arguments the socket's path reads afterwards are the ones typed.
func TestTheArgumentsAreLeftAsTyped(t *testing.T) {
	asUserWithLogind(t, nil)
	args := []string{"-m", "hello", "now"}
	full, _ := machineShutdownArgs("reboot", args, false)
	_, _ = shutdownViaLogind(full)
	if want := []string{"-m", "hello", "now"}; !reflect.DeepEqual(args, want) {
		t.Errorf("args = %v, want %v", args, want)
	}
}

// A -c cancels the shutdown the login manager scheduled for the user;
// when it has none the user's own slinit is asked, as before.
func TestCancelAsksTheLoginManagerFirst(t *testing.T) {
	for _, line := range []string{"shutdown -c", "shutdown --cancel", "reboot -c", "shutdown reboot -c"} {
		words := strings.Fields(line)
		asUserWithLogind(t, &logindpower.Fake{})
		full, ok := machineShutdownArgs(words[0], words[1:], false)
		if !ok || !cancelsShutdown(full) {
			t.Errorf("%q is not taken as a cancel for the login manager", line)
		}
	}
	if cancelsShutdown([]string{"reboot", "+5"}) || cancelsShutdown([]string{"--status", "-c"}) {
		t.Error("a line without -c, or with --status first, is taken as a cancel")
	}

	login := &logindpower.Fake{Results: map[string][]any{"CancelScheduledShutdown": {true}}}
	asUserWithLogind(t, login)
	done, none, err := cancelViaLogind()
	if !done || none || err != nil || !reflect.DeepEqual(login.Calls, []string{"CancelScheduledShutdown[]"}) {
		t.Errorf("one pending: done=%v none=%v err=%v calls=%v", done, none, err, login.Calls)
	}

	asUserWithLogind(t, &logindpower.Fake{Results: map[string][]any{"CancelScheduledShutdown": {false}}})
	if done, none, err := cancelViaLogind(); done || !none || err != nil {
		t.Errorf("none pending: done=%v none=%v err=%v; want the user's own slinit asked next", done, none, err)
	}

	asUserWithLogind(t, nil)
	if done, none, err := cancelViaLogind(); done || none || err != nil {
		t.Errorf("no login manager: done=%v none=%v err=%v", done, none, err)
	}

	asUserWithLogind(t, &logindpower.Fake{Answers: map[string]error{
		"CancelScheduledShutdown": dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied", Body: []any{"Permission denied"}},
	}})
	if done, _, err := cancelViaLogind(); !done || err == nil || err.Error() != "Permission denied" {
		t.Errorf("refused: done=%v err=%v; want the refusal, final", done, err)
	}
}

// --status shows the shutdown the login manager scheduled for the user;
// when it has none the user's own slinit is asked, as before.
func TestStatusAsksTheLoginManagerFirst(t *testing.T) {
	for line, want := range map[string]bool{
		"shutdown --status": true, "reboot --status": true, "shutdown --status -c": true,
		"shutdown -c --status": false, "shutdown reboot +5": false,
	} {
		words := strings.Fields(line)
		asUserWithLogind(t, &logindpower.Fake{})
		full, ok := machineShutdownArgs(words[0], words[1:], false)
		if !ok || asksShutdownStatus(full) != want {
			t.Errorf("%q: taken=%v status=%v, want status=%v", line, ok, asksShutdownStatus(full), want)
		}
	}

	now := time.Unix(1_800_000_000, 0)
	at := now.Add(29*time.Minute + 30*time.Second)
	login := &logindpower.Fake{Props: map[string]any{"ScheduledShutdown": []any{"reboot", uint64(at.UnixMicro())}}}
	asUserWithLogind(t, login)
	var out bytes.Buffer
	shown, none := statusViaLogind(&out, now)
	if got := out.String(); !shown || none || got != "Shutdown (reboot) scheduled in "+formatHumanDuration(at.Sub(now))+".\n" {
		t.Errorf("one pending: shown=%v none=%v out=%q", shown, none, got)
	}
	if !reflect.DeepEqual(login.Calls, []string{"Get ScheduledShutdown"}) {
		t.Errorf("calls = %v; want the property read and nothing else", login.Calls)
	}

	out.Reset()
	asUserWithLogind(t, &logindpower.Fake{Props: map[string]any{"ScheduledShutdown": []any{"", uint64(0)}}})
	if shown, none := statusViaLogind(&out, now); shown || !none || out.Len() != 0 {
		t.Errorf("none pending: shown=%v none=%v out=%q; want the user's own slinit asked next", shown, none, out.String())
	}
	asUserWithLogind(t, nil)
	if shown, none := statusViaLogind(&out, now); shown || none {
		t.Errorf("no login manager: shown=%v none=%v", shown, none)
	}
	asUserWithLogind(t, &logindpower.Fake{Props: map[string]any{"ScheduledShutdown": 7}})
	if shown, none := statusViaLogind(&out, now); shown || none {
		t.Errorf("an answer that cannot be read: shown=%v none=%v; want the socket asked", shown, none)
	}
}
