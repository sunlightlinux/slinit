package control

import "fmt"

// ReplyWord is what an error says about a reply the command did not
// expect: the number, which a bug report needs, and for a refusal its
// meaning. The number alone ("unexpected reply: 52") told an operator
// nothing.
func ReplyWord(rply uint8) string {
	var why string
	switch rply {
	case RplyNAK:
		why = "the daemon refused the request"
	case RplyBadReq:
		why = "the daemon does not know this request or refuses its arguments; it may be older than this program"
	case RplyOOM, RplyServiceOOM:
		why = "the daemon is out of memory"
	case RplyServiceLoadErr, RplyServiceLoadErr2, RplyServiceDescErr:
		why = "the service description could not be loaded"
	case RplyCPVersion:
		why = "the daemon speaks another version of the protocol"
	case RplyNoService:
		why = "no such service"
	case RplyPinnedStopped:
		why = "the service is pinned stopped"
	case RplyPinnedStarted:
		why = "the service is pinned started"
	case RplyShuttingDown:
		why = "the system is shutting down"
	case RplyNotStopped:
		why = "the service is not stopped"
	case RplyManualRefused:
		why = "the service refuses a manual start or stop"
	default:
		return fmt.Sprintf("%d", rply)
	}
	return fmt.Sprintf("%d (%s)", rply, why)
}
