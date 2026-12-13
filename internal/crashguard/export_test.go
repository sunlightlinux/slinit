package crashguard

import "time"

const (
	LogBurst  = logBurst
	LogWindow = logWindow
	MaxStack  = maxStack
)

var Stack = stack

// SetNow replaces the clock of the log's rate limit.
func SetNow(f func() time.Time) { now = f }

// Reset undoes SetHandler and what the tests' panics left behind.
func Reset() {
	handler.Store(nil)
	logf.Store(nil)
	crashing.Store(false)
	recovered.Store(0)
	logState.Lock()
	logState.windowStart, logState.logged, logState.suppressed = time.Time{}, 0, 0
	logState.Unlock()
	now = time.Now
}
