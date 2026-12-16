package main

import (
	"fmt"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// replyWord is what an error says about a reply the command did not
// expect: the number, which a bug report needs, and for a refusal its
// meaning. The number alone ("unexpected reply: 52") told an operator
// nothing.
func replyWord(rply uint8) string {
	var why string
	switch rply {
	case control.RplyNAK:
		why = "the daemon refused the request"
	case control.RplyBadReq:
		why = "the daemon does not know this request or refuses its arguments; it may be older than this slinitctl"
	case control.RplyOOM, control.RplyServiceOOM:
		why = "the daemon is out of memory"
	case control.RplyServiceLoadErr, control.RplyServiceLoadErr2, control.RplyServiceDescErr:
		why = "the service description could not be loaded"
	case control.RplyCPVersion:
		why = "the daemon speaks another version of the protocol"
	case control.RplyNoService:
		why = "no such service"
	case control.RplyPinnedStopped:
		why = "the service is pinned stopped"
	case control.RplyPinnedStarted:
		why = "the service is pinned started"
	case control.RplyShuttingDown:
		why = "the system is shutting down"
	case control.RplyNotStopped:
		why = "the service is not stopped"
	case control.RplyManualRefused:
		why = "the service refuses a manual start or stop"
	default:
		return fmt.Sprintf("%d", rply)
	}
	return fmt.Sprintf("%d (%s)", rply, why)
}
