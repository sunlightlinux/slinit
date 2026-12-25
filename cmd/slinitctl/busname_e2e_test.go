package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// TestBusNameReadiness starts services with a bus-name, and a Type=dbus
// unit loaded as it is, under a live slinit -u: each is STARTING until its
// name has an owner on its bus, and fails at the start-timeout without one.
func TestBusNameReadiness(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e test skipped under -short")
	}
	if err := exec.Command("unshare", "-Upfm", "--map-current-user", "--mount-proc", "true").Run(); err != nil {
		t.Skipf("unshare -Upfm not permitted here: %v", err)
	}
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("no dbus-daemon")
	}
	bin, dir := t.TempDir(), t.TempDir()
	for _, pkg := range []string{"../slinit", "."} {
		name := filepath.Base(pkg)
		if pkg == "." {
			name = "slinitctl"
		}
		if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, name), pkg).CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, out)
		}
	}
	rt := filepath.Join(dir, "rt")
	files := map[string]string{
		"sd/boot":   "type = internal\n",
		"sd/sess":   "type = process\ncommand = /bin/sleep 1000\nbus-name = org.example.Sess\nbus-name-scope = session\n",
		"sd/sys":    "type = process\ncommand = /bin/sleep 1000\nbus-name = org.example.Sys\n",
		"sd/after":  "type = process\ncommand = /bin/sleep 1000\ndepends-on: sess\n",
		"sd/never":  "type = process\ncommand = /bin/sleep 1000\nbus-name = org.example.Never\nstart-timeout = 2\nrestart = no\n",
		"sd/driver": "type = process\ncommand = /bin/sleep 1000\nbus-name = org.freedesktop.DBus\nbus-name-scope = session\n",
		// The host's environment.d (/etc/environment on Ubuntu) may name its
		// own session bus.
		"cfg/environment.d/zzz.conf":    "XDG_RUNTIME_DIR=" + rt + "\nDBUS_SESSION_BUS_ADDRESS=unix:path=" + filepath.Join(rt, "bus") + "\n",
		"cfg/systemd/user/unit.service": "[Service]\nBusName=org.example.Unit\nExecStart=/bin/sleep 1000\n",
	}
	for f, body := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "B=" + bin, "D=" + dir,
		"XDG_RUNTIME_DIR=" + rt, "XDG_CONFIG_HOME=" + filepath.Join(dir, "cfg"),
		"DBUS_SYSTEM_BUS_ADDRESS=unix:path=" + filepath.Join(rt, "sysbus"),
		"SLINIT_SOCKET_PATH=" + filepath.Join(dir, "sock")}

	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	daemon := exec.CommandContext(ctx, "unshare", "-Upfm", "--map-current-user", "--mount-proc", "--kill-child", "sh", "-c",
		`"$B/slinit" -u -d "$D/sd" -p "$D/sock" -B --log-file "$D/log" -F 3 & wait`)
	daemon.Env = env
	daemon.ExtraFiles = []*os.File{wr}
	if err := daemon.Start(); err != nil {
		cancel()
		t.Fatalf("start slinit: %v", err)
	}
	wr.Close()
	t.Cleanup(func() { cancel(); daemon.Wait() })
	logText := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "log"))
		return string(b)
	}
	rd.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := rd.Read(make([]byte, 256)); err != nil {
		t.Fatalf("slinit not ready: %v\n%s", err, logText())
	}
	ctl := func(args ...string) string {
		cmd := exec.Command(filepath.Join(bin, "slinitctl"), args...)
		cmd.Env = env
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	state := func(name, want string, d time.Duration) {
		t.Helper()
		var out string
		for end := time.Now().Add(d); ; time.Sleep(50 * time.Millisecond) {
			if out = ctl("is-started", name); strings.Contains(out, want) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %q, want %s\n%s", name, out, want, logText())
			}
		}
	}

	for _, n := range []string{"after", "sys", "never", "driver", "unit"} {
		if out := ctl("--no-wait", "start", n); strings.Contains(out, "rror") {
			t.Fatalf("start %s: %s", n, out)
		}
	}
	if out := ctl("show", "sess"); !strings.Contains(out, "ExecReadyCheck="+filepath.Join(bin, "slinitctl")+" --user wait-bus-name org.example.Sess\n") {
		t.Errorf("the ready check of sess is not slinitctl's:\n%s", out)
	}
	// No bus at all: they wait, and never's time runs out.
	state("never", "STOPPED", 20*time.Second)
	if !strings.Contains(logText(), "start timeout exceeded waiting for the D-Bus name org.example.Never on the system bus") {
		t.Errorf("the log does not say what never waited for:\n%s", logText())
	}
	for _, n := range []string{"sess", "sys", "driver", "unit"} {
		state(n, "STARTING", 0)
	}

	sess, sys := filepath.Join(rt, "bus"), filepath.Join(rt, "sysbus")
	dbustest.BusAt(t, sess)
	dbustest.BusAt(t, sys)
	// The bus itself has its own name from the start.
	state("driver", "STARTED", 20*time.Second)
	sessConn, sysConn := busClient(t, "unix:path="+sess), busClient(t, "unix:path="+sys)
	own(t, sessConn, "org.example.Sys") // the other bus
	time.Sleep(300 * time.Millisecond)
	for _, n := range []string{"sess", "sys", "unit"} {
		state(n, "STARTING", 0)
	}
	own(t, sysConn, "org.example.Sys")
	own(t, sessConn, "org.example.Unit")
	own(t, sessConn, "org.example.Sess")
	for _, n := range []string{"sys", "unit", "sess", "after"} {
		state(n, "STARTED", 20*time.Second)
	}
}
