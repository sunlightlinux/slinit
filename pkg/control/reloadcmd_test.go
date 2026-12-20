package control

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// slinitctl reload-signal runs a reload-command with $MAINPID set, waits
// for it, reports its failure, refuses a service that is not running,
// and sends a reload-signal set as well after the command succeeded.
func TestReloadCommand(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	dir := t.TempDir()
	out := filepath.Join(dir, "mainpid")
	hup := filepath.Join(dir, "hup")

	svc := service.NewProcessService(ss, "rc")
	ready := filepath.Join(dir, "ready")
	svc.SetCommand([]string{"/bin/sh", "-c", "trap 'echo x >> " + hup + "' HUP; trap 'echo u >> " + hup + "' USR1; " +
		"echo > " + ready + "; while :; do sleep 0.05; done"})
	svc.SetReloadCommand([]string{"/bin/sh", "-c", "echo $MAINPID > " + out + "; exit ${RC_EXIT:-0}"})
	ss.AddService(svc)
	conn := connectTest(t, sockPath)
	defer conn.Close()
	handle := loadHandle(t, conn, "rc")
	reload := func() (uint8, string) {
		t.Helper()
		if err := WritePacket(conn, CmdReloadSignal, EncodeHandle(handle)); err != nil {
			t.Fatal(err)
		}
		r, b := readReply(t, conn)
		return r, string(b)
	}

	if r, _ := reload(); r != RplySignalNoPID {
		t.Errorf("a stopped service: reply %d, want SignalNoPID", r)
	}
	ss.StartService(svc)
	defer ss.StopService(svc)
	waitFile(t, ready, "\n") // the traps are set

	if r, b := reload(); r != RplyACK {
		t.Fatalf("reply %d %q, want ACK", r, b)
	}
	b, _ := os.ReadFile(out)
	if got := strings.TrimSpace(string(b)); got != strconv.Itoa(svc.PID()) {
		t.Errorf("$MAINPID = %q, want %d", got, svc.PID())
	}

	// A signal set as well follows the command.
	ss.WithGraphLock(func() { svc.Record().SetReloadSignal(1) }) // SIGHUP
	if r, b := reload(); r != RplyACK {
		t.Fatalf("with a signal: reply %d %q", r, b)
	}
	waitFile(t, hup, "x\n")

	// A failing command fails the reload, and sends no signal.
	ss.WithGraphLock(func() {
		svc.SetReloadCommand([]string{"/bin/sh", "-c", "exit 3"})
	})
	if r, b := reload(); r != RplySignalErr || !strings.Contains(b, "exited 3") {
		t.Errorf("a failing command: reply %d %q, want SignalErr naming exit 3", r, b)
	}
	// A shell runs its traps in the order of the signals' numbers: by the
	// USR1's, that of a HUP sent before has run.
	if _, err := ss.SignalService(svc, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	if h := waitFile(t, hup, "u\n"); h != "x\nu\n" {
		t.Errorf("the service got %q, want one HUP, none after the failed reload-command, and the USR1", h)
	}
}

// waitFile returns what path holds once that includes want.
func waitFile(t *testing.T, path, want string) string {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		b, _ := os.ReadFile(path)
		if strings.Contains(string(b), want) {
			return string(b)
		}
		if time.Now().After(end) {
			t.Fatalf("%s holds %q, want %q in it", filepath.Base(path), b, want)
		}
	}
}

// A reload-command past its bound is killed with what it started in
// its process group.
func TestReloadCommandTimeoutKillsItsGroup(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	mark := filepath.Join(t.TempDir(), "mark")
	svc := service.NewProcessService(ss, "rt")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetStartTimeout(300 * time.Millisecond)
	svc.SetReloadCommand([]string{"/bin/sh", "-c", "(sleep 1; echo alive > " + mark + ") & sleep 30"})
	ss.AddService(svc)
	defer ss.StopService(svc)
	ss.StartService(svc)
	deadline := time.Now().Add(3 * time.Second)
	for svc.State() != service.StateStarted && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	conn := connectTest(t, sockPath)
	defer conn.Close()
	handle := loadHandle(t, conn, "rt")
	if err := WritePacket(conn, CmdReloadSignal, EncodeHandle(handle)); err != nil {
		t.Fatal(err)
	}
	if r, b := readReply(t, conn); r != RplySignalErr || !strings.Contains(string(b), "did not finish") {
		t.Fatalf("reply %d %q, want the timeout", r, b)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Error("the reload-command's child outlived its timeout")
	}
}
