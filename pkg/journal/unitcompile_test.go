package journal

import (
	"strings"
	"testing"
	"time"
)

// CompileUnits bounds the -u names a request may carry and classifies
// each once. A request with thousands of glob patterns kept a PID 1 core
// busy for seconds: every pattern was re-classified and path.Match run
// against every buffered event.
func TestCompileUnitsLimits(t *testing.T) {
	ok := QueryFilter{Units: []string{"sshd.service", "getty@*", "cron"}}
	if err := ok.CompileUnits(); err != nil {
		t.Fatalf("ordinary names refused: %v", err)
	}
	many := make([]string, MaxUnitNames+1)
	for i := range many {
		many[i] = "u"
	}
	for name, units := range map[string][]string{
		"too many":    many,
		"too long":    {strings.Repeat("a", MaxUnitNameLen+1)},
		"bad pattern": {"getty@[tty"},
	} {
		f := QueryFilter{Units: units}
		if err := f.CompileUnits(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	at := QueryFilter{Units: many[:MaxUnitNames]}
	if err := at.CompileUnits(); err != nil {
		t.Errorf("%d names refused: %v", MaxUnitNames, err)
	}
}

// The cost of matching a buffered event against the -u names must not
// grow with the number of patterns: a unit is judged once per query.
// Ratio of 4n patterns to n, not an absolute time.
func TestUnitMatchCostIndependentOfPatterns(t *testing.T) {
	buf := NewEventBuffer(4096)
	unit := strings.Repeat("a", 200)
	for i := 0; i < 4096; i++ {
		buf.Push(&Event{Ts: int64(i + 1), Unit: unit, Msg: "m"})
	}
	run := func(n int) time.Duration {
		units := make([]string, n)
		for i := range units {
			units[i] = "a*a*a*b" + strings.Repeat("?", i%8)
		}
		f := QueryFilter{MinPriority: -1, Units: units}
		if err := f.CompileUnits(); err != nil {
			t.Fatal(err)
		}
		best := time.Duration(1 << 62)
		for r := 0; r < 5; r++ {
			start := time.Now()
			if evs, _ := buf.Query(f, 0); len(evs) != 0 {
				t.Fatalf("%d events matched", len(evs))
			}
			best = min(best, time.Since(start))
		}
		return best
	}
	small, large := run(MaxUnitNames/4), run(MaxUnitNames)
	if ratio := float64(large) / float64(small); ratio > 2.5 {
		t.Errorf("%d patterns took %v, %d took %v: ratio %.1f, want about 1",
			MaxUnitNames/4, small, MaxUnitNames, large, ratio)
	}
}
