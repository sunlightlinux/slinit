package journal

import (
	"sync"
	"time"
)

// Hurry tells a goroutine that sends lines of output with EmitHurry that
// somebody waits for it. The zero value is ready to use.
type Hurry struct {
	mu    sync.Mutex
	ch    chan struct{}
	until time.Time
	on    bool
}

// Begin says that all sends together may wait for d more at most. A wait for
// a turn ends at once. Later calls change nothing.
func (h *Hurry) Begin(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.on {
		return
	}
	h.on, h.until = true, time.Now().Add(d)
	if h.ch == nil {
		h.ch = make(chan struct{})
	}
	close(h.ch)
}

// begun is closed by Begin; nil, which never is, for a nil h.
func (h *Hurry) begun() <-chan struct{} {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ch == nil {
		h.ch = make(chan struct{})
	}
	return h.ch
}

// hurrying reports whether h has begun.
func (h *Hurry) hurrying() bool {
	select {
	case <-h.begun():
		return true
	default:
		return false
	}
}

// hurryRetry is how often sendHurry tries again.
const hurryRetry = 200 * time.Microsecond
