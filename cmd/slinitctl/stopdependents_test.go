package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// `stop db` stops what depends on db too, and said only "Service 'db'
// stopped.", so web going down with it was a surprise found later. The
// services stopped with it are named; a soft dependent (waits-for), which
// keeps running, and one already stopped are not.
func TestStopNamesTheDependentsStoppedWithIt(t *testing.T) {
	set, conn := editTestDaemon(t)
	add := func(name string) service.Service {
		svc := service.NewInternalService(set, name)
		set.AddService(svc)
		return svc
	}
	db, web, app, soft, idle := add("db"), add("web"), add("app"), add("soft"), add("idle")
	web.Record().AddDep(db, service.DepRegular)
	app.Record().AddDep(web, service.DepRegular)
	soft.Record().AddDep(db, service.DepWaitsFor)
	idle.Record().AddDep(db, service.DepRegular)
	for _, s := range []service.Service{app, soft} {
		set.StartService(s)
	}
	for deadline := time.Now().Add(2 * time.Second); (app.State() != service.StateStarted || soft.State() != service.StateStarted) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	out := captureStdout(t, func() {
		if err := cmdStop(conn, "db", false, false, false, false); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "Service 'db' stopped.\n") {
		t.Errorf("the stop line changed:\n%s", out)
	}
	if !strings.Contains(out, "Also stopped: app, web\n") {
		t.Errorf("dependents stopped with db not named:\n%s", out)
	}
	if strings.Contains(out, "soft") || strings.Contains(out, "idle") {
		t.Errorf("names a service that was not stopped with db:\n%s", out)
	}
	if soft.State() != service.StateStarted {
		t.Errorf("soft is %v: the premise (waits-for keeps running) is wrong", soft.State())
	}

	// Nothing depends on it: the output is what it was.
	set.StartService(soft)
	out = captureStdout(t, func() {
		if err := cmdStop(conn, "soft", false, false, false, false); err != nil {
			t.Error(err)
		}
	})
	if out != "Service 'soft' stopped.\n" {
		t.Errorf("stop of a service nothing depends on: %q", out)
	}
}
