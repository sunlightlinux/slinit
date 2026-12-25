package shutdown

import (
	"fmt"
	"os/exec"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

type closerFunc func()

func (f closerFunc) Close() error { f(); return nil }

// What an exec would close is closed before it, and there is no exec, not
// that of a fresh image either, beside a close that does not end.
func TestNoExecBesideAClose(t *testing.T) {
	for _, stuck := range []bool{true, false} {
		t.Run(fmt.Sprintf("stuck %v", stuck), func(t *testing.T) {
			fakeCrash(t)
			shortLateWrites(t)
			freshImageHooks(t, 1, true)
			origGrace, origCmd, origBefore, origWait := killGracePeriod, syncChildCmd, beforeExec, closeWait
			t.Cleanup(func() {
				killGracePeriod, syncChildCmd, beforeExec, closeWait = origGrace, origCmd, origBefore, origWait
			})
			killGracePeriod = 0
			persistJournalTail = nil
			syncChildCmd = func() *exec.Cmd { return exec.Command("true") }
			closeWait = 20 * time.Second
			hold := make(chan struct{})
			closed := false
			if stuck {
				closeWait = 10 * time.Millisecond
				t.Cleanup(func() { close(hold); unixsock.Settle(20 * time.Second) })
			}
			before := 0
			beforeExec = func() {
				before++
				unixsock.CloseWithin(closerFunc(func() {
					if stuck {
						<-hold
					}
					time.Sleep(10 * time.Millisecond)
					closed = true
				}), nil, 0)
			}
			execs := 0
			execFunc = func(string, []string, []string) error {
				if execs++; !closed {
					t.Error("the exec comes before the close")
				}
				return nil
			}
			err := SoftReboot(testLogger(), nil)
			if (execs == 1) == stuck || (err != nil) != stuck || before != 1 {
				t.Errorf("%d exec(s), %d call(s) before, %v", execs, before, err)
			}
			fresh := 0
			freshImageFunc = func(finalState, *logging.Logger) error { fresh++; return nil }
			continueInFreshImage(service.ShutdownReboot, testLogger())
			if (fresh == 1) == stuck {
				t.Errorf("%d fresh image(s)", fresh)
			}
		})
	}
}
