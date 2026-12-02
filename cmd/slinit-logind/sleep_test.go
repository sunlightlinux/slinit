package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// stubSlinitctl installs a fake control CLI that records its arguments,
// so the handshake can be driven without suspending the test machine.
func stubSlinitctl(t *testing.T, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "slinitctl")
	log := filepath.Join(dir, "args")
	body := "#!/bin/sh\necho \"$@\" >> " + log + "\nexit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(bin, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	prev := slinitctlSuspendPath
	slinitctlSuspendPath = bin
	t.Cleanup(func() { slinitctlSuspendPath = prev })
	return log
}

// A block lock on sleep must refuse the operation outright, and must
// refuse it *before* anything is asked to suspend.
func TestSleepRefusedByBlockInhibitor(t *testing.T) {
	log := stubSlinitctl(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	client := addDirect(t, m.inhibitors, "sleep", "block")
	defer client.Close()

	err := m.sleep(sleepVerb{method: "Suspend", state: "mem"})
	if err == nil {
		t.Fatal("expected a block lock to refuse the suspend")
	}
	if !strings.Contains(err.Error(), "inhibited") {
		t.Errorf("error should say it was inhibited, got %q", err.Error())
	}
	// The holder has to be named, or an operator cannot find what to
	// close.
	if !strings.Contains(err.Error(), "test") || !strings.Contains(err.Error(), "4242") {
		t.Errorf("error should name the holder and its pid, got %q", err.Error())
	}
	if _, statErr := os.Stat(log); statErr == nil {
		t.Error("nothing should have been asked to suspend")
	}
}

// With nothing held, the handshake asks PID 1 through the control CLI
// and passes the kernel state for the operation.
func TestSleepRoutesThroughInit(t *testing.T) {
	log := stubSlinitctl(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}

	for _, tc := range []struct{ verb, state string }{
		{"Suspend", "mem"},
		{"Hibernate", "disk"},
	} {
		if err := m.sleep(sleepVerb{method: tc.verb, state: tc.state}); err != nil {
			t.Fatalf("%s: %v", tc.verb, err)
		}
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("the control CLI was never invoked: %v", err)
	}
	// Exactly these lines. Without --no-coordination, slinitctl hands
	// the sleep back to this daemon's own Suspend method, which calls
	// slinitctl again: on sl-demo1 a Plasma suspend recursed every five
	// seconds, re-announcing PrepareForSleep each time, so the screen
	// locker reset under the user's typing ("conversation failed").
	want := "--system suspend --no-coordination mem\n--system suspend --no-coordination disk\n"
	if got := string(data); got != want {
		t.Errorf("invocations:\n%s\nwant:\n%s", got, want)
	}
}

// A failure from PID 1 has to surface as a D-Bus error rather than a
// silent success — the shape of bug that made XFCE's Restart button log
// the user out without rebooting.
func TestSleepReportsInitFailure(t *testing.T) {
	stubSlinitctl(t, 3)
	m := &manager{inhibitors: newInhibitRegistry()}

	err := m.sleep(sleepVerb{method: "Suspend", state: "mem"})
	if err == nil {
		t.Fatal("a failing control CLI must produce an error")
	}
	if !strings.Contains(err.Error(), "suspend") {
		t.Errorf("error should name the failed operation, got %q", err.Error())
	}
}

// PreparingForSleep has to be true across the operation and false after,
// since that is what loginctl reads and what a client polls.
func TestPreparingForSleepTracksTheHandshake(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "slinitctl")
	// A stub that takes its time, so the flag can be sampled while the
	// sleep is in flight.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 0.2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	prev := slinitctlSuspendPath
	slinitctlSuspendPath = bin
	t.Cleanup(func() { slinitctlSuspendPath = prev })

	m := &manager{inhibitors: newInhibitRegistry()}
	if m.preparingForSleepNow() {
		t.Fatal("should not be preparing before the call")
	}

	done := make(chan struct{})
	go func() {
		_ = m.sleep(sleepVerb{method: "Suspend", state: "mem"})
		close(done)
	}()

	// Sample mid-flight: the stub sleeps 200ms, so this lands inside.
	time.Sleep(80 * time.Millisecond)
	if !m.preparingForSleepNow() {
		t.Error("PreparingForSleep should be true while the sleep is in flight")
	}

	<-done
	if m.preparingForSleepNow() {
		t.Error("PreparingForSleep should be false once the sleep returned")
	}
}

// The flag must also clear when the operation failed, or a locker is
// left believing a sleep is still pending.
func TestPreparingForSleepClearsOnFailure(t *testing.T) {
	stubSlinitctl(t, 1)
	m := &manager{inhibitors: newInhibitRegistry()}

	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err == nil {
		t.Fatal("expected failure from the stub")
	}
	if m.preparingForSleepNow() {
		t.Error("PreparingForSleep stuck true after a failed sleep")
	}
}

// A second sleep asked for while one is in flight used to run too: two
// suspends reached PID 1, and the first one's PrepareForSleep(false) was
// announced while the second was still under way. systemd refuses it
// with OperationInProgress.
func TestOverlappingSleepRefused(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "slinitctl")
	log := filepath.Join(dir, "args")
	release := filepath.Join(dir, "release")
	body := "#!/bin/sh\necho \"$@\" >> " + log + "\nwhile [ ! -e " + release + " ]; do sleep 0.01; done\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := slinitctlSuspendPath
	slinitctlSuspendPath = bin
	t.Cleanup(func() { slinitctlSuspendPath = prev })

	m := &manager{inhibitors: newInhibitRegistry()}
	first := make(chan *dbus.Error, 1)
	go func() { first <- m.sleep(sleepVerb{method: "Suspend", state: "mem"}) }()
	waitUntil(t, 5*time.Second, "the first suspend to reach PID 1", func() bool {
		b, _ := os.ReadFile(log)
		return len(b) > 0
	})

	second := make(chan *dbus.Error, 1)
	go func() { second <- m.sleep(sleepVerb{method: "Hibernate", state: "disk"}) }()
	// Refused at once; a second sleep that runs blocks in the stub, so
	// give it a moment to get there before sampling.
	time.Sleep(200 * time.Millisecond)
	preparing := m.preparingForSleepNow()
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatalf("first sleep: %v", err)
	}
	err := <-second

	b, _ := os.ReadFile(log)
	if n := strings.Count(string(b), "\n"); n != 1 {
		t.Errorf("%d sleeps reached PID 1 for overlapping requests: %q", n, b)
	}
	if !preparing {
		t.Error("PreparingForSleep went false while the first sleep was still in flight")
	}
	if err == nil || err.Name != "org.freedesktop.login1.OperationInProgress" {
		t.Errorf("second sleep returned %v, want org.freedesktop.login1.OperationInProgress", err)
	}
}

// InhibitDelayMaxSec was parsed and reported as InhibitDelayMaxUSec, but
// a sleep always waited the built-in 5 s for a delay lock that was not
// released.
func TestSleepHonoursInhibitDelayMaxSec(t *testing.T) {
	stubSlinitctl(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	m.buttons = defaultButtonConfig()
	m.buttons.PowerKey = actionIgnore
	m.buttons.InhibitDelayMax = 200 * time.Millisecond

	client := addDirect(t, m.inhibitors, "sleep", "delay")
	defer client.Close()
	start := time.Now()
	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("InhibitDelayMaxSec=0.2 but the sleep waited %s for a held delay lock", took)
	}
}

// SendPrepareForSleep is root's alone, as elogind's (no
// SD_BUS_VTABLE_UNPRIVILEGED); it emits the signal and nothing else:
// the property stays the daemon's own sleeps', and nothing sleeps.
func TestSendPrepareForSleep(t *testing.T) {
	m := usersBus(t)
	log := stubSlinitctl(t, 0)
	s := &sink{}
	e, _ := quietEmitter(t, s.send, 8)
	m.emitOnce.Do(func() { m.emitter = e })

	for _, who := range []dbus.Sender{alice, bob, ghost} {
		if err := m.SendPrepareForSleep(who, true); !denied(err) {
			t.Errorf("%s: %v, want AccessDenied", who, err)
		}
	}
	if got := s.sent(); len(got) != 0 {
		t.Fatalf("a refused caller got %q onto the bus", got)
	}
	if err := m.SendPrepareForSleep(root, true); err != nil {
		t.Fatal(err)
	}
	if err := m.SendPrepareForSleep(root, false); err != nil {
		t.Fatal(err)
	}
	want := []string{
		objPath + " " + iface + ".PrepareForSleep [true]",
		objPath + " " + iface + ".PrepareForSleep [false]",
	}
	if got := s.sent(); !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
	if m.preparingForSleepNow() || readArgs(log) != "" {
		t.Error("SendPrepareForSleep changed PreparingForSleep or slept")
	}
}
