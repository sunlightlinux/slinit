package logindpower

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func use(t *testing.T, login *Fake) {
	t.Helper()
	t.Cleanup(Use(login))
}

func busError(name, text string) error {
	return dbus.Error{Name: name, Body: []any{text}}
}

func TestEachTypeHasItsCall(t *testing.T) {
	for _, tc := range []struct {
		st   service.ShutdownType
		want string
	}{
		{service.ShutdownReboot, "RebootWithFlags[0]"},
		{service.ShutdownPoweroff, "PowerOffWithFlags[0]"},
		{service.ShutdownHalt, "HaltWithFlags[0]"},
		{service.ShutdownKexec, "RebootWithFlags[2]"},
	} {
		login := &Fake{}
		use(t, login)
		if !Handles(tc.st) {
			t.Errorf("%v: not handled", tc.st)
			continue
		}
		handled, err := Now(tc.st, "", false)
		if !handled || err != nil || !reflect.DeepEqual(login.Calls, []string{tc.want}) {
			t.Errorf("%v: handled=%v err=%v calls=%v; want %s alone", tc.st, handled, err, login.Calls, tc.want)
		}
	}
	if Handles(service.ShutdownSoftReboot) {
		t.Error("a soft reboot is not the login manager's")
	}
}

// The login manager's no is the answer, in its words.
func TestARefusalIsFinal(t *testing.T) {
	for _, name := range []string{
		"org.freedesktop.DBus.Error.AccessDenied",
		"org.freedesktop.DBus.Error.InteractiveAuthorizationRequired",
		"org.freedesktop.login1.BlockedByInhibitorLock",
		"org.freedesktop.DBus.Error.NotSupported",
	} {
		use(t, &Fake{Answers: map[string]error{"RebootWithFlags": busError(name, "Permission denied")}})
		handled, err := Now(service.ShutdownReboot, "", false)
		if !handled || err == nil || err.Error() != "Permission denied" {
			t.Errorf("%s: handled=%v err=%v; want the refusal, in the login manager's words", name, handled, err)
		}
	}
}

// Without a bus, or without a login manager on it, the caller goes on.
func TestNoLoginManager(t *testing.T) {
	use(t, nil)
	if handled, err := Now(service.ShutdownReboot, "", false); handled || err != nil {
		t.Errorf("no bus: handled=%v err=%v", handled, err)
	}
	if handled, err := Schedule(service.ShutdownReboot, time.Now(), "", false); handled || err != nil {
		t.Errorf("no bus, schedule: handled=%v err=%v", handled, err)
	}
	if handled, _, err := Cancel(); handled || err != nil {
		t.Errorf("no bus, cancel: handled=%v err=%v", handled, err)
	}
	for _, name := range []string{
		"org.freedesktop.DBus.Error.ServiceUnknown",
		"org.freedesktop.DBus.Error.NameHasNoOwner",
		"org.freedesktop.DBus.Error.Spawn.ServiceNotFound",
	} {
		use(t, &Fake{Answers: map[string]error{"PowerOffWithFlags": busError(name, "no such name")}})
		if handled, err := Now(service.ShutdownPoweroff, "", false); handled || err != nil {
			t.Errorf("%s: handled=%v err=%v; want the caller to go on", name, handled, err)
		}
	}
}

// A login manager from before the WithFlags calls takes the old one; a
// kexec has no old form that says so and stays refused.
func TestAnOlderLoginManager(t *testing.T) {
	unknown := busError("org.freedesktop.DBus.Error.UnknownMethod", "no such method")
	login := &Fake{Answers: map[string]error{"RebootWithFlags": unknown}}
	use(t, login)
	handled, err := Now(service.ShutdownReboot, "", false)
	if !handled || err != nil || !reflect.DeepEqual(login.Calls, []string{"RebootWithFlags[0]", "Reboot[true]"}) {
		t.Errorf("handled=%v err=%v calls=%v", handled, err, login.Calls)
	}
	login = &Fake{Answers: map[string]error{"RebootWithFlags": unknown}}
	use(t, login)
	handled, err = Now(service.ShutdownKexec, "", false)
	if !handled || err == nil || len(login.Calls) != 1 {
		t.Errorf("kexec: handled=%v err=%v calls=%v; want a refusal and no plain Reboot", handled, err, login.Calls)
	}
}

// The wall message goes ahead of the call; its refusal (it is root's to
// set) does not stop the shutdown.
func TestWallMessageGoesFirst(t *testing.T) {
	login := &Fake{Answers: map[string]error{
		"SetWallMessage": busError("org.freedesktop.DBus.Error.AccessDenied", "no"),
	}}
	use(t, login)
	handled, err := Now(service.ShutdownPoweroff, "back at noon", false)
	want := []string{"SetWallMessage[back at noon true]", "PowerOffWithFlags[0]"}
	if !handled || err != nil || !reflect.DeepEqual(login.Calls, want) {
		t.Errorf("handled=%v err=%v calls=%v; want %v", handled, err, login.Calls, want)
	}
	login = &Fake{}
	use(t, login)
	_, _ = Now(service.ShutdownPoweroff, "", true)
	if want := []string{"SetWallMessage[ false]", "PowerOffWithFlags[0]"}; !reflect.DeepEqual(login.Calls, want) {
		t.Errorf("no wall: calls=%v; want %v", login.Calls, want)
	}
}

func TestScheduleAndCancel(t *testing.T) {
	at := time.Unix(1_800_000_300, 0)
	login := &Fake{}
	use(t, login)
	handled, err := Schedule(service.ShutdownReboot, at, "", false)
	want := []string{fmt.Sprintf("ScheduleShutdown[reboot %d]", at.UnixMicro())}
	if !handled || err != nil || !reflect.DeepEqual(login.Calls, want) {
		t.Errorf("schedule: handled=%v err=%v calls=%v; want %v", handled, err, login.Calls, want)
	}
	for _, was := range []bool{true, false} {
		login = &Fake{Results: map[string][]any{"CancelScheduledShutdown": {was}}}
		use(t, login)
		handled, got, err := Cancel()
		if !handled || err != nil || got != was || !reflect.DeepEqual(login.Calls, []string{"CancelScheduledShutdown[]"}) {
			t.Errorf("cancel (one pending: %v): handled=%v was=%v err=%v calls=%v", was, handled, got, err, login.Calls)
		}
	}
	use(t, &Fake{Answers: map[string]error{
		"ScheduleShutdown": busError("org.freedesktop.DBus.Error.AccessDenied", "Access denied"),
	}})
	if handled, err := Schedule(service.ShutdownReboot, at, "", false); !handled || err == nil {
		t.Errorf("refused schedule: handled=%v err=%v; want the refusal", handled, err)
	}
}

func TestScheduledReadsTheProperty(t *testing.T) {
	at := time.Unix(1_800_000_300, 0)
	use(t, &Fake{Props: map[string]any{"ScheduledShutdown": []any{"reboot", uint64(at.UnixMicro())}}})
	handled, pending, word, got, err := Scheduled()
	if !handled || !pending || err != nil || word != "reboot" || !got.Equal(at) {
		t.Errorf("one pending: handled=%v pending=%v word=%q at=%v err=%v", handled, pending, word, got, err)
	}
	use(t, &Fake{Props: map[string]any{"ScheduledShutdown": []any{"", uint64(0)}}})
	if handled, pending, _, _, err := Scheduled(); !handled || pending || err != nil {
		t.Errorf("none pending: handled=%v pending=%v err=%v", handled, pending, err)
	}
	use(t, nil)
	if handled, pending, _, _, err := Scheduled(); handled || pending || err != nil {
		t.Errorf("no bus: handled=%v pending=%v err=%v", handled, pending, err)
	}
	use(t, &Fake{PropErr: busError("org.freedesktop.DBus.Error.ServiceUnknown", "no such name")})
	if handled, _, _, _, err := Scheduled(); handled || err != nil {
		t.Errorf("no login manager: handled=%v err=%v", handled, err)
	}
	use(t, &Fake{Props: map[string]any{"ScheduledShutdown": "nonsense"}})
	if handled, pending, _, _, err := Scheduled(); !handled || pending || err == nil {
		t.Errorf("a value of another shape: handled=%v pending=%v err=%v; want an error", handled, pending, err)
	}
}
