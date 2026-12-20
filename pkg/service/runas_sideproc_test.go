package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// After a reload to a run-as that does not resolve, the cron job, the health
// check, the unhealthy-command and the log processor are not run as the user
// before it, which can be slinit's own; that is said, and counts as no
// failure. A service whose run-as is not waiting for a start (keep) runs them.
func TestSideCommandsWithoutTheUser(t *testing.T) {
	for _, keep := range []bool{false, true} {
		dir := t.TempDir()
		set, log := newTestSet()
		s := NewProcessService(set, "p")
		if !keep {
			s.Record().SetRunAsSpec("slinit-test-none")
		}
		mark := func(what string) []string {
			return []string{"/bin/sh", "-c", "echo >> '" + filepath.Join(dir, what) + "'"}
		}

		cr := NewCronRunner(s, mark("cron-command"), time.Minute, 0, "stop", set.logger)
		if !cr.runOnce() {
			t.Errorf("keep %v: the cron job ended for good", keep)
		}
		hc := NewHealthChecker(s, mark("health check"), time.Minute, 0, 1, mark("unhealthy-command"), set.logger, nil)
		if !hc.checkOnce(context.Background()) || hc.ConsecutiveFailures() != 0 {
			t.Errorf("keep %v: the health check failed", keep)
		}
		hc.runUnhealthyCmd(context.Background())
		cfg := s.rotatorConfigFor(filepath.Join(dir, "log"))
		cfg.Processor = mark("log-processor")
		cfg.Logger = set.logger
		lr, err := NewLogRotator(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer lr.Close()
		lr.runProcessor(filepath.Join(dir, "log.1"))

		for _, what := range []string{"cron-command", "health check", "unhealthy-command", "log-processor"} {
			_, err := os.Stat(filepath.Join(dir, what))
			if ran := err == nil; ran != keep {
				t.Errorf("keep %v: %s ran: %v", keep, what, ran)
			}
			said := false
			for _, l := range log.errors {
				said = said || strings.Contains(l, what) // the format
			}
			if said == keep {
				t.Errorf("keep %v: %s in the log: %v; %q", keep, what, said, log.errors)
			}
		}
	}
}
