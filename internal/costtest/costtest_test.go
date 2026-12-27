package costtest

import (
	"testing"
	"time"
)

var sink int

func spin(steps int) {
	for i := range steps {
		sink += i
	}
}

// The limit the tests use, 9, lies between what linear work measures and
// what quadratic work does.
func TestRatioTellsLinearFromQuadratic(t *testing.T) {
	const n, limit = 1000, 9
	linear := Ratio(limit, n, func(n int) time.Duration {
		return Time(func() { spin(1000 * n) })
	})
	quadratic := Ratio(limit, n, func(n int) time.Duration {
		return Time(func() { spin(n * n) })
	})
	t.Logf("linear %.1f, quadratic %.1f", linear, quadratic)
	if linear > limit {
		t.Errorf("4 times linear work measured %.1f times", linear)
	}
	if quadratic <= limit {
		t.Errorf("4 times quadratic work measured %.1f times", quadratic)
	}
}

// A sleep costs nothing: what else the machine does while the thread waits
// for a CPU is not measured.
func TestTimeCountsNoWaiting(t *testing.T) {
	if d := Time(func() { time.Sleep(200 * time.Millisecond) }); d > 100*time.Millisecond {
		t.Errorf("a sleep of 200ms measured %v", d)
	}
}
