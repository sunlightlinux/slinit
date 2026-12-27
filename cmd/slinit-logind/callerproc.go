// Who a D-Bus caller is.
//
// The bus daemon knows the process that connected. It used to be asked for
// its pid alone, and everything after that went by the number: the session
// the caller is in, its uid, the leader of a session it makes. A caller
// that exits after its call frees the number, and the process that gets it
// next was then taken for the caller.
//
// dbus-broker, and dbus-daemon since 1.15.8, also give a pidfd of the
// process, on a kernel with SO_PEERPIDFD (6.5). /proc is still read by the
// number, the pidfd's, and what was read counts only if the pidfd still has
// that number afterwards: it was then the caller's all along. This is
// systemd's bus_query_sender_pidref and pidref_verify. Where no pidfd is
// given the number is all there is, as before.
package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// callerProc is a process by its number and, if held, a pidfd of it. The
// zero value, and one made of a number alone, holds nothing.
type callerProc struct {
	pid  uint32
	fd   int
	held bool
}

// Close lets go of the process.
func (p *callerProc) Close() {
	if p.held {
		p.held = false
		_ = unix.Close(p.fd)
	}
}

// holdPID is the process that has pid now, held where the kernel allows it.
func holdPID(pid uint32) callerProc {
	if fd, err := unix.PidfdOpen(int(pid), 0); pid != 0 && err == nil {
		return callerProc{pid: pid, fd: fd, held: true}
	}
	return callerProc{pid: pid}
}

// stillThere says whether pid is still the process's own, so that what was
// read by the number was about it. A bare number cannot tell: true.
func (p callerProc) stillThere() bool {
	return !p.held || leaderStillPinned(p.fd, p.pid)
}

// pidfdID is the process's pidfd inode, 0 where the kernel has none.
func (p callerProc) pidfdID() uint64 {
	if p.held {
		return pidfdInode(p.fd)
	}
	return pidfdID(p.pid)
}

// callerProc asks the bus daemon for the process behind sender. One that
// has exited and been reaped is an error. The caller closes it.
func (m *manager) callerProc(sender string) (callerProc, error) {
	if m.conn == nil {
		return callerProc{}, errors.New("no bus connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), busNameTimeout)
	defer cancel()
	creds, err := dbusservice.ConnectionCredentials(ctx, m.conn, sender)
	var derr dbus.Error
	if errors.As(err, &derr) && derr.Name == "org.freedesktop.DBus.Error.UnknownMethod" {
		// A bus daemon from before there was such a question.
		var pid uint32
		err := askBusDaemon(m.conn, "GetConnectionUnixProcessID", sender, &pid)
		return callerProc{pid: pid}, err
	}
	if err != nil {
		return callerProc{}, err
	}
	if creds.ProcessFD < 0 {
		if !creds.HasPID {
			return callerProc{}, errors.New("the bus daemon does not say which process it is")
		}
		return callerProc{pid: creds.PID}, nil
	}
	pid, err := pidFromPidfd(creds.ProcessFD)
	if err != nil {
		creds.Close()
		return callerProc{}, err
	}
	return callerProc{pid: pid, fd: creds.ProcessFD, held: true}, nil
}

// findSessionByLeaderProc is the session p leads. One whose leader had p's
// number before it, and has exited, is not p's.
func findSessionByLeaderProc(p callerProc) (string, *SessionRecord) {
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	for _, f := range files {
		var rec SessionRecord
		if !readJSON(f, &rec) || rec.LeaderPID != p.pid {
			continue
		}
		if !ledBy(rec, p) {
			continue
		}
		return rec.ID, &rec
	}
	return "", nil
}

// ledBy says whether p, which has the pid of rec's leader, is that leader:
// not when its pidfd inode is known to be another than the one recorded.
func ledBy(rec SessionRecord, p callerProc) bool {
	if rec.LeaderPIDFDID == 0 {
		return true
	}
	now := p.pidfdID()
	return now == 0 || now == rec.LeaderPIDFDID
}
