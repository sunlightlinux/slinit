package service

import "github.com/sunlightlinux/slinit/pkg/process"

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

// withMonitorEnv adds to env, last so that they win, the variables about
// the service this run was started for (monitorEnvOf). env is the
// caller's own.
func (sr *ServiceRecord) withMonitorEnv(env []string) []string {
	if m := sr.monitorEnv.Load(); m != nil {
		return append(env, *m...)
	}
	return env
}
