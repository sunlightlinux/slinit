package service

import (
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// A restart gives the new process a LogRotator of its own while the one of
// the run before may still have output in its pipe, and only one of them
// may write, rotate and prune the log-file at a time. The old one is
// retired: its reader takes what the pipe holds at that moment and ends.
// The new one's reader does not begin until then; what the new process
// writes meanwhile waits in its own pipe. The two readers sort this out
// between them: the start, which holds queueMu, waits for neither, however
// long a write to the log-file takes.

// logTurn is what a new rotator has to wait for.
type logTurn struct {
	done <-chan struct{} // closed once the rotators before it have ended; nil: none
	path string          // their log-file; "" with the journal alone
	n    int             // how many of them there may be
	// hurry is that of the last of them; nil with the journal alone, where
	// a line that does not get through would be nowhere.
	hurry *journal.Hurry
}

// maxLogTurns bounds the retired rotators of a service whose log-file
// takes no writes (a disk or an NFS server that hangs) while it keeps
// restarting: each holds a pipe and a goroutine.
const maxLogTurns = 16

// retireWriteGrace is how long a retired rotator may go on writing to a
// log-file or alert-file that is a FIFO: its reader may have stopped
// reading. A regular file has no such limit.
var retireWriteGrace = 2 * time.Second // a variable for the tests

// turnJournalWait is how long the rotators before one that has started may
// still wait for the journal's listener, for all lines they have. Those go to
// the journal in turn with the lines of all services: with a listener slower
// than they are, a pipe full of short ones took minutes, for which the next
// run's output had to wait, and once that pipe was full too, the next run.
// They all go to the log-file; those that slinit-journald does not take in
// this time are counted as missed. Without a log-file there is no limit.
var turnJournalWait = 2 * time.Second // a variable for the tests

// LogRotator.phase
const (
	rotatorWaiting = iota // for its turn, or not started
	rotatorReading
	rotatorDropped // it does not get to read
)

func (t logTurn) over() bool {
	if t.done == nil {
		return true
	}
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// readInTurn is the reader goroutine.
func (lr *LogRotator) readInTurn(pipeR *os.File, doneCh chan struct{}) {
	if lr.turn.done != nil {
		if lr.turn.hurry != nil {
			lr.turn.hurry.Begin(turnJournalWait)
		}
		select {
		case <-lr.turn.done:
		case <-lr.quit:
		}
	}
	if lr.phase.CompareAndSwap(rotatorWaiting, rotatorReading) {
		lr.startRotateTimer()
	} else {
		pipeR.Close() // readLoop only cleans up
	}
	lr.readLoop(pipeR, doneCh)
}

// drop keeps a rotator whose turn has not come from reading at all, and
// reports whether it did. The files are then never touched by it.
func (lr *LogRotator) drop() bool {
	if !lr.phase.CompareAndSwap(rotatorWaiting, rotatorDropped) {
		return false
	}
	close(lr.quit)
	return true
}

// retire ends the rotator of a run that is over, without waiting, and
// returns what the next one has to follow. Its reader writes out what the
// pipe holds now; a child that outlived the run finds the pipe closed
// after that, as with Close. Caller holds queueMu, and must not wait for
// lr.mu: the reader has it while it writes.
func (lr *LogRotator) retire() logTurn {
	if lr.doneCh == nil { // no reader: nothing to wait for
		lr.Close()
		return lr.turn
	}
	lr.retired.Store(true)
	// As in Close: a line on its way to the output-logger, which the
	// caller has stopped, or waiting for a host name is not waited for.
	lr.forwarder.abortLookup()
	lr.closeSink()
	lr.CloseWriteEnd()
	pipeR := lr.pipeR
	lr.pipeR = nil

	self := logTurn{done: lr.doneCh, path: lr.filePath, n: 1}
	if lr.filePath != "" {
		self.hurry = &lr.hurry
	}
	if self.over() {
		lr.rateFlush()
		return logTurn{}
	}
	if !lr.turn.over() {
		if lr.turn.n >= maxLogTurns && lr.drop() {
			if lr.logger != nil {
				lr.logger.Error("Service '%s': the output of the run that ended is lost: "+
					"what earlier runs wrote is still not written to its log", lr.serviceName)
			}
			return lr.turn
		}
		self.n = lr.turn.n + 1
	}
	cut := time.Now().Add(retireWriteGrace)
	lr.cutAt.Store(&cut)
	for i := range lr.openFiles {
		if f := lr.openFiles[i].Load(); f != nil {
			_ = f.SetWriteDeadline(cut)
		}
	}
	if pipeR != nil && pipeR.SetReadDeadline(time.Now()) != nil {
		pipeR.Close() // ended already, or not a pipe the poller takes
	}
	return self
}

// opened notes a file opened for writing, for whoever has to cut off a
// write to it. The deadline is looked at after the file is stored, and
// retire does it the other way round, so one of the two sees the other.
func (lr *LogRotator) opened(i int, f *os.File) {
	lr.openFiles[i].Store(f)
	if cut := lr.cutAt.Load(); cut != nil {
		_ = f.SetWriteDeadline(*cut)
	}
}

// buffered is what r, a pipe with no other reader, holds now. Reading it
// does not block: the bytes are there.
func buffered(r *os.File) io.Reader {
	n := 0
	if c, err := r.SyscallConn(); err == nil {
		_ = c.Control(func(fd uintptr) { n, _ = unix.IoctlGetInt(int(fd), unix.TIOCINQ) }) // FIONREAD
	}
	if r.SetReadDeadline(time.Time{}) != nil {
		n = 0
	}
	return io.LimitReader(r, int64(n))
}

// retireRotator retires the rotator of the run before, if there is one,
// and notes what the next one on the same log-file has to follow. Caller
// holds queueMu.
func (s *ProcessService) retireRotator(lr **LogRotator) {
	if *lr == nil {
		return
	}
	t := (*lr).retire()
	*lr = nil
	for path, old := range s.logTurns {
		if old.over() {
			delete(s.logTurns, path)
		}
	}
	if t.done != nil {
		if s.logTurns == nil {
			s.logTurns = make(map[string]logTurn)
		}
		s.logTurns[t.path] = t
	}
}
