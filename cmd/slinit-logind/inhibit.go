package main

import (
	"errors"
	"fmt"
	"math"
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

// replyFDError is the refusal for a replyFD that failed.
func replyFDError(err error, what string) *dbus.Error {
	if errors.Is(err, dbusservice.ErrTooManyUnsent) {
		return dbus.NewError("org.freedesktop.DBus.Error.LimitsExceeded",
			[]any{what + ": " + err.Error()})
	}
	return errnoError(err, what)
}

// inhibitDelayMax caps how long a sleep waits for delay locks to clear.
// systemd's InhibitDelayMaxSec default is 5s and screen lockers are
// written against it, so matching the number means a locker that expects
// to have five seconds gets five seconds.
const inhibitDelayMax = 5 * time.Second

// defaultInhibitorsMax and defaultSessionsMax are systemd's
// InhibitorsMax= and SessionsMax= defaults; logind.conf may change them.
const (
	defaultInhibitorsMax = 8192
	defaultSessionsMax   = 8192
)

// inhibitorsFDCap is a ceiling on InhibitorsMax= that the descriptor
// limit sets. Each lock costs a pipe and a goroutine here, and anyone
// may take a delay lock, so without one a user could run slinit-logind
// out of descriptors. Unlimited until capInhibitorsToFDs.
var inhibitorsFDCap uint64 = math.MaxUint64

// capInhibitorsToFDs sets inhibitorsFDCap to a quarter of the descriptor
// limit. systemd's 8192 comes with logind's LimitNOFILE=524288; under
// the kernel's default 4096 the locks alone would use every descriptor,
// and logind at EMFILE starts no session. Called once from main.
func capInhibitorsToFDs() {
	var rl unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_NOFILE, &rl) != nil {
		return
	}
	inhibitorsFDCap = rl.Cur / 4
}

var errTooManyInhibitors = errors.New("maximum number of inhibitors reached")

// tooManyUserInhibitors is errTooManyInhibitors for one user, who has n.
type tooManyUserInhibitors struct {
	uid uint32
	n   uint64
}

func (e tooManyUserInhibitors) Error() string {
	return fmt.Sprintf("User %d holds %d inhibitors, the rest are for other users, refusing further inhibitors.", e.uid, e.n)
}

func (e tooManyUserInhibitors) Is(target error) bool { return target == errTooManyInhibitors }

// tooManyInhibitors is errTooManyInhibitors with systemd's message,
// which names the limit.
type tooManyInhibitors struct{ limit uint64 }

func (e tooManyInhibitors) Error() string {
	return fmt.Sprintf("Maximum number of inhibitors (%d) reached, refusing further inhibitors.", e.limit)
}

func (e tooManyInhibitors) Is(target error) bool { return target == errTooManyInhibitors }

type inhibitor struct {
	ID   uint32
	What string // colon-separated list, e.g. "sleep:idle"
	Who  string
	Why  string
	Mode string // "block" or "delay"
	UID  uint32
	PID  uint32
	// PIDFDID is the taker's pidfd inode when the lock was taken
	// (SessionRecord.LeaderPIDFDID says why).
	PIDFDID uint64
	// Since is when the lock was taken (Varlink ListInhibitors).
	Since time.Time

	// stateSize is the size of its state file, 0 when it has none
	// (inhibitStoreBudgetPerUID). Guarded by the registry's mu.
	stateSize int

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
	// max is InhibitorsMax= as configured; limit() is what holds.
	max uint64
	// dirfd is the store the locks are persisted in (inhibitstore.go),
	// -1 when there is none and locks are pipes held in memory.
	dirfd int
	// stored is each uid's saved state in bytes, and overBudget the uids
	// told they reached inhibitStoreBudgetPerUID (inhibitstore.go).
	stored     map[uint32]int
	overBudget map[uint32]bool
	// storeFailing says that the last lock to be saved could not be, and
	// that the log has it.
	storeFailing bool
	// onChange, when set, hears of each lock taken or let go, with its
	// mode (watchInhibitors).
	onChange func(mode string)
}

// changed tells onChange that a lock of mode came or went.
func (r *inhibitRegistry) changed(mode string) {
	r.mu.Lock()
	f := r.onChange
	r.mu.Unlock()
	if f != nil {
		f(mode)
	}
}

func newInhibitRegistry() *inhibitRegistry {
	return &inhibitRegistry{m: map[uint32]*inhibitor{}, max: defaultInhibitorsMax, dirfd: -1}
}

// setMax applies InhibitorsMax=. Lowering it below the locks held keeps
// them, as systemd does, and refuses new ones until enough are released.
func (r *inhibitRegistry) setMax(n uint64) {
	r.mu.Lock()
	r.max = n
	r.mu.Unlock()
}

// limit is the cap in force: InhibitorsMax=, or the descriptor ceiling
// when that is lower.
func (r *inhibitRegistry) limit() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.limitLocked()
}

func (r *inhibitRegistry) limitLocked() uint64 {
	return min(r.max, inhibitorsFDCap)
}

// checkInhibitArgs refuses a class or mode systemd does not define.
//
// A what naming no class ("", ":") is refused, as systemd's
// inhibit_what_from_string <= 0: it would be a lock on nothing, granted
// without a polkit question since there is no class to ask about.
func checkInhibitArgs(what, mode string) error {
	classes := 0
	for _, tok := range strings.Split(what, ":") {
		if tok == "" {
			continue
		}
		if _, ok := inhibitWhats[tok]; !ok {
			return fmt.Errorf("unknown inhibitor class %q", tok)
		}
		classes++
	}
	if classes == 0 {
		return fmt.Errorf("Invalid what specification %q", what)
	}
	if mode != "block" && mode != "block-weak" && mode != "delay" {
		return fmt.Errorf("mode must be block, block-weak or delay, got %q", mode)
	}
	return nil
}

// userFullLocked says whether the last quarter of the locks, all that is
// left, is not for uid, who holds n: half of all there may be, or more.
// Anyone may take a delay lock, and one user's could be all of them; a
// program that forgets to let go of its locks is enough. The next user's
// screen locker then got none, and the machine slept unlocked. Until so
// few are left a user may hold as many as they like, and root always.
func (r *inhibitRegistry) userFullLocked(uid uint32, limit uint64) (n uint64, full bool) {
	if uid == 0 || uint64(len(r.m)) < limit-limit/4 {
		return 0, false
	}
	for _, in := range r.m {
		if in.UID == uid {
			n++
		}
	}
	return n, n >= limit-limit/2
}

// add registers a lock and returns the client's end of its FIFO (of a
// pipe, with no store), which the caller owns: Inhibit hands a replyFD
// of it back over D-Bus and closes it.
func (r *inhibitRegistry) add(what, who, why, mode string, uid, pid uint32) (*os.File, *inhibitor, error) {
	return r.addFor(what, who, why, mode, uid, callerProc{pid: pid})
}

// addFor is add for a holder that may be held by a pidfd.
func (r *inhibitRegistry) addFor(what, who, why, mode string, uid uint32, p callerProc) (*os.File, *inhibitor, error) {
	if err := checkInhibitArgs(what, mode); err != nil {
		return nil, nil, err
	}
	clientEnd, in, err := r.addChecked(what, who, why, mode, uid, p)
	if err == nil {
		r.changed(mode)
	}
	return clientEnd, in, err
}

func (r *inhibitRegistry) addChecked(what, who, why, mode string, uid uint32, p callerProc) (*os.File, *inhibitor, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit := r.limitLocked(); uint64(len(r.m)) >= limit {
		return nil, nil, tooManyInhibitors{limit}
	} else if n, full := r.userFullLocked(uid, limit); full {
		return nil, nil, tooManyUserInhibitors{uid, n}
	}
	// An id no lock holds, reloaded ones included (systemd's loop over
	// inhibit_counter).
	r.next++
	for r.next == 0 || r.m[r.next] != nil {
		r.next++
	}
	in := &inhibitor{
		ID: r.next, What: what, Who: who, Why: why, Mode: mode,
		UID: uid, PID: p.pid, PIDFDID: p.pidfdID(), Since: time.Now(),
	}
	// Persisted when there is a store and the state fits its user's
	// budget; otherwise a pipe held in memory.
	var data []byte
	persist := false
	if r.dirfd >= 0 {
		var err error
		data, err = encodeState(in)
		persist = err == nil && r.fitsBudgetLocked(uid, len(data))
	}
	var clientEnd *os.File
	var err error
	if persist {
		in.ourEnd, clientEnd, err = r.openFIFOLocked(in.ID)
		if err != nil {
			// A full /run: the lock matters more than its outliving us.
			r.storeFailedLocked(in.ID, err)
			persist = false
		}
	}
	if !persist {
		in.ourEnd, clientEnd, err = os.Pipe()
	}
	if err != nil {
		return nil, nil, err
	}
	if persist {
		// As systemd's inhibitor_save: a lock whose state could not be
		// written still holds, it just will not survive a restart.
		if err := r.saveLocked(in, data); err != nil {
			r.storeFailedLocked(in.ID, err)
		} else {
			r.storeFailing = false
			r.chargeLocked(in, len(data))
		}
	}
	r.m[in.ID] = in

	// Watch for the client letting go.
	go r.waitRelease(in)

	return clientEnd, in, nil
}

// waitRelease blocks until the client closes its end, then deregisters.
// A client that writes into the pipe instead of closing it is not
// releasing anything: only a hangup or an error ends the lock. What it
// writes is left in the pipe, as systemd-logind leaves it, so that such a
// client stops once the pipe is full; reading it kept the daemon busy for
// as long as the client went on. (The descriptor does not block: a client
// that tries again and again still costs a wake-up each time.)
//
// The wait goes through the runtime poller (os.Pipe's ends are in it):
// a raw poll(2) on Fd() held an OS thread per lock, and anyone may take
// a delay lock.
func (r *inhibitRegistry) waitRelease(in *inhibitor) {
	rc, err := in.ourEnd.SyscallConn()
	if err != nil {
		return // closed by remove
	}
	released := false
	// No events asked for: a hangup and an error are always told.
	hungUp := func(fd uintptr, timeout int) bool {
		p := []unix.PollFd{{Fd: int32(fd)}}
		n, err := unix.Poll(p, timeout)
		for err == unix.EINTR {
			n, err = unix.Poll(p, timeout)
		}
		return err != nil || n > 0
	}
	err = rc.Read(func(fd uintptr) bool {
		released = hungUp(fd, 0)
		return released
	})
	if !released && err != nil {
		// Our end was closed, by remove or by a test's crash: the lock's
		// saved state is not ours to delete, and Control does not run
		// this. Or the poller did not take the descriptor (no watches
		// left): the client holds the lock all the same, so wait for it
		// here, at the price of a thread.
		_ = rc.Control(func(fd uintptr) { released = hungUp(fd, -1) })
	}
	if released {
		r.remove(in.ID)
	}
}

func (r *inhibitRegistry) remove(id uint32) {
	r.mu.Lock()
	in := r.m[id]
	delete(r.m, id)
	if in != nil {
		r.unlinkLocked(id)
		if in.stateSize > 0 {
			r.stored[in.UID] -= in.stateSize
			if r.stored[in.UID] <= 0 {
				delete(r.stored, in.UID)
			}
		}
	}
	r.mu.Unlock()
	if in != nil {
		_ = in.ourEnd.Close()
		r.changed(in.Mode)
	}
}

// inhibitEmitHook, when set, runs between computing the values and
// queueing them (tests).
var inhibitEmitHook func()

// watchInhibitors emits PropertiesChanged for BlockInhibited,
// BlockWeakInhibited or DelayInhibited, with NCurrentInhibitors, as a
// lock is taken or let go, as systemd's bus_manager_send_inhibited_change
// does (it names BlockInhibited for a block-weak lock too; the property
// that changed is the one named here). They were declared as changing
// without notice, so a desktop showing "suspend is inhibited" had to
// poll for it.
func (m *manager) watchInhibitors() {
	m.inhibitors.mu.Lock()
	m.inhibitors.onChange = func(mode string) {
		if m.conn == nil {
			return
		}
		// The values are read and queued under one lock, as busProps
		// does for the other objects: two changes racing must not end
		// on the older value. The registry's own lock is not held.
		m.inhibitEmitMu.Lock()
		defer m.inhibitEmitMu.Unlock()
		name := map[string]string{"block": "BlockInhibited", "block-weak": "BlockWeakInhibited", "delay": "DelayInhibited"}[mode]
		changed := map[string]dbus.Variant{
			name:                 dbus.MakeVariant(m.inhibitors.inhibitedClasses(mode)),
			"NCurrentInhibitors": dbus.MakeVariant(uint64(len(m.inhibitors.list()))),
		}
		if inhibitEmitHook != nil {
			inhibitEmitHook()
		}
		_ = m.emit(dbus.ObjectPath(objPath), "org.freedesktop.DBus.Properties.PropertiesChanged", iface,
			changed, []string{})
	}
	m.inhibitors.mu.Unlock()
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
		if (in.Mode == "block" || in.Mode == "block-weak") && in.blocks(what) {
			return in
		}
	}
	return nil
}

// handleInhibitedBy is the block lock on a handle-* class that holds a
// key or the lid back, or nil. As systemd's manager_is_inhibited with
// MANAGER_IS_INHIBITED_IGNORE_INACTIVE, a lock counts only while its
// holder is in the foreground session, or in no session at all: a
// desktop that took handle-lid-switch to handle the lid itself stops
// holding it back once another user has switched to their own session,
// where it used to leave the lid handled by nobody. An empty class (the
// Secure Attention Key, which no lock holds back) is never inhibited.
func (m *manager) handleInhibitedBy(class string) *inhibitor {
	if class == "" {
		return nil
	}
	// A holder is looked up when the check runs, as systemd does, but
	// once per check: what decides is its pid and pidfd id, and every
	// lookup reads each session record and /proc/PID/cgroup. Without
	// this a user with thousands of handle-lid-switch locks (polkit
	// lets an inactive local user take them) cost thousands of such
	// lookups a second while the lid is shut.
	type holder struct {
		pid   uint32
		pidfd uint64
	}
	inactive := map[holder]bool{}
	for _, in := range m.inhibitors.list() {
		if (in.Mode != "block" && in.Mode != "block-weak") || !in.blocks(class) {
			continue
		}
		h := holder{in.PID, in.PIDFDID}
		if inactive[h] {
			continue
		}
		if holderActive(in) {
			return in
		}
		inactive[h] = true
	}
	return nil
}

// holderActive is inhibitorHolderActive; a variable so the tests can
// count the holders resolved.
var holderActive = inhibitorHolderActive

// inhibitorHolderActive is systemd's pidref_is_active_session for the
// process that took the lock. Unknown (pid 0) is not active, as systemd
// refuses an unset pid; a holder in no session is active on every seat;
// a pid reused since names someone else, and the holder, gone, is in no
// session.
func inhibitorHolderActive(in *inhibitor) bool {
	if in.PID == 0 {
		return false
	}
	gone := func() bool { return in.PIDFDID != 0 && pidfdID(in.PID) != in.PIDFDID }
	if gone() {
		return true
	}
	rec := SessionRecord{}
	if _, led := findSessionByLeaderLocked(in.PID); led != nil {
		rec = *led
	} else if id := findSessionByCgroup(in.PID); id == "" || !readJSON(sessionFile(id), &rec) {
		return true
	}
	// Asked again: what was found by the pid was the holder's only then.
	return sessionIsActive(rec) || gone()
}

// blockedFor is the strongest block lock on what that applies to a call
// from uid, as systemd 257's manager_is_inhibited with uid_to_ignore: a
// block-weak lock its own user holds does not stop that user. strong
// says the lock is a plain block (which wins over a weak one).
func (r *inhibitRegistry) blockedFor(what string, uid uint32) (offending *inhibitor, strong bool) {
	for _, in := range r.list() {
		if !in.blocks(what) {
			continue
		}
		switch in.Mode {
		case "block":
			return in, true
		case "block-weak":
			if in.UID != uid && offending == nil {
				offending = in
			}
		}
	}
	return offending, false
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
