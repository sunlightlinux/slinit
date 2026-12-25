package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

const waitedName = "org.example.Waited"

// startWait runs waitBusName until the test ends.
func startWait(t *testing.T, addr string) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		done <- waitBusName(ctx, addr, waitedName)
	}()
	t.Cleanup(func() { cancel(); <-ended })
	return done
}

func stillWaits(t *testing.T, done <-chan error, why string) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the wait ended (%v) %s", err, why)
	case <-time.After(300 * time.Millisecond):
	}
}

func waitEnds(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting although the name has an owner")
	}
}

func busClient(t *testing.T, addr string) *dbus.Conn {
	t.Helper()
	c, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func own(t *testing.T, c *dbus.Conn, name string) {
	t.Helper()
	if r, err := c.RequestName(name, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("RequestName %s: %v, %v", name, r, err)
	}
}

func TestWaitBusNameOwnedAlready(t *testing.T) {
	addr := dbustest.PrivateBus(t)
	own(t, busClient(t, addr), waitedName)
	waitEnds(t, startWait(t, addr))
}

// Neither another name nor a signal that some other client made up ends the
// wait, the name's owner does.
func TestWaitBusNameOwnedLater(t *testing.T) {
	addr := dbustest.PrivateBus(t)
	c := busClient(t, addr)
	done := startWait(t, addr)
	stillWaits(t, done, "with no owner of the name")
	own(t, c, waitedName+"2")
	own(t, c, "org.example.Other")
	stillWaits(t, done, "for the owner of another name")

	var names []string
	if err := c.BusObject().Call("org.freedesktop.DBus.ListNames", 0).Store(&names); err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, n := range names {
		if !strings.HasPrefix(n, ":") || n == c.Names()[0] {
			continue
		}
		msg := &dbus.Message{
			Type: dbus.TypeSignal,
			Headers: map[dbus.HeaderField]dbus.Variant{
				dbus.FieldDestination: dbus.MakeVariant(n),
				dbus.FieldPath:        dbus.MakeVariant(busDriverPath),
				dbus.FieldInterface:   dbus.MakeVariant(busDriver),
				dbus.FieldMember:      dbus.MakeVariant("NameOwnerChanged"),
				dbus.FieldSignature:   dbus.MakeVariant(dbus.SignatureOf("", "", "")),
			},
			Body: []any{waitedName, "", ":1.99"},
		}
		if call := c.Send(msg, nil); call.Err != nil {
			t.Fatal(call.Err)
		}
		sent++
	}
	if sent != 1 {
		t.Fatalf("sent the signal to %d connections, want the waiting one", sent)
	}
	stillWaits(t, done, "for a signal the bus did not send")

	own(t, c, waitedName)
	waitEnds(t, done)
}

// The bus comes after the wait began, in a directory that is not there yet
// either.
func TestWaitBusNameBusComesLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "bus")
	addr := "unix:path=" + path
	done := startWait(t, addr)
	stillWaits(t, done, "without a bus")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	dbustest.BusAt(t, path)
	own(t, busClient(t, addr), waitedName)
	waitEnds(t, done)
}

// The bus dies during the wait and leaves its socket; the name appears on
// the one that follows.
func TestWaitBusNameBusRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bus")
	addr := "unix:path=" + path
	stop := dbustest.BusAt(t, path)
	done := startWait(t, addr)
	stillWaits(t, done, "with no owner of the name")
	stop()
	stillWaits(t, done, "when the bus went away")
	os.Remove(path)
	dbustest.BusAt(t, path)
	own(t, busClient(t, addr), waitedName)
	waitEnds(t, done)
}

// A bus that takes the connection and never answers is left and tried again.
func TestWaitBusNameSilentBus(t *testing.T) {
	old := busSetupTimeout
	busSetupTimeout = 200 * time.Millisecond
	path := filepath.Join(t.TempDir(), "bus")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Cleanup(func() { busSetupTimeout = old })
	startWait(t, "unix:path="+path)
	l.(*net.UnixListener).SetDeadline(time.Now().Add(20 * time.Second))
	for i := range 2 {
		c, err := l.Accept()
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		defer c.Close()
	}
}

// Waiting for a bus that is not there is not a busy loop.
func TestWaitBusNameTriesFew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bus")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	startWait(t, "unix:path="+path)
	l.(*net.UnixListener).SetDeadline(time.Now().Add(2 * time.Second))
	n := 0
	for {
		c, err := l.Accept()
		if err != nil {
			break
		}
		c.Close()
		n++
	}
	if n < 2 || n > 12 {
		t.Errorf("%d connections in 2 s, want a few", n)
	}
}

func TestWaitBusNameTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := waitBusName(ctx, "unix:path="+filepath.Join(t.TempDir(), "bus"), waitedName)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("%v, want the deadline and why there was no bus", err)
	}
}

func TestBusAddress(t *testing.T) {
	const system = "unix:path=/run/dbus/system_bus_socket;unix:path=/var/run/dbus/system_bus_socket"
	for _, tc := range []struct {
		user bool
		env  map[string]string
		want string
	}{
		{false, map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/s"}, system},
		{false, map[string]string{"DBUS_SYSTEM_BUS_ADDRESS": "unix:path=/x"}, "unix:path=/x"},
		{true, map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/s", "XDG_RUNTIME_DIR": "/r"}, "unix:path=/s"},
		{true, map[string]string{"DBUS_SESSION_BUS_ADDRESS": "autolaunch:", "XDG_RUNTIME_DIR": "/r"}, "unix:path=/r/bus"},
		{true, map[string]string{"XDG_RUNTIME_DIR": "/r;a"}, "unix:path=/r%3ba/bus"},
		{true, nil, "unix:path=/run/user/7/bus"},
	} {
		got := busAddress(tc.user, func(k string) string { return tc.env[k] }, 7)
		if got != tc.want {
			t.Errorf("user=%v %v: %s, want %s", tc.user, tc.env, got, tc.want)
		}
	}
	if p := busSocketPaths("unix:guid=1,path=/r%3ba/bus;tcp:host=h;unix:abstract=/a"); len(p) != 1 || p[0] != "/r;a/bus" {
		t.Errorf("socket paths %q", p)
	}
	if err := checkBusAddress("launchd:env=X"); err == nil {
		t.Error("an address of no known transport was accepted")
	}
}

// The command itself: which bus --user and --system pick, and the exit
// status.
func TestWaitBusNameCommand(t *testing.T) {
	if testing.Short() {
		t.Skip("builds slinitctl")
	}
	bin := filepath.Join(t.TempDir(), "slinitctl")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	rt := t.TempDir()
	path := filepath.Join(rt, "bus")
	dbustest.BusAt(t, path)
	own(t, busClient(t, "unix:path="+path), waitedName)
	none := filepath.Join(t.TempDir(), "none")
	run := func(env []string, args ...string) (int, string) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + rt}, env...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.Run()
		return cmd.ProcessState.ExitCode(), stderr.String()
	}
	user := []string{"XDG_RUNTIME_DIR=" + rt, "DBUS_SYSTEM_BUS_ADDRESS=unix:path=" + none}
	system := []string{"XDG_RUNTIME_DIR=" + none, "DBUS_SYSTEM_BUS_ADDRESS=unix:path=" + path}
	for _, tc := range []struct {
		env    []string
		args   []string
		rc     int
		stderr string
	}{
		{user, []string{"--user", "-w", "10", "wait-bus-name", waitedName}, 0, ""},
		{user, []string{"--system", "-w", "1", "wait-bus-name", waitedName}, 1, "no owner on the system bus"},
		{system, []string{"--system", "-w", "10", "wait-bus-name", waitedName}, 0, ""},
		{system, []string{"--user", "-w", "1", "wait-bus-name", waitedName}, 1, "no owner on the session bus"},
		{user, []string{"--user", "wait-bus-name", ":1.5"}, 2, "invalid D-Bus name"},
		{user, []string{"--user", "wait-bus-name", "org.example.a b"}, 2, "invalid D-Bus name"},
		{user, []string{"--user", "wait-bus-name"}, 2, "Usage"},
	} {
		if rc, errOut := run(tc.env, tc.args...); rc != tc.rc || !strings.Contains(errOut, tc.stderr) || (tc.stderr == "") != (errOut == "") {
			t.Errorf("%v: exit %d, %q; want %d, %q", tc.args, rc, errOut, tc.rc, tc.stderr)
		}
	}
}
