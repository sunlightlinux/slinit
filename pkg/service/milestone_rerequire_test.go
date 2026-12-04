package service

import "testing"

// A start that lands on a STOPPING service after its release already ran
// takes back the hard dependencies it waits on (startCheckDependencies:
// "one that was only let go of is required again"), but only regular and
// prepared-by ones. A milestone dependency not yet reached is just as
// hard (IsHard: DepMilestone && WaitingOn), and is waited on, but never
// required again: nothing starts it, and the start waits for good.
//
// Realistic shape: a scripted service with a stop-command and
// `depends-ms: net`, net slow to start.
//
//	slinitctl start app        app waits for its milestone net
//	slinitctl stop net         app is stopped: its stop-command runs
//	                           (BringDown runs it even for a start that
//	                           never ran); its release lets go of net
//	net's start completes      net, wanted by nobody, stops once app has
//	slinitctl start app        app is STOPPING: the start waits for it
//	app's stop-command ends    Stopped restarts app, net goes down:
//	                           app waits on net forever
func TestRestartAfterReleaseRetakesMilestone(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "net", "app")
	net, app := sv[0], sv[1]
	app.Record().AddDep(net, DepMilestone)
	net.autoStart = false
	app.autoStop = false // its stop-command takes a while

	set.StartService(app)
	if app.State() != StateStarting || net.State() != StateStarting {
		t.Fatalf("app %v net %v", app.State(), net.State())
	}

	set.StopService(net)
	if app.State() != StateStopping {
		t.Fatalf("app %v, want STOPPING (stop-command running)", app.State())
	}

	set.queueMu.Lock()
	net.Started()             // net's start completes; nobody wants it: it stops,
	set.processQueuesLocked() // once app has
	set.queueMu.Unlock()

	set.StartService(app) // the operator starts app again

	set.queueMu.Lock()
	app.Stopped() // app's stop-command ends: the start goes ahead
	set.processQueuesLocked()
	if net.State() == StateStarting {
		net.Started() // the start of net that app asked for again
		set.processQueuesLocked()
	}
	set.queueMu.Unlock()

	if app.State() != StateStarted {
		t.Errorf("app %v (waiting for deps %v), net %v (desired %v, requiredBy %d): app waits for a milestone nothing will start",
			app.State(), app.Record().waitingForDeps, net.State(), net.TargetState(), net.Record().requiredBy)
	}
}

// The regular-dependency twin passes: the same sequence with depends-on.
func TestRestartAfterReleaseRetakesRegularDep(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "net", "app")
	net, app := sv[0], sv[1]
	app.Record().AddDep(net, DepRegular)
	net.autoStart = false
	app.autoStop = false

	set.StartService(app)
	set.StopService(net)
	set.queueMu.Lock()
	net.Started()
	set.processQueuesLocked()
	set.queueMu.Unlock()
	set.StartService(app)
	set.queueMu.Lock()
	app.Stopped()
	set.processQueuesLocked()
	if net.State() == StateStarting {
		net.Started() // the start of net that app asked for again
		set.processQueuesLocked()
	}
	set.queueMu.Unlock()
	if app.State() != StateStarted {
		t.Errorf("app %v net %v", app.State(), net.State())
	}
}
