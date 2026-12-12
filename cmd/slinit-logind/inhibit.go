package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// Inhibitor locks, the login1 half of making suspend safe.
//
// A client calls Inhibit(what, who, why, mode) and gets a file
// descriptor back. The lock lasts until that descriptor is closed, which
// is the whole protocol — there is no Release method. Two modes:
//
//   - "block" refuses the operation outright. A video player holds one
//     so the machine does not suspend mid-film.
//   - "delay" asks for time before the operation. A screen locker holds
//     one, and on PrepareForSleep(true) it locks the screen and then
//     closes the fd to say it is done. This is why closure has to be
//     detected per-suspend rather than per-session: the locker re-takes
//     the lock after every wake.
//
// Until now Inhibit() returned a pipe whose write end was closed
// immediately, so the fd was at EOF before the client saw it. That
// satisfied code which checks the call succeeded and nothing else: no
// registry, no enforcement, and ListInhibitors always empty.

// inhibitWhats are the operation classes systemd defines. Unknown
// tokens are rejected rather than silently ignored, so a typo in a
// client surfaces instead of producing a lock that guards nothing.
var inhibitWhats = map[string]struct{}{
	"shutdown": {}, "sleep": {}, "idle": {},
	"handle-power-key": {}, "handle-suspend-key": {},
	"handle-hibernate-key": {}, "handle-lid-switch": {},
	"handle-reboot-key": {},
}

// inhibitStringMax bounds each of Inhibit's strings.
const inhibitStringMax = 4096

// fdSendGrace is how long a replyFD descriptor that no reply has picked
// up keeps its file: a call that wanted no reply, a method that failed
// after taking one. A reply that has picked it up keeps it until it is
// written, however long that takes (dbusservice.CloseWhenSent). A
// variable for the tests.
var fdSendGrace = 30 * time.Second

// replyFDMax is how many reply descriptors may be waiting to be sent.
// On a bus that reads there are a handful at most: a compositor starting
// up takes a few dozen devices, one call after another, and each reply
// is out before the next call is read. Behind a bus daemon that has
// stopped reading, a controller calling TakeDevice then ReleaseDevice
// over and over would add a descriptor and a goroutine waiting to write
// each time, up to the descriptor limit, at which the daemon starts no
// session. 256 is several times what a healthy system needs and a
// quarter of the lowest limit the daemon runs under (1024). A variable
// for the tests, whose descriptors no bus takes.
var replyFDMax = 256

// replyFD returns a descriptor for a method reply: a duplicate of f's,
// closed once the reply carrying it has been written. godbus sends a
// reply's descriptors by number after the method has returned, and
// leaves them open — sd-bus closes them for you, godbus does not — so
// handing it f's own would let whoever closes f meanwhile — a
// ReleaseDevice, a controller leaving the bus — close it first, and the
// kernel could give that number to another file, which would then be
// what the client receives. The duplicate belongs to the reply alone.
// Call it while f cannot be closed under you.
//
// It fails with dbusservice.ErrTooManyUnsent when replyFDMax replies'
// descriptors already wait on a bus that is not reading; the call is
// then refused (replyFDError) and takes nothing.
func replyFD(f *os.File) (dbus.UnixFD, error) {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := dbusservice.CloseWhenSent(fd, fdSendGrace, replyFDMax); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return dbus.UnixFD(fd), nil
}

// replyFDError is the refusal for a replyFD that failed for the bound,
// and nil for any other failure, which each caller answers as it did.
func replyFDError(err error) *dbus.Error {
	if errors.Is(err, dbusservice.ErrTooManyUnsent) {
		return dbus.NewError("org.freedesktop.DBus.Error.LimitsExceeded",
			[]any{err.Error()})
	}
	return nil
}

// inhibitDelayMax caps how long a sleep waits for delay locks to clear.
// systemd's InhibitDelayMaxSec default is 5s and screen lockers are
// written against it, so matching the number means a locker that expects
// to have five seconds gets five seconds.
const inhibitDelayMax = 5 * time.Second

// inhibitorsMax caps the locks held at once, as systemd's InhibitorsMax
// (8192) does. Each costs a pipe and a goroutine here, and anyone may
// take a delay lock, so without a cap one user could run slinit-logind
// out of descriptors.
var inhibitorsMax = 8192

// capInhibitorsToFDs lowers inhibitorsMax to a quarter of the
// descriptor limit. systemd's 8192 comes with logind's
// LimitNOFILE=524288; under the kernel's default 4096 the locks alone
// would use every descriptor, and logind at EMFILE starts no session.
// Called once from main.
func capInhibitorsToFDs() {
	var rl unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_NOFILE, &rl) != nil {
		return
	}
	if n := rl.Cur / 4; n < uint64(inhibitorsMax) {
		inhibitorsMax = int(n)
	}
}

var errTooManyInhibitors = errors.New("maximum number of inhibitors reached")

type inhibitor struct {
	ID   uint32
	What string // colon-separated list, e.g. "sleep:idle"
	Who  string
	Why  string
	Mode string // "block" or "delay"
	UID  uint32
	PID  uint32

	// ourEnd is the read end of the pipe. The client holds the write
	// end; when it closes, poll reports POLLHUP here.
	ourEnd *os.File
}

// blocks reports whether this lock covers the given operation class.
func (in *inhibitor) blocks(what string) bool {
	for _, tok := range strings.Split(in.What, ":") {
		if tok == what {
			return true
		}
	}
	return false
}

type inhibitRegistry struct {
	mu   sync.Mutex
	next uint32
	m    map[uint32]*inhibitor
}

func newInhibitRegistry() *inhibitRegistry {
	return &inhibitRegistry{m: map[uint32]*inhibitor{}}
}

// add registers a lock and returns the client's end of its pipe, which
// the caller owns: Inhibit hands a replyFD of it back over D-Bus and
// closes it.
func (r *inhibitRegistry) add(what, who, why, mode string, uid, pid uint32) (*os.File, *inhibitor, error) {
	for _, tok := range strings.Split(what, ":") {
		if tok == "" {
			continue
		}
		if _, ok := inhibitWhats[tok]; !ok {
			return nil, nil, fmt.Errorf("unknown inhibitor class %q", tok)
		}
	}
	if mode != "block" && mode != "delay" {
		return nil, nil, fmt.Errorf("mode must be block or delay, got %q", mode)
	}

	ourEnd, clientEnd, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}

	r.mu.Lock()
	if len(r.m) >= inhibitorsMax {
		r.mu.Unlock()
		ourEnd.Close()
		clientEnd.Close()
		return nil, nil, errTooManyInhibitors
	}
	r.next++
	in := &inhibitor{
		ID: r.next, What: what, Who: who, Why: why, Mode: mode,
		UID: uid, PID: pid, ourEnd: ourEnd,
	}
	r.m[in.ID] = in
	r.mu.Unlock()

	// Watch for the client letting go.
	go r.waitRelease(in)

	return clientEnd, in, nil
}

// waitRelease blocks until the client closes its end, then deregisters.
// A client that writes into the pipe instead of closing it is not
// releasing anything, so bytes are read and discarded; only a hangup or
// an error ends the lock.
//
// The read goes through the runtime poller (os.Pipe's ends are in it):
// a raw poll(2) on Fd() held an OS thread per lock, and anyone may take
// a delay lock.
func (r *inhibitRegistry) waitRelease(in *inhibitor) {
	buf := make([]byte, 64)
	for {
		if _, err := in.ourEnd.Read(buf); err != nil {
			break // io.EOF once every write end is closed
		}
		// Data, not a release. Keep waiting.
	}
	r.remove(in.ID)
}

func (r *inhibitRegistry) remove(id uint32) {
	r.mu.Lock()
	in := r.m[id]
	delete(r.m, id)
	r.mu.Unlock()
	if in != nil {
		_ = in.ourEnd.Close()
	}
}

// list returns the current locks, ordered by id so output is stable.
func (r *inhibitRegistry) list() []*inhibitor {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*inhibitor, 0, len(r.m))
	for _, in := range r.m {
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// blockedBy returns the first block-mode lock covering `what`, or nil.
// First rather than all: the error message names one holder, which is
// what an operator needs to go and close.
func (r *inhibitRegistry) blockedBy(what string) *inhibitor {
	for _, in := range r.list() {
		if in.Mode == "block" && in.blocks(what) {
			return in
		}
	}
	return nil
}

// delayCount counts delay-mode locks covering `what` — how many holders
// still have to let go before the operation may proceed.
func (r *inhibitRegistry) delayCount(what string) int {
	n := 0
	for _, in := range r.list() {
		if in.Mode == "delay" && in.blocks(what) {
			n++
		}
	}
	return n
}

// waitForDelays blocks until every delay lock on `what` is released or
// `max` elapses, reporting whether the wait timed out.
//
// Timing out and proceeding is deliberate: a locker that crashed while
// holding a delay lock must not keep a laptop awake with its lid shut.
// systemd makes the same choice with InhibitDelayMaxSec.
func (r *inhibitRegistry) waitForDelays(what string, max time.Duration) (timedOut bool) {
	deadline := time.Now().Add(max)
	for r.delayCount(what) > 0 {
		if !time.Now().Before(deadline) {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

// inhibitedClasses returns the colon-separated list of classes locked in
// the given mode, which is the shape the BlockInhibited and
// DelayInhibited properties take.
func (r *inhibitRegistry) inhibitedClasses(mode string) string {
	seen := map[string]bool{}
	for _, in := range r.list() {
		if in.Mode != mode {
			continue
		}
		for _, tok := range strings.Split(in.What, ":") {
			if tok != "" {
				seen[tok] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for tok := range seen {
		out = append(out, tok)
	}
	sort.Strings(out)
	return strings.Join(out, ":")
}
