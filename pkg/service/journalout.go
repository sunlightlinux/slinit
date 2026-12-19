package service

import (
	"os"
	"sync/atomic"
)

// journalOutput is log-type = journal for the scripted and bgprocess types,
// which have no rotator of their own as a process service does.
type journalOutput struct {
	journalCfg *LogRotatorConfig // nil: nothing but the defaults
}

// SetJournalOutput sets the filters and the journal metadata of the output
// lines. Where they go, who writes them and the logger are filled in by each
// run (openJournalRun).
func (j *journalOutput) SetJournalOutput(cfg LogRotatorConfig) { j.journalCfg = &cfg }

// journalRun carries one command's output to the journal, and to the logfile
// when one is set. It belongs to that run and to nobody else: its reader ends,
// and closes what it holds, when the command and whatever it left running have
// closed the pipe. Nothing waits for it, and a restart does not cut off lines
// still being read.
type journalRun struct {
	lr  *LogRotator
	w   *os.File
	pid atomic.Int64
}

// openJournalRun makes the pipe for a command about to be started. current is
// the service's published pid, or nil: a line is the running daemon's once
// there is one, else the command's, which may have exited before its last
// line is read.
func (j *journalOutput) openJournalRun(sr *ServiceRecord, path string, perms, uid, gid int, current *atomic.Int64) (*journalRun, error) {
	cfg := LogRotatorConfig{LogLevelMax: -1, DefaultLevel: -1}
	if j.journalCfg != nil {
		cfg = *j.journalCfg
	}
	r := &journalRun{}
	cfg.GetPID = func() int {
		if current != nil {
			if p := current.Load(); p > 0 {
				return int(p)
			}
		}
		return int(r.pid.Load())
	}
	cfg.FilePath, cfg.FilePerms, cfg.FileUID, cfg.FileGID = path, os.FileMode(perms), uid, gid
	cfg.AlertLevel = -1
	cfg.ServiceName = sr.serviceName
	cfg.Logger = sr.services.logger
	var err error
	if r.lr, err = NewLogRotator(cfg); err != nil {
		return nil, err
	}
	if r.w, err = r.lr.CreatePipe(); err != nil {
		r.lr.Close() // the logfile
		return nil, err
	}
	return r, nil
}

// started hands the pipe over to the reader once the command runs as pid.
func (r *journalRun) started(pid int) {
	r.pid.Store(int64(pid))
	r.lr.CloseWriteEnd()
	r.lr.StartReader()
}

// abandon closes the pipe of a command that could not be started.
func (r *journalRun) abandon() { r.lr.Close() }
