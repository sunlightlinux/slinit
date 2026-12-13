// Package crashguard is how code linked into PID 1 starts a goroutine or arms a
// timer callback, and what happens when one of them panics.
//
// A panic on a goroutine nobody recovers ends the Go runtime: the process
// exits with status 2. For an init that is a kernel panic ("Attempted to
// kill init"), and nothing between the panic and the exit syncs a file
// system. A deferred call on the main goroutine does not help: it sees
// main's panics only.
//
// The policy, by what the goroutine does:
//
//   - Go and AfterFunc are for everything that drives or watches the
//     system: service monitors, timers, the event loop's helpers, the
//     reaper, log readers, watchers, the shutdown path. A panic there goes
//     to the handler main installed (SetHandler), which is the crash path
//     of the main goroutine: a bounded sync, then a reboot or the crash
//     shell. Recovering and carrying on is not an option for these: the
//     panic left a service's state machine half way through a transition
//     (the deferred unlocks ran, so the locks are free and the next caller
//     walks into the broken state), or it ended the one goroutine that
//     would have reported a process's exit. An init that is alive but no
//     longer acts is worse than one that restarts the machine.
//
//   - RecoverServing is for the part of a goroutine that reads one
//     client's request and answers it. A request that panics the code
//     parsing it must not be a way to reboot the machine, so the panic is
//     recovered, logged with its stack (bounded and rate-limited, as the
//     client can repeat it) and counted, and the caller closes that
//     client's connection. That holds only while the panic stayed in the
//     serving code. One that passed through any other package of this
//     module did so inside the service set, with the locks of the state
//     machine held and its data half updated; and one that left a lock of
//     the serving code held blocks whoever takes it next. Either goes to
//     the crash path, like every other goroutine.
//
// Without a handler (anything that is not PID 1: user instances, the
// other binaries, tests) nothing is recovered and a panic ends the
// process with its stack, as it always did.
//
// A guard test (TestNoBareGoroutines) fails on a go statement or a
// time.AfterFunc in a package linked into slinit that does not go through
// here.
package crashguard

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Handler takes over a process that panicked on the goroutine called
// name. It must not return: there is nothing to return to.
type Handler func(name string, value any, stack []byte)

// module is the import path prefix of this module's packages; self is
// this package's.
const (
	module = "github.com/sunlightlinux/slinit/"
	self   = module + "internal/crashguard."
)

// maxStack bounds the stack kept of a panic. The panicking frames come
// first, so what is cut is the far end.
const maxStack = 8 << 10

var (
	handler   atomic.Pointer[Handler]
	logf      atomic.Pointer[func(format string, args ...any)]
	recovered atomic.Uint64
	crashing  atomic.Bool
)

// SetHandler installs the crash path. Called once by main, as PID 1,
// before it starts anything. logf takes the Error lines of recovered
// panics; it may be set again once a logger exists.
func SetHandler(h Handler, log func(format string, args ...any)) {
	handler.Store(&h)
	SetLogf(log)
}

// SetLogf replaces where recovered panics are logged.
func SetLogf(log func(format string, args ...any)) {
	if log == nil {
		logf.Store(nil)
		return
	}
	logf.Store(&log)
}

// Recovered returns how many panics RecoverServing has recovered.
func Recovered() uint64 { return recovered.Load() }

// Go runs fn on a new goroutine. With a handler installed, a panic in fn
// goes to it.
func Go(name string, fn func()) {
	go func() {
		defer guard(name)
		fn()
	}()
}

// Go1 to Go4 are Go for a function taking arguments. Like a go
// statement, and unlike a closure handed to Go, they evaluate the
// function value and its arguments in the calling goroutine.
func Go1[A any](name string, fn func(A), a A) {
	Go(name, func() { fn(a) })
}

func Go2[A, B any](name string, fn func(A, B), a A, b B) {
	Go(name, func() { fn(a, b) })
}

func Go3[A, B, C any](name string, fn func(A, B, C), a A, b B, c C) {
	Go(name, func() { fn(a, b, c) })
}

func Go4[A, B, C, D any](name string, fn func(A, B, C, D), a A, b B, c C, d D) {
	Go(name, func() { fn(a, b, c, d) })
}

// AfterFunc is time.AfterFunc, whose callback runs on a goroutine of its
// own, with the same guard.
func AfterFunc(name string, d time.Duration, fn func()) *time.Timer {
	return time.AfterFunc(d, func() {
		defer guard(name)
		fn()
	})
}

// guard is deferred by every goroutine started here.
func guard(name string) {
	h := handler.Load()
	if h == nil {
		return // not recovered: the panic ends the process, as before
	}
	if v := recover(); v != nil {
		crash(*h, name, v, stack())
	}
}

// crash hands the process to the handler, once: a second goroutine that
// panics while the first is being handled waits for the end with it.
func crash(h Handler, name string, v any, st []byte) {
	if !crashing.CompareAndSwap(false, true) {
		select {}
	}
	h(name, v, st)
	select {}
}

// RecoverServing is deferred around the handling of one client's
// requests:
//
//	func (c *conn) serveRequests() {
//		defer crashguard.RecoverServing("control connection", c.locksFree)
//		...
//	}
//
// After a recovered panic the deferring function returns normally, and
// its caller closes the client's connection.
//
// A panic is recovered only if every frame of this module between the
// panic and the deferring function is in the deferring function's own
// package, and sane (if not nil) then reports that the serving code's own
// locks are free. Otherwise it goes to the handler. Without a handler
// nothing is recovered.
func RecoverServing(name string, sane func() bool) {
	h := handler.Load()
	if h == nil {
		return
	}
	v := recover()
	if v == nil {
		return
	}
	st := stack()
	if foreign := foreignFrame(); foreign != "" {
		crash(*h, name+" (in "+foreign+")", v, st)
	}
	if sane != nil && !sane() {
		crash(*h, name+" (left a lock held)", v, st)
	}
	recovered.Add(1)
	logRecovered(name, v, st)
}

// foreignFrame walks the panicking goroutine's stack from the panic to
// the function that deferred RecoverServing, and returns the first
// function of this module on the way that is not in that function's
// package ("" for none). Standard library frames do not count: an index
// out of range reported by the runtime, or a panic inside encoding/binary
// called by the serving code, is the serving code's.
func foreignFrame() string {
	pc := make([]uintptr, 128)
	// Skip runtime.Callers, foreignFrame and RecoverServing.
	n := runtime.Callers(3, pc)
	frames := runtime.CallersFrames(pc[:n])
	var ours []string
	for {
		f, more := frames.Next()
		if strings.HasPrefix(f.Function, module) && !strings.HasPrefix(f.Function, self) {
			ours = append(ours, f.Function)
		}
		if !more {
			break
		}
	}
	if len(ours) == 0 {
		return ""
	}
	// The outermost frame of the module is the deferring function, or
	// what called it in the same package: serving code by definition.
	serving := pkgOf(ours[len(ours)-1])
	for _, fn := range ours {
		if pkgOf(fn) != serving {
			return fn
		}
	}
	return ""
}

// pkgOf returns the import path of the package of a function name as the
// runtime gives it ("a/b/pkg.(*T).Method.func1" → "a/b/pkg").
func pkgOf(fn string) string {
	slash := strings.LastIndexByte(fn, '/')
	if dot := strings.IndexByte(fn[slash+1:], '.'); dot >= 0 {
		return fn[:slash+1+dot]
	}
	return fn
}

// stack returns the calling goroutine's stack, at most maxStack bytes.
func stack() []byte {
	buf := make([]byte, maxStack)
	return buf[:runtime.Stack(buf, false)]
}

// Recovered panics are logged with their stack logBurst times per
// logWindow; the rest of a window is counted and reported in one line
// when the next begins. A client able to make a request panic can repeat
// it as fast as it connects, and each stack is some kilobytes on the
// console and in the journal.
const (
	logBurst  = 3
	logWindow = time.Minute
)

var logState struct {
	sync.Mutex
	windowStart time.Time
	logged      int
	suppressed  int
}

var now = time.Now

func logRecovered(name string, v any, st []byte) {
	lp := logf.Load()
	if lp == nil {
		return
	}
	log := *lp
	s := &logState
	s.Lock()
	t := now()
	if s.windowStart.IsZero() || t.Sub(s.windowStart) >= logWindow {
		if s.suppressed > 0 {
			defer log("%d more recovered panic(s) not logged in the last %v", s.suppressed, logWindow)
		}
		s.windowStart, s.logged, s.suppressed = t, 0, 0
	}
	if s.logged >= logBurst {
		s.suppressed++
		s.Unlock()
		return
	}
	s.logged++
	s.Unlock()
	log("Recovered a panic in %s, closing its connection: %s\n%s", name, fmt.Sprint(v), st)
}
