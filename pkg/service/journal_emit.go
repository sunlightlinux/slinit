package service

import (
	"fmt"
	"strconv"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// emitJournalLogLine publishes one captured service-output line to the
// journal pipeline. Called from logrotate.go processLine after every
// filter (include/exclude/rate/level) has decided to keep the line,
// so the journal sees exactly what the logfile sees.
//
// Priority comes from the caller's already-extracted syslog level
// (0..7). MatchLine is the raw line without the trailing newline;
// journal Msg stores it as-is without sanitization since the
// consumer decides how to render binary payload.
//
// servicePID > 0 is stashed as SLINIT_TARGET_PID so short-format
// renderers can print the actual producer PID in the [N] bracket
// (defaulting to _PID = the emitter, i.e. slinit itself, was
// misleading — every event looked like it came from PID 1).
func emitJournalLogLine(serviceName string, lineLevel int, matchLine []byte, servicePID int) {
	pidStr := ""
	if servicePID > 0 {
		pidStr = strconv.Itoa(servicePID)
	}
	emitJournalLogLinePID(serviceName, lineLevel, matchLine, pidStr)
}

// emitJournalLogLinePID is emitJournalLogLine with the pid already
// formatted ("" for none), for a caller that caches the string.
func emitJournalLogLinePID(serviceName string, lineLevel int, matchLine []byte, pidStr string) {
	emitJournalLogLineFields(serviceName, lineLevel, matchLine, targetPIDFields(pidStr))
}

// targetPIDFields is the Fields map of a line event for pidStr ("" for
// none: nil).
func targetPIDFields(pidStr string) map[string]string {
	if pidStr == "" {
		return nil
	}
	return map[string]string{"SLINIT_TARGET_PID": pidStr}
}

// emitJournalLogLineFields is emitJournalLogLine with the event's Fields
// already built, for a caller that reuses one map for the lines of the
// same pid. Nothing writes to an emitted event's Fields (the ring, its
// subscribers and the socket encoder only read them), so the events can
// share it; it saved a map allocation per line.
func emitJournalLogLineFields(serviceName string, lineLevel int, matchLine []byte, fields map[string]string) {
	emitJournalLogLineIdent(serviceName, "", lineLevel, matchLine, fields, nil)
}

// emitJournalLogLineIdent is emitJournalLogLineFields with the
// service's syslog-identifier ("" for none: the journal shows the unit).
// hurry, unless it is nil, may cut the wait for the listener short.
func emitJournalLogLineIdent(serviceName, ident string, lineLevel int, matchLine []byte, fields map[string]string, hurry *journal.Hurry) {
	if !journal.Enabled() {
		return
	}
	journal.EmitHurry(&journal.Event{
		Unit:             serviceName,
		SyslogIdentifier: ident,
		Prio:             journal.Priority(lineLevel),
		Transport:        journal.TransportStdout,
		Msg:              string(matchLine),
		Fields:           fields,
	}, hurry)
}

// emitJournalStateEvent publishes a state-transition record to the
// journal pipeline. Called from notifyListeners so every legitimate
// state change surfaces in `slinit-journalctl -u <svc>` output even
// when no control connection is subscribed.
//
// Priority mapping:
//   - EventFailedStart → err (matches how boot-console shows [FAIL])
//   - EventStopped / EventStartCancelled / EventStopCancelled → notice
//     (state changes but not necessarily failures)
//   - EventPressureMemory / -CPU / -IO → warn (heads-up worth surfacing)
//   - EventStarted → info (the common quiet case)
//
// The event uses Transport=driver to mark it as slinit-internal, so
// query tools can distinguish "slinit said X happened" from
// "service's own stdout said Y" (Transport=stdout).
func (sr *ServiceRecord) emitJournalStateEvent(event ServiceEvent) {
	// Building the event is most of its cost, and it runs under queueMu
	// on every transition: skip it when Emit would discard it.
	if !journal.Enabled() {
		return
	}
	prio := journal.PriorityInfo
	switch event {
	case EventFailedStart:
		prio = journal.PriorityError
	case EventStopped, EventStartCancelled, EventStopCancelled:
		prio = journal.PriorityNotice
	case EventPressureMemory, EventPressureCPU, EventPressureIO:
		prio = journal.PriorityWarning
	}

	fields := map[string]string{
		"SLINIT_EVENT":         event.String(),
		"SLINIT_SERVICE_STATE": sr.state.Load().String(),
	}
	if sr.invocationID != "" {
		fields["SLINIT_INVOCATION_ID"] = sr.invocationID
	}
	// Add SLINIT_TARGET_PID when the service actually has a running
	// process (Process/Scripted/BGProcess with pid > 0). Internal
	// services and services in STOPPED report -1/0 and we skip the
	// field so short renderers don't display a misleading [-1] or [0]
	// bracket. Ask sr.self since ServiceRecord.PID() is a base -1;
	// overrides live on the concrete Service types. (This used to look
	// the name up in the ServiceSet under its lock, which finds sr.self
	// for every record in the set.)
	if sr.self != nil {
		if pid := sr.self.PID(); pid > 0 {
			fields["SLINIT_TARGET_PID"] = strconv.Itoa(pid)
		}
	}

	msg := fmt.Sprintf("service %q: %s", sr.serviceName, event.String())
	// A start that a condition skipped ends STARTED with nothing
	// running. The journal said plain STARTED, so a guest agent looked
	// started on bare metal; `status` and `show` already gave the reason.
	if event == EventStarted && sr.startSkipReason != "" {
		msg += " (skipped: " + sr.startSkipReason + ")"
		fields["SLINIT_START_SKIPPED"] = sr.startSkipReason
	}

	journal.Emit(&journal.Event{
		Unit:      sr.serviceName,
		Prio:      prio,
		Transport: journal.TransportDriver,
		Msg:       msg,
		Fields:    fields,
	})
}
