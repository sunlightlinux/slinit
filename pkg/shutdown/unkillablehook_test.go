package shutdown

import (
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A hook stuck in the kernel does not end when it is killed at its time
// limit. The shutdown waited for its exit all the same, for good.
func TestAHookNoKillEndsIsLeftBehind(t *testing.T) {
	origRun, origGrace := runAdhoc, killGrace
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold); runAdhoc, killGrace = origRun, origGrace })
	run := runAdhoc
	runAdhoc = func(cmd *exec.Cmd) error {
		if cmd.Path == "/bin/true" {
			return run(cmd)
		}
		<-hold
		return nil
	}
	killGrace = time.Millisecond
	done := make(chan hookResult, 1)
	go func() {
		runHookDir([]string{"/stuck", "/bin/true"}, nil, 10*time.Millisecond, testLogger())
		done <- runHookScript("/stuck", nil, 10*time.Millisecond)
	}()
	select {
	case r := <-done:
		if !r.timedOut || !errors.Is(r.err, process.ErrUnkillable) {
			t.Errorf("timed out %v, %v; want the time limit and ErrUnkillable", r.timedOut, r.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting for the hook past its time limit")
	}
}
