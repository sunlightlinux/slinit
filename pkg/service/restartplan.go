package service

import "time"

// RestartPlan is what a service's settings do with a run that fails at
// once, every time: the wait before each automatic restart, and the limit
// that ends them.
type RestartPlan struct {
	// Delays are the times between one start and the next, the first
	// restart's first, without the random part.
	Delays []time.Duration
	// Limit is the setting that refuses the restart after the last of
	// Delays, or "" if none did within the number asked for.
	Limit string
}

// PlanRestarts goes through up to n restarts of s, which is not to be a
// service of a running set: it uses up the counts. The clock is a made-up
// one, everything else the code that restarts services. upAtOnce: the
// service counts as started once its process runs, so that with
// stability-sec = 0 even a run that fails at once was stable.
func (s *ProcessService) PlanRestarts(n int, upAtOnce bool) RestartPlan {
	var p RestartPlan
	s.restartRandomizedDelay = 0
	after, ever := s.stableAfter()
	stable := upAtOnce && ever && after == 0
	now := time.Unix(1<<30, 0) // any time but 0, which is long before the first window
	for len(p.Delays) < n {
		if stable {
			s.resetRestartCounts()
		}
		if s.atConsecutiveLimit() {
			p.Limit = "restart-max-consecutive"
			break
		}
		if !s.withinRestartLimit(now) {
			p.Limit = "restart-limit-count"
			break
		}
		s.consecutiveRestarts++
		d := s.nextRestartDelay()
		p.Delays = append(p.Delays, d)
		now = now.Add(d)
	}
	return p
}
