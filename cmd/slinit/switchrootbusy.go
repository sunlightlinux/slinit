package main

import (
	"errors"
	"fmt"

	"github.com/sunlightlinux/slinit/pkg/eventloop"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// switchRootBusy says why a switch-root cannot begin now, or nil: one is
// already being carried out, or loop is taking the machine down. Two at
// once would move the mounts and sweep the processes of each other, and
// one beside a reboot races its unmounts. A remain is no obstacle: it is
// what the switch asks for itself.
func switchRootBusy(active bool, loop *eventloop.EventLoop) error {
	if active {
		return errors.New("switch-root: already in progress")
	}
	if loop == nil {
		return nil
	}
	switch st := loop.GetShutdownType(); st {
	case service.ShutdownNone, service.ShutdownRemain:
		return nil
	default:
		return fmt.Errorf("switch-root: a shutdown (%s) is under way", st)
	}
}

// suspendBusy says why the machine may not be put to sleep now, or nil:
// loop is stopping the services, for a shutdown or a switch-root. It would
// sleep with half of them down, and finish going down when somebody woke
// it. systemd-logind refuses it as well; slinit-logind knows only of a
// shutdown that was asked for through it.
func suspendBusy(loop *eventloop.EventLoop) error {
	if loop == nil {
		return nil
	}
	if st := loop.GetShutdownType(); st != service.ShutdownNone {
		return fmt.Errorf("suspend: refused, a shutdown (%s) is under way", st)
	}
	return nil
}

// scheduleRefused says why no shutdown may be scheduled now, or nil: loop
// is taking the machine down already. After a remain it stays up.
func scheduleRefused(loop *eventloop.EventLoop) error {
	if loop == nil {
		return nil
	}
	switch st := loop.GetShutdownType(); st {
	case service.ShutdownNone, service.ShutdownRemain:
		return nil
	default:
		return fmt.Errorf("a shutdown (%s) is under way", st)
	}
}
