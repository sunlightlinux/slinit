package main

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// list --failed said why a service failed (exec-failed) and status did
// not: it printed the state and "Exit: -1", the sentinel for no exit
// status. The reason is on the v5 status wire.
func TestStopReasonWords(t *testing.T) {
	for _, c := range []struct {
		s    control.ServiceStatusInfo5
		want string
	}{
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonNormal)}, ""},
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonExecFailed), ExecStage: 13, SiCode: 2},
			"could not be run: executing command failed with ENOENT (no such file or directory)"},
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonFailed), SiCode: 1, SiStatus: 7},
			"failed to start: exited with status 7"},
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonFailed), SiCode: 2, SiStatus: 9},
			"failed to start: killed by SIGKILL"},
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonTerminated), SiCode: 3, SiStatus: 11},
			"exited after it had started: killed by SIGSEGV (core dumped)"},
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonTimedOut)}, "timed out while starting"},
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonDepFailed)}, "a dependency failed to start"},
		{control.ServiceStatusInfo5{StopReason: uint8(service.ReasonDepRestart)}, "stopped because a dependency restarted"},
	} {
		if got := stopReasonWords(c.s); got != c.want {
			t.Errorf("reason %d: %q, want %q", c.s.StopReason, got, c.want)
		}
	}
}

// Since when the service is in its state: the timestamp show already
// carries for it, and how long ago.
func TestSinceText(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	keys := map[string]string{
		"StartRequestTimestamp":  "2026-12-06T11:59:50Z",
		"ActiveEnterTimestamp":   "2026-12-06T09:30:00Z",
		"InactiveEnterTimestamp": "2026-12-06T11:58:00Z",
	}
	for _, c := range []struct {
		state service.ServiceState
		want  string
	}{
		{service.StateStarted, "2026-12-06T09:30:00Z (2h 30m ago)"},
		{service.StateStopped, "2026-12-06T11:58:00Z (2m ago)"},
		{service.StateStarting, "2026-12-06T11:59:50Z (10s ago)"},
		{service.StateStopping, ""},
	} {
		if got := sinceText(c.state, keys, now); got != c.want {
			t.Errorf("%v: %q, want %q", c.state, got, c.want)
		}
	}
	if got := sinceText(service.StateStopped, map[string]string{}, now); got != "" {
		t.Errorf("never stopped: %q", got)
	}
}

// End to end against an in-process daemon: a service whose command does
// not exist.
func TestStatusSaysWhyItFailed(t *testing.T) {
	set, conn := editTestDaemon(t)
	svc := service.NewProcessService(set, "failer")
	svc.SetCommand([]string{"/nonexistent/slinit-test-binary"})
	set.AddService(svc)
	set.StartService(svc)
	for deadline := time.Now().Add(5 * time.Second); svc.State() != service.StateStopped && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	out := captureStdout(t, func() {
		if err := cmdStatus(conn, "failer", false); err != nil {
			t.Error(err)
		}
	})
	for _, want := range []string{"  Reason:  could not be run:", "ENOENT", "  Since:   "} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Exit:") {
		t.Errorf("status prints an exit status the service never had:\n%s", out)
	}
}

func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	defer func() { os.Stdout = old }()
	f()
	w.Close()
	return <-done
}
