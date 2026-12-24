package service

import (
	"os"
	"strings"
	"testing"
	"time"
)

// A pid file that never comes holds the stop for the stop-timeout, not for
// a start-timeout that is longer.
// (The case of main with the launcher still running under a dependent that
// is up needs afa21579, which is not on the 4.0 line.)
func TestStopDuringBGRecoveryIsBoundedByTheStopTimeout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher bool // still running when the stop comes
		waits    bool // the stop waits for the dependent
	}{
		{"launcher gone", false, false},
		{"launcher gone, dependent up", false, true},
		{"launcher running", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			s, launches, _, goOn := smoothBG(t, set, false)
			// The recovery's launcher ends well and leaves no daemon.
			const n = "n=$(wc -l < "
			i := strings.Index(s.command[2], n)
			if i < 0 {
				t.Fatalf("no %q in %q", n, s.command[2])
			}
			second := "[ $n = 2 ] && { trap 'exit 0' TERM; until [ -e " + goOn + " ]; do sleep 0.02; done; exit 0; }; "
			at := i + strings.Index(s.command[2][i:], "; ") + 2
			s.command[2] = s.command[2][:at] + second + s.command[2][at:]
			s.startTimeout = time.Hour
			s.stopTimeout = 300 * time.Millisecond
			app := addTestSvcs(t, set, "app")[0]
			app.Record().AddDep(s, DepRegular)
			set.StartService(s)
			set.StartService(app)
			reached(t, s, StateStarted)
			app.autoStop = !tc.waits
			letGo := func() {
				if err := os.WriteFile(goOn, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			polling := func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return linesIn(launches) == 2 && s.launcherPID == 0 && s.recoveryPoll
			}
			killIfAlive(s.PID())
			waitUntil(t, "the recovery", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return linesIn(launches) == 2 && s.launcherPID > 0
			})
			if !tc.launcher {
				letGo()
				waitUntil(t, "the launcher's end", polling)
			}
			set.StopService(s)
			if tc.waits {
				wantState(t, s, StateStopping)
				stoppedNow(set, app)
			}
			reached(t, s, StateStopped)
		})
	}
}
