package service

import (
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// monitorEnvOf is what a service started by svc's on-failure or on-success
// is told about the run that ended, systemd's $MONITOR_SERVICE_RESULT,
// $MONITOR_EXIT_CODE, $MONITOR_EXIT_STATUS, $MONITOR_INVOCATION_ID and
// $MONITOR_UNIT (systemd.exec(5)). The first three are read as
// finish-command's $SERVICE_RESULT, $EXIT_CODE and $EXIT_STATUS are
// (serviceResultEnv); a run that had no process to end is *resources*, or
// *dependency* when a service it needs failed. One that never reached
// BringUp has no exit either: what is recorded is an earlier run's. Caller
// holds queueMu.
func monitorEnvOf(svc Service, failed bool) []string {
	sr := svc.Record()
	es := svc.GetExitStatus()
	var exit *process.ChildExit
	if es.HasStatus && sr.broughtUp {
		exit = &process.ChildExit{Status: es.WaitStatus}
	}
	verdict := sr.failedBySlinitResult
	if verdict == "" && failed {
		switch {
		case sr.stopReason == ReasonTimedOut:
			verdict = "timeout"
		case sr.stopReason == ReasonDepFailed:
			verdict = "dependency"
		case exit == nil:
			verdict = "resources"
		}
	}
	res := serviceResultEnv(verdict, failed, exit, sr.successExit, sr.failureConditions.Primary)
	env := make([]string, 0, len(res)+2)
	for _, kv := range res {
		env = append(env, "MONITOR_"+kv)
	}
	return append(env, "MONITOR_INVOCATION_ID="+sr.invocationID, "MONITOR_UNIT="+svc.Name()+".service")
}

// startTold starts h, and has the run that follows find env (nil: nothing)
// in its environment, unless the start is refused or only calls a stop off.
// Caller holds queueMu.
func startTold(h Service, env []string) {
	r := h.Record()
	was, had := h.State(), r.monitorEnv.Load()
	fresh := env != nil && (was == StateStopped || was == StateStopping)
	if fresh {
		r.monitorEnv.Store(&env)
	}
	h.Start()
	if fresh && (h.TargetState() != StateStarted || (was == StateStopping && h.State() != StateStopping)) {
		r.monitorEnv.Store(had) // refused, or the stop called off
	}
}

// timerTriggerEnv and pathTriggerEnv are what a run of the service name
// that a timer or a watched path started is told, systemd's $TRIGGER_UNIT,
// $TRIGGER_TIMER_REALTIME_USEC, $TRIGGER_TIMER_MONOTONIC_USEC and
// $TRIGGER_PATH (systemd.exec(5)). slinit has no trigger units: the one
// named is the namesake, which is the unit the directives are read from
// when the service comes from systemd's.
func timerTriggerEnv(name string) []string {
	env := []string{"TRIGGER_UNIT=" + name + ".timer"}
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) == nil {
		env = append(env, "TRIGGER_TIMER_REALTIME_USEC="+strconv.FormatInt(time.Now().UnixMicro(), 10),
			"TRIGGER_TIMER_MONOTONIC_USEC="+strconv.FormatInt(ts.Nano()/1000, 10))
	}
	return env
}

func pathTriggerEnv(name, path string) []string {
	return []string{"TRIGGER_UNIT=" + name + ".path", "TRIGGER_PATH=" + path}
}

// withMonitorEnv adds to env, last so that they win, the variables about
// what this run was started for (monitorEnvOf, timerTriggerEnv,
// pathTriggerEnv). env is the caller's own.
func (sr *ServiceRecord) withMonitorEnv(env []string) []string {
	if m := sr.monitorEnv.Load(); m != nil {
		return append(env, *m...)
	}
	return env
}
