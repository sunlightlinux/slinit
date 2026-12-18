package journald

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// A sender with a command line longer than an event may be keeps its
// messages: only the start of the line is stored.
func TestSnapshotProcLongCmdline(t *testing.T) {
	args := []string{"-c", "echo; read x", "sh"}
	for range 8 {
		args = append(args, strings.Repeat("a", 100<<10)) // 128 KiB is the most for one
	}
	cmd := exec.Command("/bin/sh", args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a process with a long command line here: %v", err)
	}
	t.Cleanup(func() {
		stdin.Close()
		cmd.Wait()
	})
	// Its command line is there once it runs, not yet when Start returns.
	if _, err := stdout.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	evt := &journal.Event{Msg: "hello", Pid: cmd.Process.Pid}
	snapshotProc(evt)
	if !strings.Contains(evt.Cmdline, "-c echo; read x sh aaaa") {
		t.Errorf("command line starts with %.60q", evt.Cmdline)
	}
	if len(evt.Cmdline) > maxCmdline {
		t.Errorf("%d bytes of the command line kept", len(evt.Cmdline))
	}
	if _, err := evt.MarshalJSONL(); err != nil {
		t.Errorf("the event cannot be stored: %v", err)
	}
}
