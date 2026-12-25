package unixsock

import (
	"sync"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// threads runs functions that may take long in the kernel, each on a thread
// of its own and at most max at once, in the whole process. The others wait
// for their turn.
type threads struct {
	max int

	mu    sync.Mutex
	n     int
	queue []func()
}

// Descriptors and sockets are apart, so that the ones do not keep the others
// from being closed.
var (
	receivedCloses = threads{max: 64}
	socketCloses   = threads{max: 64}
)

func (t *threads) run(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.n >= t.max {
		t.queue = append(t.queue, f)
		return
	}
	t.n++
	crashguard.Go("unixsock.threads", func() { t.work(f) })
}

func (t *threads) work(f func()) {
	for f != nil {
		f()
		f = t.next()
	}
}

// next is the function whose turn it is, or nil for a thread to end.
func (t *threads) next() func() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.queue) == 0 {
		t.queue = nil
		t.n--
		return nil
	}
	f := t.queue[0]
	t.queue[0] = nil
	t.queue = t.queue[1:]
	return f
}

// idle reports whether nothing runs or waits.
func (t *threads) idle() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n == 0
}
