package service

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// What the stop-command of a restart leaves gets the restart-kill-signal, as
// it does without a stop-command; that of a plain stop the term-signal.
func TestStopCommandRestartKillSignal(t *testing.T) {
	for _, restart := range []bool{true, false} {
		for _, code := range []string{"0", "3"} {
			set, _ := newTestSet()
			dir := t.TempDir()
			svc := NewProcessService(set, "p")
			svc.SetCommand(trappingMain(t, dir,
				"HUP:touch "+dir+"/restart; exit 0", "TERM:touch "+dir+"/term; exit 0"))
			svc.SetStopCommand([]string{"/bin/sh", "-c", "exit " + code})
			svc.SetStopTimeout(20 * time.Second)
			svc.Record().SetRestartKillSignal(syscall.SIGHUP)
			startStopTest(t, set, svc, dir)
			got, not := "term", "restart"
			if restart {
				got, not = not, got
				if _, ok := set.RestartService(svc); !ok { // slinitctl restart
					t.Fatal("the restart was refused")
				}
			} else {
				set.StopService(svc)
			}
			waitUntil(t, "the signal", func() bool {
				return pathExists(filepath.Join(dir, got)) || pathExists(filepath.Join(dir, not))
			})
			if pathExists(filepath.Join(dir, not)) {
				t.Errorf("restart %v, stop-command exits %s: got the signal of a %s", restart, code, not)
			}
			set.StopService(svc)
			waitUntil(t, "the end", func() bool { return svc.State() == StateStopped })
		}
	}
}
