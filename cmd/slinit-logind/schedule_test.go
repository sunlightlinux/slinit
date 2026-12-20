package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

type nopSvcLogger struct{}

func (nopSvcLogger) ServiceStarted(string)        {}
func (nopSvcLogger) ServiceStopped(string)        {}
func (nopSvcLogger) ServiceFailed(string, bool)   {}
func (nopSvcLogger) Error(string, ...interface{}) {}
func (nopSvcLogger) Info(string, ...interface{})  {}

// fakeInit runs PID 1's real control server on a socket of the test's,
// so these calls are checked against the wire PID 1 speaks rather than
// against a copy of it. The returned func reports the shutdowns PID 1
// was asked to perform now.
func fakeInit(t *testing.T) (*control.Server, func() []service.ShutdownType) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "slinit.socket")
	srv := control.NewServer(service.NewServiceSet(nopSvcLogger{}), sock, logging.New(logging.LevelError))
	var mu sync.Mutex
	var now []service.ShutdownType
	srv.ShutdownFunc = func(st service.ShutdownType, _ uint8) {
		mu.Lock()
		now = append(now, st)
		mu.Unlock()
	}
	srv.WallFunc = func(_ service.ShutdownType, _ time.Duration, cancelled bool, message string) {
		if !cancelled {
			wallMu.Lock()
			lastWall = message
			wallMu.Unlock()
		}
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.CancelShutdown(); _ = srv.Stop() })
	prev := controlSocketPath
	controlSocketPath = sock
	t.Cleanup(func() { controlSocketPath = prev })
	return srv, func() []service.ShutdownType {
		mu.Lock()
		defer mu.Unlock()
		return append([]service.ShutdownType(nil), now...)
	}
}

var (
	wallMu   sync.Mutex
	lastWall string
)

func wallSent() string {
	wallMu.Lock()
	defer wallMu.Unlock()
	return lastWall
}

func usecIn(d time.Duration) uint64 { return uint64(time.Now().Add(d).UnixMicro()) }

// A shutdown scheduled on the bus is PID 1's, so `slinitctl shutdown
// --status` sees it, and ScheduledShutdown reports it back in systemd's
// names.
func TestScheduleShutdownGoesToInit(t *testing.T) {
	srv, _ := fakeInit(t)
	root := asRoot(t)
	m := &manager{inhibitors: newInhibitRegistry()}

	if err := m.ScheduleShutdown(root, dbus.Message{}, "reboot", usecIn(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	st, remaining, ok := srv.ScheduledShutdownInfo()
	if !ok || st != service.ShutdownReboot {
		t.Fatalf("PID 1 has %v/%v scheduled, want a reboot", st, ok)
	}
	if remaining < 9*time.Minute || remaining > 10*time.Minute {
		t.Errorf("PID 1's delay = %v, want about 10m", remaining)
	}

	got, ok := queryScheduled()
	if !ok || got.Type != "reboot" {
		t.Fatalf("ScheduledShutdown = %+v, %v", got, ok)
	}
	if want := usecIn(10 * time.Minute); got.USec > want+uint64(2*time.Second/time.Microsecond) ||
		got.USec+uint64(2*time.Minute/time.Microsecond) < want {
		t.Errorf("ScheduledShutdown.USec = %d, want about %d", got.USec, want)
	}
}

// Whoever scheduled it, the bus sees it: one scheduler, not two.
func TestScheduledShutdownReportsInitsSchedule(t *testing.T) {
	srv, _ := fakeInit(t)
	srv.ScheduleShutdown(service.ShutdownSoftReboot, time.Hour, "")
	got, ok := queryScheduled()
	if !ok || got.Type != "soft-reboot" {
		t.Errorf("ScheduledShutdown = %+v, %v; want PID 1's soft-reboot", got, ok)
	}
}

// Nothing scheduled, or no PID 1 to ask: the zero value systemd reports.
func TestScheduledShutdownEmpty(t *testing.T) {
	fakeInit(t)
	if got, ok := queryScheduled(); ok || got != (ScheduledShutdown{}) {
		t.Errorf("nothing scheduled: %+v, %v", got, ok)
	}
	controlSocketPath = filepath.Join(t.TempDir(), "absent")
	if got, ok := queryScheduled(); ok || got != (ScheduledShutdown{}) {
		t.Errorf("no PID 1: %+v, %v", got, ok)
	}
}

func TestCancelScheduledShutdown(t *testing.T) {
	srv, _ := fakeInit(t)
	root := asRoot(t)
	m := &manager{inhibitors: newInhibitRegistry()}

	if c, err := m.CancelScheduledShutdown(root, dbus.Message{}); err != nil || c {
		t.Errorf("cancel with nothing scheduled = %v, %v; want false, nil", c, err)
	}
	if err := m.ScheduleShutdown(root, dbus.Message{}, "poweroff", usecIn(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if c, err := m.CancelScheduledShutdown(root, dbus.Message{}); err != nil || !c {
		t.Errorf("cancel = %v, %v; want true, nil", c, err)
	}
	if _, _, ok := srv.ScheduledShutdownInfo(); ok {
		t.Error("PID 1 still has a shutdown scheduled after the cancel")
	}
}

// Scheduling and cancelling are decided as the shutdown itself is: a
// user with no session may do neither, and kexec and soft-reboot, which
// have no polkit action, are root's.
func TestScheduleShutdownAuthorization(t *testing.T) {
	srv, _ := fakeInit(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.user": 1000, ":1.root": 0})
	m := &manager{inhibitors: newInhibitRegistry()}

	for _, kind := range []string{"reboot", "kexec", "soft-reboot", "halt"} {
		if err := m.ScheduleShutdown(":1.user", dbus.Message{}, kind, usecIn(time.Hour)); err == nil {
			t.Errorf("uid 1000 with no session scheduled a %s", kind)
		}
	}
	if _, _, ok := srv.ScheduledShutdownInfo(); ok {
		t.Fatal("a refused call reached PID 1")
	}
	srv.ScheduleShutdown(service.ShutdownReboot, time.Hour, "")
	if _, err := m.CancelScheduledShutdown(":1.user", dbus.Message{}); err == nil {
		t.Error("uid 1000 with no session cancelled root's reboot")
	}
	if _, _, ok := srv.ScheduledShutdownInfo(); !ok {
		t.Error("the refused cancel cancelled it anyway")
	}
}

// A time already past is a shutdown now, and for poweroff, reboot and
// halt it is the announced one — PowerOff's path — not a bare PID 1
// request.
func TestScheduleShutdownInThePastIsNow(t *testing.T) {
	_, now := fakeInit(t)
	log := stubShutdown(t, 0)
	root := asRoot(t)
	m := &manager{inhibitors: newInhibitRegistry()}

	if err := m.ScheduleShutdown(root, dbus.Message{}, "poweroff", 1); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "slinit-shutdown -p", func() bool { return readArgs(log) != "" })
	if p, kind := m.preparingForShutdownNow(); !p || kind != "poweroff" {
		t.Errorf("not announced: preparing=%v type=%q", p, kind)
	}
	if got := now(); len(got) != 0 {
		t.Errorf("PID 1 was asked directly as well: %v", got)
	}
}

func TestScheduleShutdownRejectsTypes(t *testing.T) {
	fakeInit(t)
	root := asRoot(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	for kind, want := range map[string]string{
		"dry-reboot": "org.freedesktop.DBus.Error.NotSupported",
		"suspend":    "org.freedesktop.DBus.Error.InvalidArgs",
		"":           "org.freedesktop.DBus.Error.InvalidArgs",
	} {
		err := m.ScheduleShutdown(root, dbus.Message{}, kind, usecIn(time.Hour))
		if err == nil || err.Name != want {
			t.Errorf("type %q: %v, want %s", kind, err, want)
		}
	}
	// Past what PID 1's 32-bit seconds field can carry: refused, not
	// wrapped into a near shutdown.
	err := m.ScheduleShutdown(root, dbus.Message{}, "reboot", uint64(1)<<62)
	if err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Errorf("far future: %v", err)
	}
	// UINT64_MAX is systemd's "next maintenance window", a minute here:
	// accepted, not refused as far future.
	if err := m.ScheduleShutdown(root, dbus.Message{}, "reboot", ^uint64(0)); err != nil && err.Name == "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Errorf("UINT64_MAX refused: %v", err)
	}
}

// The wall message reaches PID 1 only while wall messages are enabled,
// and setting it is root's.
func TestSetWallMessage(t *testing.T) {
	fakeBus(t, map[dbus.Sender]uint32{":1.user": 1000, ":1.root": 0})
	m := &manager{inhibitors: newInhibitRegistry()}
	if err := m.SetWallMessage(":1.user", dbus.Message{}, "hi", true); err == nil {
		t.Error("uid 1000 set the wall message")
	}
	if err := m.SetWallMessage(":1.root", dbus.Message{}, "maintenance", true); err != nil {
		t.Fatal(err)
	}
	if m.wallMessage != "maintenance" || !m.enableWallMessages {
		t.Errorf("stored %q/%v", m.wallMessage, m.enableWallMessages)
	}
	long := make([]byte, 4097)
	if err := m.SetWallMessage(":1.root", dbus.Message{}, string(long), true); err == nil {
		t.Error("a 4097-byte message was accepted")
	}
}

// The message rides along to PID 1's broadcast while wall messages are
// enabled, and not otherwise.
func TestScheduleShutdownPassesWallMessage(t *testing.T) {
	fakeInit(t)
	root := asRoot(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	m.wallMessage = "disk swap"
	if err := m.ScheduleShutdown(root, dbus.Message{}, "reboot", usecIn(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := wallSent(); got != "" {
		t.Errorf("disabled wall messages, PID 1 got %q", got)
	}
	m.enableWallMessages = true
	if err := m.ScheduleShutdown(root, dbus.Message{}, "reboot", usecIn(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := wallSent(); got != "disk swap" {
		t.Errorf("PID 1 got %q, want the wall message", got)
	}
}

// ScheduledShutdown is the time asked for, not what PID 1's whole seconds
// come to, and PID 1 is not asked for an earlier one.
func TestScheduledShutdownIsTheTimeAskedFor(t *testing.T) {
	fakeInit(t)
	root := asRoot(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(m.cancelScheduledPrepare)
	want := usecIn(time.Hour + 300*time.Millisecond)
	if err := m.ScheduleShutdown(root, dbus.Message{}, "reboot", want); err != nil {
		t.Fatal(err)
	}
	if got := m.scheduledShutdown(); got != (ScheduledShutdown{"reboot", want}) {
		t.Errorf("ScheduledShutdown = %v, want reboot at %d", got, want)
	}
	if got, _ := queryScheduled(); got.USec+1e6 < want {
		t.Errorf("PID 1 has %d us less than asked for", want-got.USec)
	}
}
