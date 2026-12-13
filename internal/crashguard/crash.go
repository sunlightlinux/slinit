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
//   - Serving is for the part of a goroutine that reads one client's
//     request and answers it, where the client may be anyone and the
//     request changes nothing: the read-only control socket and the
//     metrics endpoint. A request that panics the code parsing it must
//     not be a way to reboot the machine, so the panic is recovered,
//     logged with its stack (bounded and rate-limited, as the client can
//     repeat it) and counted, and the caller closes that client's
//     connection. That holds only while the panic stayed in the serving
//     code. One that passed through any other package of this module did
//     so inside the service set, with the locks of the state machine
//     held and its data half updated; it goes to the crash path, like
//     every other goroutine. The control socket is not served this way:
//     its peer is root, and its handlers change the service set in
//     several steps (a reload moves handles, then runs the queues), so a
//     panic in one of them is a crash too.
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

// Recovered returns how many panics Serving has recovered.
func Recovered() uint64 { return recovered.Load() }

// Go runs fn on a new goroutine. With a handler installed, a panic in fn
// goes to it.
func Go(name string, fn func()) {
	go func() {
		defer Guard(name)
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
		defer Guard(name)
		fn()
	})
}

// Guard is deferred by every goroutine started here. Code of this module
// that runs on a goroutine it did not start (a callback the standard
// library calls on one of its own: exec.Cmd.Cancel, an io.Writer given
// to os/exec) defers it itself, first thing:
//
//	cmd.Cancel = func() error {
//		defer crashguard.Guard("hook cancel")
//		...
//	}
func Guard(name string) {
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

// Serving guards the handling of one client's requests. It is called in
// a defer statement, and what it returns is deferred:
//
//	func serveReadOnly(conn net.Conn) {
//		defer crashguard.Serving("a read-only control connection")()
//		...
//	}
//
// After a recovered panic the deferring function returns normally, and
// its caller closes the client's connection.
//
// A panic is recovered only if every function of this module on the
// panicking goroutine's stack is in the package of the function that
// called Serving. Otherwise it goes to the handler. Without a handler
// nothing is recovered.
//
// The deferred unlocks of the serving code have run by then, so what it
// locks while answering it must unlock by defer: a lock left held by a
// recovered panic blocks every later client, and nothing here can tell
// such a lock from one another goroutine is holding for a while.
func Serving(name string) func() {
	// Here, not in the deferred function: this runs in the function
	// that serves, the deferred one under whatever panicked.
	serving := ""
	if pc, _, _, ok := runtime.Caller(1); ok {
		if f := runtime.FuncForPC(pc); f != nil {
			serving = pkgOf(f.Name())
		}
	}
	return func() {
		h := handler.Load()
		if h == nil {
			return
		}
		v := recover()
		if v == nil {
			return
		}
		st := stack()
		if foreign := foreignFrame(serving); foreign != "" {
			crash(*h, name+" (in "+foreign+")", v, st)
		}
		recovered.Add(1)
		logRecovered(name, v, st)
	}
}

// foreignFrame walks the whole stack of the panicking goroutine and
// returns the first function of this module on it that is not in the
// serving package ("" for none; the package unknown: whatever is first).
// Standard library frames do not count: an index out of range reported by
// the runtime, or a panic inside encoding/binary called by the serving
// code, is the serving code's. The whole stack, however deep: a panic at
// the bottom of a recursion in another package is the case the rule is
// for, and what called the serving function counts as well.
func foreignFrame(serving string) string {
	pc := make([]uintptr, 256)
	n := runtime.Callers(0, pc)
	for n == len(pc) {
		pc = make([]uintptr, 2*len(pc))
		n = runtime.Callers(0, pc)
	}
	frames := runtime.CallersFrames(pc[:n])
	for {
		f, more := frames.Next()
		if strings.HasPrefix(f.Function, module) && !strings.HasPrefix(f.Function, self) &&
			(serving == "" || pkgOf(f.Function) != serving) {
			return f.Function
		}
		if !more {
			return ""
		}
	}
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
