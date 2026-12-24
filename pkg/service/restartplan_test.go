package service

import (
	"testing"
	"time"
)

// The plan goes by the same code as the restarts: the curve of
// restart-steps, the window of restart-limit-count, the consecutive limit.
func TestPlanRestarts(t *testing.T) {
	sec := func(n ...int) (out []time.Duration) {
		for _, s := range n {
			out = append(out, time.Duration(s)*time.Second)
		}
		return
	}
	for _, tc := range []struct {
		name  string
		setup func(*ProcessService)
		n     int
		want  []time.Duration
		limit string
	}{
		{"window", func(s *ProcessService) { s.SetRestartDelay(time.Second); s.SetRestartLimits(10*time.Second, 3) },
			10, sec(1, 1, 1), "restart-limit-count"},
		// Asked at 0, 4, 8 and 12 s: the fourth begins a new window.
		{"slow for the window", func(s *ProcessService) { s.SetRestartDelay(4 * time.Second); s.SetRestartLimits(10*time.Second, 3) },
			6, sec(4, 4, 4, 4, 4, 4), ""},
		{"steps and consecutive", func(s *ProcessService) {
			s.SetRestartDelay(time.Second)
			s.SetRestartBackoff(0, 4*time.Second)
			s.SetRestartSteps(2)
			s.SetRestartLimits(10*time.Second, 0)
			s.SetRestartMaxConsecutive(4)
		}, 10, sec(1, 2, 4, 4), "restart-max-consecutive"},
		// A new window takes the linear backoff back.
		{"linear", func(s *ProcessService) {
			s.SetRestartDelay(time.Second)
			s.SetRestartBackoff(4*time.Second, time.Minute)
			s.SetRestartLimits(10*time.Second, 5)
		}, 5, sec(1, 5, 9, 1, 5), ""},
		{"none at all", func(s *ProcessService) { s.SetRestartMaxConsecutive(0) }, 5, nil, "restart-max-consecutive"},
		// stability-sec = 0: every run is stable, and nothing adds up.
		{"always stable", func(s *ProcessService) {
			s.SetRestartDelay(time.Second)
			s.SetRestartBackoff(4*time.Second, time.Minute)
			s.SetRestartLimits(10*time.Second, 0)
			s.SetRestartMaxConsecutive(2)
			s.SetStability(0, true)
		}, 4, sec(1, 1, 1, 1), ""},
	} {
		set, _ := newTestSet()
		s := NewProcessService(set, "p")
		s.SetRestartRandomizedDelay(time.Hour)
		tc.setup(s)
		p := s.PlanRestarts(tc.n, true)
		ok := len(p.Delays) == len(tc.want) && p.Limit == tc.limit
		for i := range tc.want {
			ok = ok && p.Delays[i].Round(time.Millisecond) == tc.want[i]
		}
		if !ok {
			t.Errorf("%s: %+v, want %v and %q", tc.name, p, tc.want, tc.limit)
		}
	}
}
