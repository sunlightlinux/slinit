package main

import (
	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// journalLogIdent is the identifier slinit's own log messages carry in
// the journal: `slinit-journalctl -t slinit` lists them.
const journalLogIdent = "slinit"

// journalLogSink returns the function that puts one of slinit's own log
// messages into the journal: no unit, identifier "slinit", the log
// level as the priority. Emit does not block (a full subscriber or a
// stalled listener drops the event) and does not log, which is what
// logging.SetJournal asks of it.
func journalLogSink(e *journal.Emitter) func(logging.Level, string) {
	// One Fields map per level, shared by its events: nothing writes to
	// an emitted event's Fields.
	fields := make(map[logging.Level]map[string]string)
	for l := logging.LevelDebug; l <= logging.LevelError; l++ {
		fields[l] = map[string]string{"SLINIT_LOG_LEVEL": l.Name()}
	}
	return func(level logging.Level, msg string) {
		if msg == "" {
			return
		}
		_ = e.Emit(&journal.Event{
			SyslogIdentifier: journalLogIdent,
			Prio:             journalLogPriority(level),
			Transport:        journal.TransportDriver,
			Msg:              msg,
			Fields:           fields[level],
		})
	}
}

// applyKernelQuiet is what `splash` or `slinit.quiet` on the kernel
// command line does to the logger: no boot console, and errors only on
// the console, so nothing is drawn over the splash. The main log keeps
// its level, as with --quiet. It used to drop to errors too (SetLevel
// sets both), which went unnoticed while the main log was syslog alone;
// with slinit's messages in the journal it left a laptop booted with
// `quiet splash` one entry from PID 1, "slinit starting", written
// before the command line was read.
func applyKernelQuiet(logger *logging.Logger) {
	logger.SetBootConsole(false, false)
	logger.SetConsoleLevel(logging.LevelError)
}

func journalLogPriority(level logging.Level) journal.Priority {
	switch level {
	case logging.LevelDebug:
		return journal.PriorityDebug
	case logging.LevelInfo:
		return journal.PriorityInfo
	case logging.LevelNotice:
		return journal.PriorityNotice
	case logging.LevelWarn:
		return journal.PriorityWarning
	default:
		return journal.PriorityError
	}
}
