package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// What the loader takes is no cycle here: a wants: with a before: on the
// same service, or with the other's after:. A loop of either kind alone is.
func TestDetectCyclesWants(t *testing.T) {
	old := stderr
	defer func() { stderr = old }()
	for _, c := range []struct {
		ab, also, ba service.DependencyType // a's two edges on b, then b's on a
		cycles       int
	}{
		{service.DepSoft, service.DepSoft, service.DepAfter, 0},
		{service.DepSoft, service.DepBefore, service.DepAfter, 0},
		{service.DepSoft, service.DepSoft, service.DepSoft, 1},
		{service.DepSoft, service.DepSoft, service.DepRegular, 1},
		{service.DepWaitsFor, service.DepSoft, service.DepAfter, 1},
	} {
		var out bytes.Buffer
		stderr = util.EscapeWriter{W: &out}
		set := service.NewServiceSet(logging.New(logging.LevelError))
		a, b := service.NewInternalService(set, "a"), service.NewInternalService(set, "b")
		if c.also == service.DepBefore {
			b.Record().AddDep(a, service.DepBefore)
		}
		a.Record().AddDep(b, c.ab)
		b.Record().AddDep(a, c.ba)
		if got := detectCycles([]service.Service{a, b}); got != c.cycles {
			t.Errorf("a %v b, b %v a: %d cycles, want %d (%s)", c.ab, c.ba, got, c.cycles, strings.TrimSpace(out.String()))
		}
		if n := checkDepthLimits([]service.Service{a, b}); n != 0 {
			t.Errorf("a %v b, b %v a: %d depth errors", c.ab, c.ba, n)
		}
	}
}
