package service

import "time"

// notAppliedRepeat is how soon warnNotApplied repeats a warning.
const notAppliedRepeat = time.Hour

// warnNotApplied logs what a start went ahead without
// (process.ExecParams.NotApplied). The cause is there at every start, so
// a service that keeps restarting, and each of its control commands,
// would log it again each time: the same text is logged once an hour, and
// again after a start or restart that was asked for. Caller holds queueMu.
func (sr *ServiceRecord) warnNotApplied(msg string) {
	now := time.Now()
	if last, ok := sr.notApplied[msg]; ok && now.Sub(last) < notAppliedRepeat {
		return
	}
	for m, last := range sr.notApplied {
		if now.Sub(last) >= notAppliedRepeat {
			delete(sr.notApplied, m)
		}
	}
	if sr.notApplied == nil {
		sr.notApplied = make(map[string]time.Time)
	}
	sr.notApplied[msg] = now
	logWarn(sr.services.logger, "Service '%s': %s", sr.serviceName, msg)
}
