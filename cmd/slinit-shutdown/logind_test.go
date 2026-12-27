package main

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// fakeLogind records the calls and answers each method with what the test
// set for it.
type fakeLogind struct {
	calls   []string
	answers map[string]error
	results map[string][]any
}

func (f *fakeLogind) Call(method string, args ...any) ([]any, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s%v", method, args))
	return f.results[method], f.answers[method]
}

// asUser makes the caller a user who is not root, with login as the login
// manager on the bus (nil: no bus).
func asUser(t *testing.T, login *fakeLogind) {
	t.Helper()
	oldUID, oldConnect := geteuid, connectLogind
	t.Cleanup(func() { geteuid, connectLogind = oldUID, oldConnect })
	geteuid = func() int { return 1000 }
	connectLogind = func() (logindCaller, func(), error) {
		if login == nil {
			return nil, nil, errors.New("no system bus")
		}
		return login, func() {}, nil
	}
}

func busError(name, text string) error {
	return dbus.Error{Name: name, Body: []any{text}}
}

func TestAUserAsksTheLoginManager(t *testing.T) {
	for _, tc := range []struct {
		st   service.ShutdownType
		want string
	}{
		{service.ShutdownReboot, "RebootWithFlags[0]"},
		{service.ShutdownPoweroff, "PowerOffWithFlags[0]"},
		{service.ShutdownHalt, "HaltWithFlags[0]"},
		{service.ShutdownKexec, "RebootWithFlags[2]"},
	} {
		login := &fakeLogind{}
		asUser(t, login)
		o := options{shutdownType: tc.st}
		if !asksLogind(o) {
			t.Errorf("%v: a user's request does not go to the login manager", tc.st)
			continue
		}
		handled, err := shutdownViaLogind(o, "")
		if !handled || err != nil || !reflect.DeepEqual(login.calls, []string{tc.want}) {
			t.Errorf("%v: handled=%v err=%v calls=%v; want %s alone", tc.st, handled, err, login.calls, tc.want)
		}
	}
}

// Root's request, the minimal and the direct shutdown, a socket passed by
// the caller, a warning only and a soft reboot go the way they went.
func TestWhoDoesNotAskTheLoginManager(t *testing.T) {
	asUser(t, &fakeLogind{})
	for name, o := range map[string]options{
		"-f":               {shutdownType: service.ShutdownReboot, forceMode: true},
		"--system":         {shutdownType: service.ShutdownReboot, sysShutdown: true},
		"--use-passed-cfd": {shutdownType: service.ShutdownReboot, useCFD: true},
		"shutdown -k":      {shutdownType: service.ShutdownPoweroff, warnOnly: true},
		"soft reboot":      {shutdownType: service.ShutdownSoftReboot},
	} {
		if asksLogind(o) {
			t.Errorf("%s asks the login manager", name)
		}
	}
	geteuid = func() int { return 0 }
	if asksLogind(options{shutdownType: service.ShutdownReboot}) {
		t.Error("root asks the login manager")
	}
}

// The login manager's no is the answer: slinit's socket, which the user
// cannot open, is not tried after it.
func TestALoginManagersRefusalIsFinal(t *testing.T) {
	for _, name := range []string{
		"org.freedesktop.DBus.Error.AccessDenied",
		"org.freedesktop.DBus.Error.InteractiveAuthorizationRequired",
		"org.freedesktop.login1.BlockedByInhibitorLock",
		"org.freedesktop.DBus.Error.NotSupported",
	} {
		login := &fakeLogind{answers: map[string]error{"RebootWithFlags": busError(name, "Permission denied")}}
		asUser(t, login)
		handled, err := shutdownViaLogind(options{shutdownType: service.ShutdownReboot}, "")
		if !handled || err == nil || err.Error() != "Permission denied" {
			t.Errorf("%s: handled=%v err=%v; want the refusal, in the login manager's words", name, handled, err)
		}
	}
}

// Without a bus, or without a login manager on it, the socket is tried as
// before.
func TestNoLoginManagerLeavesTheSocket(t *testing.T) {
	asUser(t, nil)
	if handled, err := shutdownViaLogind(options{shutdownType: service.ShutdownReboot}, ""); handled || err != nil {
		t.Errorf("no bus: handled=%v err=%v", handled, err)
	}
	for _, name := range []string{
		"org.freedesktop.DBus.Error.ServiceUnknown",
		"org.freedesktop.DBus.Error.NameHasNoOwner",
		"org.freedesktop.DBus.Error.Spawn.ServiceNotFound",
	} {
		asUser(t, &fakeLogind{answers: map[string]error{"PowerOffWithFlags": busError(name, "no such name")}})
		if handled, err := shutdownViaLogind(options{shutdownType: service.ShutdownPoweroff}, ""); handled || err != nil {
			t.Errorf("%s: handled=%v err=%v; want the socket to be tried", name, handled, err)
		}
	}
}

// A login manager from before the WithFlags calls takes the old one; a
// kexec has no old form that says so and stays refused.
func TestAnOlderLoginManager(t *testing.T) {
	unknown := busError("org.freedesktop.DBus.Error.UnknownMethod", "no such method")
	login := &fakeLogind{answers: map[string]error{"RebootWithFlags": unknown}}
	asUser(t, login)
	handled, err := shutdownViaLogind(options{shutdownType: service.ShutdownReboot}, "")
	if !handled || err != nil || !reflect.DeepEqual(login.calls, []string{"RebootWithFlags[0]", "Reboot[true]"}) {
		t.Errorf("handled=%v err=%v calls=%v", handled, err, login.calls)
	}
	login = &fakeLogind{answers: map[string]error{"RebootWithFlags": unknown}}
	asUser(t, login)
	handled, err = shutdownViaLogind(options{shutdownType: service.ShutdownKexec}, "")
	if !handled || err == nil || len(login.calls) != 1 {
		t.Errorf("kexec: handled=%v err=%v calls=%v; want a refusal and no plain Reboot", handled, err, login.calls)
	}
}

// The wall message goes ahead of the call; its refusal (it is root's to
// set) does not stop the shutdown.
func TestWallMessageGoesFirst(t *testing.T) {
	login := &fakeLogind{answers: map[string]error{
		"SetWallMessage": busError("org.freedesktop.DBus.Error.AccessDenied", "no"),
	}}
	asUser(t, login)
	handled, err := shutdownViaLogind(options{shutdownType: service.ShutdownPoweroff}, "back at noon")
	want := []string{"SetWallMessage[back at noon true]", "PowerOffWithFlags[0]"}
	if !handled || err != nil || !reflect.DeepEqual(login.calls, want) {
		t.Errorf("handled=%v err=%v calls=%v; want %v", handled, err, login.calls, want)
	}
	login = &fakeLogind{}
	asUser(t, login)
	_, _ = shutdownViaLogind(options{shutdownType: service.ShutdownPoweroff, noWall: true}, "")
	if want := []string{"SetWallMessage[ false]", "PowerOffWithFlags[0]"}; !reflect.DeepEqual(login.calls, want) {
		t.Errorf("--no-wall: calls=%v; want %v", login.calls, want)
	}
}

func TestScheduleAndCancelThroughTheLoginManager(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	login := &fakeLogind{}
	asUser(t, login)
	handled, err := scheduleViaLogind(options{shutdownType: service.ShutdownReboot}, 5*time.Minute, "", false, now)
	want := []string{fmt.Sprintf("ScheduleShutdown[reboot %d]", now.Add(5*time.Minute).UnixMicro())}
	if !handled || err != nil || !reflect.DeepEqual(login.calls, want) {
		t.Errorf("schedule: handled=%v err=%v calls=%v; want %v", handled, err, login.calls, want)
	}

	login = &fakeLogind{results: map[string][]any{"CancelScheduledShutdown": {true}}}
	asUser(t, login)
	handled, err = scheduleViaLogind(options{shutdownType: service.ShutdownPoweroff}, 0, "", true, now)
	if !handled || err != nil || !reflect.DeepEqual(login.calls, []string{"CancelScheduledShutdown[]"}) {
		t.Errorf("cancel: handled=%v err=%v calls=%v", handled, err, login.calls)
	}

	login = &fakeLogind{answers: map[string]error{
		"ScheduleShutdown": busError("org.freedesktop.DBus.Error.AccessDenied", "Access denied"),
	}}
	asUser(t, login)
	if handled, err := scheduleViaLogind(options{shutdownType: service.ShutdownReboot}, time.Minute, "", false, now); !handled || err == nil {
		t.Errorf("refused schedule: handled=%v err=%v; want the refusal", handled, err)
	}

	asUser(t, nil)
	if handled, err := scheduleViaLogind(options{shutdownType: service.ShutdownReboot}, time.Minute, "", false, now); handled || err != nil {
		t.Errorf("no bus: handled=%v err=%v", handled, err)
	}
}
