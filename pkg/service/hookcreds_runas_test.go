package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These ran as root whatever run-as said. Before the fix each one
// reported uid 0 here.

func reportUID(dir, name string) []string {
	return []string{"/bin/sh", "-c", "id -u > " + filepath.Join(dir, name) + "; exit 1"}
}

func wantRunAsUID(t *testing.T, dir, name string) {
	t.Helper()
	if got := waitForFile(filepath.Join(dir, name)); got != "65534" {
		t.Errorf("%s ran as uid %q; want 65534 (run-as)", name, got)
	}
}

func TestCronCommandHonoursRunAs(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	dir := worldWritableDir(t)
	set, _ := newTestSet()
	s := NewProcessService(set, "p")
	s.SetRunAs(65534, 65534)
	cr := NewCronRunner(s, reportUID(dir, "cron-command"), time.Second, 0, "", set.logger)
	_ = cr.executeCommand()
	wantRunAsUID(t, dir, "cron-command")
}

func TestHealthCheckCommandHonoursRunAs(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	dir := worldWritableDir(t)
	set, _ := newTestSet()
	s := NewProcessService(set, "p")
	s.SetRunAs(65534, 65534)
	hc := NewHealthChecker(s, reportUID(dir, "health-check-command"), time.Second, 0, 0,
		nil, set.logger, nil)
	hc.checkOnce(context.Background())
	wantRunAsUID(t, dir, "health-check-command")
}

func TestUnhealthyCommandHonoursRunAs(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	dir := worldWritableDir(t)
	set, _ := newTestSet()
	s := NewProcessService(set, "p")
	s.SetRunAs(65534, 65534)
	hc := NewHealthChecker(s, []string{"/bin/false"}, time.Second, 0, 0,
		reportUID(dir, "unhealthy-command"), set.logger, nil)
	hc.runUnhealthyCmd(context.Background())
	wantRunAsUID(t, dir, "unhealthy-command")
}

// exec-condition, as a start evaluates it, for each type that has run-as: off
// the lock it keeps the user, and one with + is slinit's own.
func TestExecConditionHonoursRunAs(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	dir := worldWritableDir(t)
	set, log := newTestSet()
	for name, svc := range nameServices(t, set, "/dev/null") {
		s, ok := svc.(interface{ SetRunAs(uid, gid uint32) })
		if !ok {
			continue
		}
		s.SetRunAs(65534, 65534)
		own := filepath.Join(dir, "own-"+name)
		svc.Record().SetPredicates([]Predicate{
			{Kind: PredExecCondition, Param: "id -u > " + filepath.Join(dir, name)},
			{Kind: PredExecCondition, Param: "id -u > " + own, Privileged: true},
		})
		set.StartService(svc)
		waitUntil(t, name+" past its conditions", func() bool {
			done := false
			set.WithGraphLock(func() { done = !stateHookBusy(svc) })
			return done
		})
		if svc.Record().WasStartSkipped() {
			t.Errorf("%s: skipped: %v", name, log.errors)
		}
		wantRunAsUID(t, dir, name)
		if b, _ := os.ReadFile(own); strings.TrimSpace(string(b)) != "0" {
			t.Errorf("%s: the one with + ran as %q", name, b)
		}
		set.StopService(svc)
		waitState(t, svc, StateStopped, 20*time.Second)
	}
}
