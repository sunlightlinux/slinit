package service

// Services can be set up to start and stop each other without end: one
// with always-chain that conflicts with what it chains to, one that
// restarts and conflicts with its own dependency. Where a process has to
// start or end in between, each step is a turn of its own and the restart
// limits apply. Services with no process (internal, triggered, a scripted
// one without commands) take no time and have no restart limit: all of it
// happened in one drain of the queues, which never ran empty, and slinit
// answered nothing any more, a shutdown request included.
//
// Such a loop starts some service again and again, so the starts of each
// are counted for as long as the queues are drained without a pause, and
// one too many fails.

// maxStartsInDrain is how often one service may be started in one drain
// of the queues. A sound setup needs few: on-failure, on-success and
// upholds stop at onFailureBurst each, and random sets of up to 59 services
// that settle came to 16 at most.
const maxStartsInDrain = 50

// startsTooOften counts a start, and reports whether it is one too many.
// Caller holds queueMu.
func (sr *ServiceRecord) startsTooOften() bool {
	if sr.drainOfStarts != sr.services.drain {
		sr.drainOfStarts, sr.startsInDrain = sr.services.drain, 0
	}
	if sr.startsInDrain < maxStartsInDrain {
		sr.startsInDrain++
		return false
	}
	sr.services.logger.Error("Service '%s': started %d times in a row without a pause, not starting it again: "+
		"services that stop and start each other (conflicts, always-chain, restart) go round in a loop",
		sr.serviceName, maxStartsInDrain)
	return true
}
