package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sunlightlinux/slinit/internal/nss"
)

// The per-user service manager: systemd-logind starts user@UID.service
// for a user's first session (of a class that wants one) and for a
// lingering user at boot, and stops it once the user's last session has
// been gone UserStopDelaySec, unless the user lingers. slinit-logind does
// the same with the slinit service user-manager@<uid>, which PID 1
// supervises: an instance of the template the system provides in the
// service file user-manager (a template's file is its base name, as in
// dinit; not "user", which names the directories user mode reads system
// services from), typically running `slinit --user` with run-as = $1.
// Without such a service nothing is started, and nothing changes for a
// system whose users run their instances some other way (turnstile, a
// session's own `slinit -u`): the template's presence is the switch, as
// user@.service's is in systemd.
//
// The calls go through slinitctl, as the power methods' do, without
// waiting for the start (systemd queues the job and answers
// CreateSession at once as well) and off the locks. Those of one user are
// made one at a time, each deciding when it runs whether it is still
// wanted, so a start and a stop cannot reach PID 1 in the wrong order:
// PID 1 queues systemd's jobs in order for the same reason.

// userManagerService is the slinit service of the user's manager.
func userManagerService(uid uint32) string {
	return "user-manager@" + strconv.FormatUint(uint64(uid), 10)
}

// wantsUserManager reports whether a session of the class and type wants
// the user's service manager: systemd's SESSION_CLASS_WANTS_SERVICE_MANAGER
// (an empty class is "user", as CreateSession reads it), after the class
// systemd would have picked for a system user, root among them, who did
// not ask for one (pam_systemd and logind's CreateSession): a background
// session of theirs is background-light, a user session user-light unless
// it is graphical, and root's user-early. slpam always sends a class, so
// that choice is made here, for the manager alone.
func wantsUserManager(class, typ string, uid uint32) bool {
	switch class {
	case "", "user", "user-early", "greeter", "lock-screen", "background":
	default:
		return false
	}
	if uid > systemUIDMax {
		return true
	}
	switch class {
	case "background":
		return false
	case "", "user":
		return uid == 0 || typ == "x11" || typ == "wayland" || typ == "mir"
	}
	return true
}

// slinitctlTimeout bounds one call to PID 1, so a control socket that
// stopped answering does not leave a slinitctl behind per login.
var slinitctlTimeout = 30 * time.Second

// runSlinitctl runs slinitctl with args against the system instance.
// A variable for the tests.
var runSlinitctl = func(args ...string) error {
	bin := slinitctlPath
	if bin == "" {
		p, err := exec.LookPath("slinitctl")
		if err != nil {
			return err
		}
		bin = p
	}
	ctx, cancel := context.WithTimeout(context.Background(), slinitctlTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, append([]string{"--system", "--no-wait"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// userManagers tracks the stops waiting out UserStopDelaySec, so a new
// session of the user calls one off.
type userManagers struct {
	mu    sync.Mutex
	stops map[uint32]*time.Timer
	// calls serialises each user's calls to PID 1 (userLock).
	calls map[uint32]*sync.Mutex
	// failed remembers the users whose start failed, so a system without
	// a user-manager service logs it once per user, not at every login.
	failed map[uint32]bool
	// inflight counts the starts under way and the stops scheduled, so
	// they can be waited for (the tests do).
	inflight sync.WaitGroup
	// retries is the look-up of lingering users not known at start-up
	// (retryLingering).
	retries sync.WaitGroup
	// slots bounds the lingering users' starts in flight
	// (lingerStartSlots); quit, closed by close, lets those still
	// waiting for one go without starting anything.
	slots    chan struct{}
	quit     chan struct{}
	quitOnce sync.Once
	// lingering holds the users with a lingering start queued or
	// running: a repeated SetUserLinger(true) queues none beside it,
	// so one user cannot fill the slots with starts waiting for their
	// own lock.
	lingering map[uint32]bool
}

// lingerStartSlots is how many lingering users' managers are being
// started at once. At start-up every lingering user's manager is
// started, and each start is a slinitctl process and a connection to
// PID 1's control socket; with hundreds of lingering users (set-self-
// linger is anyone's) that was hundreds of processes at once, at boot.
// A start with --no-wait is a fork, an exec and one request, a few
// milliseconds: four overlap those without letting a burst take the
// control socket or the process table. A login's start and every stop
// do not take a slot, so a login never waits behind the lingering
// users; at most behind its own user's call in flight (userLock).
const lingerStartSlots = 4

// queue returns the slots and quit channels, made on first use.
func (um *userManagers) queue() (chan struct{}, chan struct{}) {
	um.mu.Lock()
	defer um.mu.Unlock()
	if um.slots == nil {
		um.slots = make(chan struct{}, lingerStartSlots)
		um.quit = make(chan struct{})
	}
	return um.slots, um.quit
}

// close lets the starts still waiting for a slot end without starting,
// as the daemon exits.
func (um *userManagers) close() {
	_, quit := um.queue()
	um.quitOnce.Do(func() { close(quit) })
}

// untilClosed is a context that close ends.
func (um *userManagers) untilClosed() (context.Context, context.CancelFunc) {
	_, quit := um.queue()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// userLock is the lock a user's calls to PID 1 are made under.
func (um *userManagers) userLock(uid uint32) *sync.Mutex {
	um.mu.Lock()
	defer um.mu.Unlock()
	if um.calls == nil {
		um.calls = map[uint32]*sync.Mutex{}
	}
	l := um.calls[uid]
	if l == nil {
		l = &sync.Mutex{}
		um.calls[uid] = l
	}
	return l
}

// userStillPresent reports whether the user has a session or lingers:
// what keeps their manager.
func userStillPresent(uid uint32, name string) bool {
	sessionMu.Lock()
	busy := userHasOtherSessionsLocked(uid, "")
	sessionMu.Unlock()
	return busy || userLingers(name)
}

// startUserManager starts the user's service manager for a session,
// calling off a stop that was waiting. It may be called with sessionMu
// held; the start itself runs later, under the user's lock, and is
// dropped if by then the user has neither a session nor linger.
func (m *manager) startUserManager(uid uint32, name string) {
	m.startUserManagerAs(uid, name, false)
}

// startLingerManager is startUserManager for a lingering user, without a
// session: it waits for one of lingerStartSlots first.
func (m *manager) startLingerManager(uid uint32, name string) {
	m.startUserManagerAs(uid, name, true)
}

func (m *manager) startUserManagerAs(uid uint32, name string, linger bool) {
	um := &m.userMgrs
	um.mu.Lock()
	if t := um.stops[uid]; t != nil {
		if t.Stop() {
			um.inflight.Done()
		}
		delete(um.stops, uid)
	}
	if linger {
		if um.lingering[uid] {
			um.mu.Unlock()
			return // the one queued or running starts it
		}
		if um.lingering == nil {
			um.lingering = map[uint32]bool{}
		}
		um.lingering[uid] = true
	}
	um.inflight.Add(1)
	um.mu.Unlock()
	go func() {
		defer um.inflight.Done()
		if linger {
			defer func() {
				um.mu.Lock()
				delete(um.lingering, uid)
				um.mu.Unlock()
			}()
			// The slot before the user's lock: a login of this user
			// must not wait for the slot behind this start.
			slots, quit := um.queue()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-quit:
				return
			}
			// select picks at random when both are ready: a slot freed
			// after close must not start anything.
			select {
			case <-quit:
				return
			default:
			}
		}
		l := um.userLock(uid)
		l.Lock()
		defer l.Unlock()
		if !userStillPresent(uid, name) {
			return
		}
		err := runSlinitctl("start", userManagerService(uid))
		um.mu.Lock()
		defer um.mu.Unlock()
		if err == nil {
			delete(um.failed, uid)
			return
		}
		if !um.failed[uid] {
			if um.failed == nil {
				um.failed = map[uint32]bool{}
			}
			um.failed[uid] = true
			fmt.Fprintf(os.Stderr, "slinit-logind: no service manager for uid %d (%s): %v\n",
				uid, userManagerService(uid), err)
		}
	}()
}

// userStopDelay is how long a user with no session is kept: the user's
// record's stopDelayUSec over UserStopDelaySec=, as in systemd; negative
// is infinity.
func (m *manager) userStopDelay(uid uint32, name string) time.Duration {
	return loadUserRecord(name, uid).stopDelay(m.buttonCfg().UserStopDelay)
}

// userLastSessionGoneLocked is what a user's last session ending, or
// linger ending with no session, does to the user, as systemd's
// user_may_gc decides: a lingering user stays; anyone else is kept,
// "closing", for UserStopDelaySec — for good with infinity, not at all
// with 0 — and then removed, their service manager stopped. Called with
// sessionMu held.
func (m *manager) userLastSessionGoneLocked(uid uint32, name string) {
	if userLingers(name) {
		return
	}
	if m.userStopDelay(uid, name) == 0 {
		m.dropUserLocked(uid)
	}
	m.userManagerLastSessionGone(uid, name)
}

// dropUserLocked removes a user with no session left: the record, the
// compat record and the D-Bus object, with UserRemoved. Called with
// sessionMu held.
func (m *manager) dropUserLocked(uid uint32) {
	if !fileExists(userFile(uid)) {
		return
	}
	_ = os.Remove(compatUserFile(uid)) // before our own, as endSession does
	_ = os.Remove(userFile(uid))
	userRecords.forget(userFile(uid))
	if m.conn != nil {
		m.unregisterUserObject(uid)
	}
}

// ensureLingerUserLocked adds a lingering user who has no record yet, as
// systemd-logind adds every lingering user at startup and on
// enable-linger: the record, the D-Bus object (UserNew) and, once the
// caller refreshes, the compat record. Called with sessionMu held.
func (m *manager) ensureLingerUserLocked(uid uint32, name, runtime string) {
	if fileExists(userFile(uid)) {
		return
	}
	rec := UserRecord{
		UID:         uid,
		Name:        name,
		Slice:       fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice", uid),
		RuntimePath: runtime,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339Nano),
		CreatedMono: monotonicUSec(),
	}
	if writeJSONAtomic(userFile(uid), rec) != nil {
		return
	}
	if m.conn != nil {
		m.registerUserObject(rec)
	}
}

// userManagerLastSessionGone schedules the stop of the user's manager
// for UserStopDelaySec from now, as systemd garbage-collects a user with
// no session left, and with it the removal of the user; a lingering
// user keeps both, and "infinity" keeps them for every user. When the
// delay runs out the user must still have no session and not linger.
// Called with sessionMu held.
func (m *manager) userManagerLastSessionGone(uid uint32, name string) {
	delay := m.userStopDelay(uid, name)
	if delay < 0 || userLingers(name) {
		return
	}
	um := &m.userMgrs
	um.mu.Lock()
	defer um.mu.Unlock()
	if t := um.stops[uid]; t != nil && t.Stop() {
		um.inflight.Done()
	}
	if um.stops == nil {
		um.stops = map[uint32]*time.Timer{}
	}
	um.inflight.Add(1)
	var t *time.Timer
	t = time.AfterFunc(delay, func() {
		defer um.inflight.Done()
		um.mu.Lock()
		if um.stops[uid] != t {
			um.mu.Unlock()
			return // called off, or replaced
		}
		delete(um.stops, uid)
		um.mu.Unlock()
		m.stopUserManager(uid, name, false)
	})
	um.stops[uid] = t
}

// stopUserManager removes a user with no session left and stops their
// service manager, under the user's lock. A lingering user keeps both,
// except when they are being terminated.
func (m *manager) stopUserManager(uid uint32, name string, terminate bool) {
	um := &m.userMgrs
	l := um.userLock(uid)
	l.Lock()
	defer l.Unlock()
	sessionMu.Lock()
	gone := !userHasOtherSessionsLocked(uid, "") && (terminate || !userLingers(name))
	if gone {
		m.dropUserLocked(uid)
	}
	sessionMu.Unlock()
	if !gone {
		return
	}
	if err := runSlinitctl("stop", userManagerService(uid)); err != nil {
		if noSuchService(err, userManagerService(uid)) {
			return
		}
		um.mu.Lock()
		quiet := um.failed[uid]
		um.mu.Unlock()
		if !quiet {
			fmt.Fprintf(os.Stderr, "slinit-logind: stopping %s: %v\n", userManagerService(uid), err)
		}
	}
}

// noSuchService reports whether err, of runSlinitctl, says that there is no
// such service. For the stop of a manager that is a system without the
// template, which is no error: um.failed covers a user whose start was tried,
// but none was for one who had only light sessions (wantsUserManager), or
// when slinit-logind has been restarted since.
func noSuchService(err error, name string) bool {
	return strings.Contains(err.Error(), "service '"+name+"' not found")
}

// terminateUser is systemd's user_stop(force): every session of the user
// ends, and their service manager with them, at once, whatever
// UserStopDelaySec says and whether or not they linger. Ending the
// sessions alone left a lingering user's services running, or all of them
// with UserStopDelaySec=infinity. Linger itself is kept, as in systemd:
// the next boot, login or enable-linger starts the manager again.
func (m *manager) terminateUser(uid uint32) {
	for _, rec := range loadSessionRecords() {
		if rec.UserID == uid {
			_ = m.terminateSession(rec.ID)
		}
	}
	name := lookupUsername(uid)
	um := &m.userMgrs
	um.mu.Lock()
	if t := um.stops[uid]; t != nil && t.Stop() {
		um.inflight.Done()
	}
	delete(um.stops, uid)
	um.inflight.Add(1)
	um.mu.Unlock()
	go func() {
		defer um.inflight.Done()
		m.stopUserManager(uid, name, true)
	}()
}

// userRuntimeRoot holds the users' runtime directories; a variable for
// the tests.
var userRuntimeRoot = "/run/user"

// lookupLingerUID is a lingering user's uid by name; a variable for the
// tests. A local user is found whatever libc does, and one name it has no
// answer for leaves time for the others.
var lookupLingerUID = func(ctx context.Context, name string) (uint32, bool) {
	if uid, ok := passwdFileUID(name); ok {
		return uid, true
	}
	ctx, cancel := context.WithTimeout(ctx, lingerNameWait)
	defer cancel()
	u, err := nss.User(ctx, name)
	if err != nil {
		return 0, false
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	return uint32(uid), err == nil
}

// lookupLingerFile is the user a linger file is of.
func lookupLingerFile(ctx context.Context, file string) (uid uint32, name string, ok bool) {
	for _, name := range lingerNames(file) {
		if uid, ok := lookupLingerUID(ctx, name); ok {
			return uid, name, true
		}
	}
	return 0, "", false
}

// startLingeringUserManagers starts the managers of the users who
// linger, as systemd-logind does at startup, with the runtime directory
// their sessions would have made. Every user is added first and the
// records refreshed once: a refresh rewrites every sessionless user's
// record, so one per user made start-up quadratic in them, before the
// bus name was taken.
func (m *manager) startLingeringUserManagers() {
	type lingerer struct {
		uid  uint32
		name string
	}
	var users []lingerer
	var unknown []string
	alive, stop := m.userMgrs.untilClosed()
	defer stop()
	ctx, cancel := context.WithTimeout(alive, lingerLookupWait)
	defer cancel()
	seen, known := map[string]bool{}, map[uint32]bool{}
	for _, d := range lingerDirs {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			file := e.Name()
			if seen[file] {
				continue
			}
			seen[file] = true
			uid, name, ok := lookupLingerFile(ctx, file)
			if !ok {
				unknown = append(unknown, file)
				continue
			}
			if known[uid] {
				continue // under the older file name too
			}
			known[uid] = true
			users = append(users, lingerer{uid, name})
		}
	}
	sessionMu.Lock()
	for _, u := range users {
		m.addLingerUserLocked(u.uid, u.name)
	}
	// A user left from before a restart with neither a session nor
	// linger (closing when the daemon stopped) is closing again, for a
	// full UserStopDelaySec: the time already spent is not known.
	for _, u := range loadUserRecords() {
		if !userHasOtherSessionsLocked(u.UID, "") && !userLingers(u.Name) {
			m.userLastSessionGoneLocked(u.UID, u.Name)
		}
	}
	m.refreshActiveLocked()
	sessionMu.Unlock()
	for _, u := range users {
		m.startLingerManager(u.uid, u.name)
	}
	if len(unknown) > 0 {
		m.userMgrs.retries.Go(func() { m.retryLingering(unknown) })
	}
}

// lingerLookupWait bounds the look-ups of the lingering users at start-up,
// all of them: the bus name is taken after them.
const lingerLookupWait = 5 * time.Second

// lingerNameWait bounds one of them.
const lingerNameWait = time.Second

// lingerRetries is when lingering users nobody knew at start-up are looked
// up again: who comes from LDAP or sssd is not known before the network, or
// sssd, is up. systemd-logind is ordered after nss-user-lookup.target. A
// variable for the tests.
var lingerRetries = []time.Duration{5 * time.Second, 10 * time.Second, 15 * time.Second, 30 * time.Second,
	time.Minute, 2 * time.Minute, 5 * time.Minute}

// retryLingering starts the managers of lingering users who were not known
// yet, once they are, until lingerRetries ends or close is called.
func (m *manager) retryLingering(files []string) {
	alive, stop := m.userMgrs.untilClosed()
	defer stop()
	for _, d := range lingerRetries {
		t := time.NewTimer(d)
		select {
		case <-t.C:
		case <-alive.Done():
			t.Stop()
			return
		}
		ctx, cancel := context.WithTimeout(alive, d+lingerLookupWait)
		files = slices.DeleteFunc(files, func(file string) bool {
			if uid, name, ok := lookupLingerFile(ctx, file); ok {
				m.startLingerUserManager(uid, name)
				return true
			}
			return !lingerFileExists(file)
		})
		cancel()
		if len(files) == 0 || alive.Err() != nil {
			return
		}
	}
	fmt.Fprintf(os.Stderr, "slinit-logind: no such user, though set to linger: %s\n", strings.Join(files, ", "))
}

// startLingerUserManager starts the manager of a user who lingers, with
// the runtime directory their first session would have made (systemd's
// user_start makes it the same way, through user-runtime-dir@): for one
// user, on enable-linger.
func (m *manager) startLingerUserManager(uid uint32, name string) {
	sessionMu.Lock()
	if !userLingers(name) { // not any more
		sessionMu.Unlock()
		return
	}
	m.addLingerUserLocked(uid, name)
	m.refreshActiveLocked()
	sessionMu.Unlock()
	m.startLingerManager(uid, name)
}

// addLingerUserLocked makes a lingering user's runtime directory and
// adds the user; the caller refreshes the records. Called with
// sessionMu held.
func (m *manager) addLingerUserLocked(uid uint32, name string) {
	_ = os.MkdirAll(userRuntimeRoot, 0o755)
	runtime := filepath.Join(userRuntimeRoot, strconv.FormatUint(uint64(uid), 10))
	rtSize, rtInodes := m.runtimeDirLimits()
	makeRuntimeDir(runtime, uid, !fileExists(userFile(uid)), rtSize, rtInodes)
	m.ensureLingerUserLocked(uid, name, runtime)
}
