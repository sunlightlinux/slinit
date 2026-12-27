package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// Caller authorization.
//
// slinit-logind used to check no caller at all: PowerOff, KillUser and the
// rest trusted whoever the bus let through, so the D-Bus policy was the only
// barrier, and a policy wide enough for a desktop session would have let any
// local user power the machine off or kill another user's processes.
//
// Most calls follow the rules systemd-logind applies when built without
// polkit (src/shared/bus-polkit.c, src/login/logind-*-dbus.c at
// 87da7901bb): a call is allowed from root, or from its "good user" — the
// owner of the session or the user it acts on — and denied otherwise. A few
// calls carry their own rule (TakeControl, the device calls, ReleaseSession,
// the VT switches); they say so where they are. The VT switches and the
// power and sleep calls ask polkitd (mayChvt, authorizePower).

// noGoodUser marks a call only root may make.
const noGoodUser int64 = -1

// senderUID resolves the uid behind a bus name. A variable so tests can stand
// in for the bus daemon.
var senderUID = func(m *manager, sender dbus.Sender) (uint32, error) {
	return m.callerUIDOf(sender)
}

func errAccessDenied(format string, args ...any) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.AccessDenied",
		[]any{fmt.Sprintf(format, args...)})
}

// authorize allows the call from root or from goodUser. A caller whose uid
// cannot be learnt is refused: failing open here is what this file exists to
// stop.
func (m *manager) authorize(sender dbus.Sender, goodUser int64, what string) *dbus.Error {
	uid, err := senderUID(m, sender)
	if err != nil {
		m.dbgf("%s: refused %s, uid unknown: %v", what, sender, err)
		return errAccessDenied("%s: cannot identify the caller", what)
	}
	if uid == 0 || (goodUser >= 0 && int64(uid) == goodUser) {
		return nil
	}
	m.dbgf("%s: refused uid %d (%s)", what, uid, sender)
	return errAccessDenied("%s: access denied", what)
}

// The polkit actions systemd-logind asks about for managing sessions,
// users and seats, and for linger. Their defaults are auth_admin_keep
// (set-self-linger: yes), so without a rule of the site's they allow no
// one root and the owner did not already have.
const (
	manageAction        = "org.freedesktop.login1.manage"
	lockSessionsAction  = "org.freedesktop.login1.lock-sessions"
	setSelfLingerAction = "org.freedesktop.login1.set-self-linger"
	setUserLingerAction = "org.freedesktop.login1.set-user-linger"
)

// authorizeManage is authorize, then polkit: root and goodUser pass as
// they always have; anyone else is asked of polkitd about action, with
// systemd's details (session, uid, username, seat, verb) so that a site
// rule can tell the calls apart — let a helpdesk group terminate
// sessions, say, or no one unlock another's. Without polkitd it is
// authorize's answer.
func (m *manager) authorizeManage(sender dbus.Sender, goodUser int64, action string, details map[string]string, what string, interactive bool) *dbus.Error {
	uid, err := senderUID(m, sender)
	if err != nil {
		m.dbgf("%s: refused %s, uid unknown: %v", what, sender, err)
		return errAccessDenied("%s: cannot identify the caller", what)
	}
	if uid == 0 || (goodUser >= 0 && int64(uid) == goodUser) {
		return nil
	}
	if m.polkit != nil {
		ok, challenge, perr := m.polkit.CheckUID(sender, uid, action, details, interactive)
		switch {
		case errors.Is(perr, polkit.ErrTooManyWaiting):
			return polkit.Refusal(perr, action)
		case perr != nil:
			m.dbgf("%s: polkitd not asked (%v)", what, perr)
		case ok:
			return nil
		case challenge:
			return polkit.ErrInteractiveAuthRequired(action)
		}
	}
	m.dbgf("%s: refused uid %d (%s)", what, uid, sender)
	return errAccessDenied("%s: access denied", what)
}

// errNoAnswer is the refusal of a call polkitd was not asked about, or did
// not answer (err).
func errNoAnswer(err error, action, what string) *dbus.Error {
	if errors.Is(err, polkit.ErrTooManyWaiting) {
		return polkit.Refusal(err, action)
	}
	return errAccessDenied("%s: access denied, polkitd did not answer", what)
}

// authorizeSessionVerb decides a call on session id by its owner, root,
// or polkit's action with the session's details.
func (m *manager) authorizeSessionVerb(sender dbus.Sender, id, action, verb, what string, interactive bool) *dbus.Error {
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	if err := m.authorizeManage(sender, int64(rec.UserID), action, map[string]string{
		"session": id, "uid": strconv.FormatUint(uint64(rec.UserID), 10),
		"username": rec.UserName, "verb": verb,
	}, what, interactive); err != nil {
		return err
	}
	_, err := sessionStill(rec)
	return err
}

// sessionStill reads rec's session again after polkit has answered, which
// can take as long as its prompt: the answer was about that session, and is
// no good for another user's under the same id, nor for none.
func sessionStill(rec SessionRecord) (SessionRecord, *dbus.Error) {
	var now SessionRecord
	if !readJSON(sessionFile(rec.ID), &now) || now.UserID != rec.UserID || now.CreatedAt != rec.CreatedAt {
		return SessionRecord{}, errNoSuchSession(rec.ID)
	}
	return now, nil
}

// authorizeUserVerb is the same for a user.
func (m *manager) authorizeUserVerb(sender dbus.Sender, uid uint32, verb, what string, interactive bool) *dbus.Error {
	err := m.authorizeManage(sender, int64(uid), manageAction, map[string]string{
		"uid": strconv.FormatUint(uint64(uid), 10), "username": lookupUsername(uid), "verb": verb,
	}, what, interactive)
	if err == nil && interactive {
		_, err = m.namedUser(sender, uid) // may have gone while polkit prompted
	}
	return err
}

// mayPower is the one rule for the power and sleep calls, used both by
// the actions and by the Can* probes that predict them, so the two cannot
// disagree.
//
// Root may make every one of them. Beyond root, the rule is polkit's
// default for org.freedesktop.login1, which is what lets a desktop user
// press Power Off: power-off, reboot, suspend and hibernate are allow_active
// = yes, and so are their -multiple-sessions forms, so the user of the
// active local session may make them whoever else is logged in. halt is
// auth_admin_keep even for the active session, and so is every
// -ignore-inhibit form; there is no authentication agent here, so those
// stay root's. "Active" is polkit's sense, judged on the session of the
// calling process: local (it has a seat, and is not remote) and the
// foreground session of that seat.
//
// Everything this cannot establish is a refusal: an unknown caller, a
// process in no session or in someone else's, a seat whose foreground
// cannot be read.
func (m *manager) mayPower(sender dbus.Sender, what string) *dbus.Error {
	return m.mayPowerLocks(sender, what, true)
}

// authorizeCancel decides CancelScheduledShutdown: the shutdown's plain
// polkit action, no -multiple-sessions or -ignore-inhibit form and no
// inhibitor check in the built-in rule either, as systemd's
// method_cancel_scheduled_shutdown.
func (m *manager) authorizeCancel(sender dbus.Sender, what string, interactive bool) *dbus.Error {
	if what == "kexec" || what == "soft-reboot" {
		what = "reboot"
	}
	uid, err := senderUID(m, sender)
	rule, ok := powerRules[what]
	if err == nil && uid != 0 && m.polkit != nil && ok {
		granted, challenge, perr := m.polkit.CheckUID(sender, uid, rule.action, nil, interactive)
		if perr != nil && !polkit.Absent(perr) {
			m.dbgf("%s: refused, polkitd failed (%v)", what, perr)
			return errNoAnswer(perr, rule.action, what)
		}
		if perr == nil {
			if granted {
				return nil
			}
			if challenge {
				return polkit.ErrInteractiveAuthRequired(rule.action)
			}
			return errAccessDenied("%s: access denied", what)
		}
	}
	return m.mayPowerLocks(sender, what, false)
}

// mayPowerLocks is mayPower; checkLocks false leaves block locks out.
func (m *manager) mayPowerLocks(sender dbus.Sender, what string, checkLocks bool) *dbus.Error {
	uid, err := senderUID(m, sender)
	if err != nil {
		m.dbgf("%s: refused %s, uid unknown: %v", what, sender, err)
		return errAccessDenied("%s: cannot identify the caller", what)
	}
	if uid == 0 {
		return nil // block locks were judged first (checkBlockLocks)
	}
	rule, ok := powerRules[what]
	if !ok || !rule.activeMay {
		m.dbgf("%s: refused uid %d, root only", what, uid)
		return errAccessDenied("%s: access denied", what)
	}
	if checkLocks && m.inhibitors != nil {
		if in, _ := m.inhibitors.blockedFor(rule.class, uid); in != nil {
			m.dbgf("%s: refused uid %d, blocked by %q", what, uid, in.Who)
			return errAccessDenied("%s: blocked by an inhibitor held by %s", what, util.EscapeLine(in.Who))
		}
	}
	if id, why := m.callerActiveLocalSession(sender, uid); id == "" {
		m.dbgf("%s: refused uid %d: %s", what, uid, why)
		return errAccessDenied("%s: access denied", what)
	}
	return nil
}

// chvtAction is polkit's action for switching VTs.
const chvtAction = "org.freedesktop.login1.chvt"

// mayChvt is the rule for the calls that switch the VT of seat:
// ActivateSession, ActivateSessionOnSeat, Session.Activate,
// Seat.ActivateSession and Seat.SwitchTo. systemd checks polkit's
// org.freedesktop.login1.chvt for each, whose default is allow_active =
// yes and auth_admin_keep otherwise. They used to be open to anyone, so
// an ssh user could flip the console, or bring their own inactive local
// session to the front and so gain the active session's power rights.
//
// Root may. So may the user of the session in the foreground of seat,
// judged as mayPower judges it, which is who switches VTs on a desktop:
// GDM's daemon runs as root, and the compositor and the greeter run in
// the active session. Anyone else is polkit's to decide, with a prompt
// if interactive; without polkitd the answer is no.
func (m *manager) mayChvt(sender dbus.Sender, seat, what string, interactive bool) *dbus.Error {
	uid, err := senderUID(m, sender)
	if err != nil {
		m.dbgf("%s: refused %s, uid unknown: %v", what, sender, err)
		return errAccessDenied("%s: cannot identify the caller", what)
	}
	if uid == 0 {
		return nil
	}
	id, why := m.callerActiveLocalSession(sender, uid)
	if id != "" {
		var rec SessionRecord
		if readJSON(sessionFile(id), &rec) && rec.SeatID == seat {
			return nil
		}
		why = "caller's session is on another seat"
	}
	if m.polkit == nil {
		m.dbgf("%s: refused uid %d: %s", what, uid, why)
		return errAccessDenied("%s: access denied", what)
	}
	if err := m.polkit.Authorize(sender, chvtAction, map[string]string{"seat": seat}, interactive); err != nil {
		m.dbgf("%s: refused uid %d: %s, and polkit: %s", what, uid, why, err.Name)
		return err
	}
	return nil
}

// powerRules maps each power and sleep call to the inhibitor class that
// can block it, to polkit's allow_active for it, and to the polkit action
// systemd-logind asks about (logind-action.c): hybrid sleep and
// suspend-then-hibernate are "hibernate" there too, and Sleep, which picks
// suspend here, is "suspend".
type powerRule struct {
	class     string
	activeMay bool
	action    string
}

var powerRules = map[string]powerRule{
	"poweroff":             {"shutdown", true, "org.freedesktop.login1.power-off"},
	"reboot":               {"shutdown", true, "org.freedesktop.login1.reboot"},
	"halt":                 {"shutdown", false, "org.freedesktop.login1.halt"},
	"Suspend":              {"sleep", true, "org.freedesktop.login1.suspend"},
	"Hibernate":            {"sleep", true, "org.freedesktop.login1.hibernate"},
	"HybridSleep":          {"sleep", true, "org.freedesktop.login1.hibernate"},
	"SuspendThenHibernate": {"sleep", true, "org.freedesktop.login1.hibernate"},
	"Sleep":                {"sleep", true, "org.freedesktop.login1.suspend"},
}

// powerActions lists every polkit action the power and sleep calls may
// ask about: each one's plain, -multiple-sessions and -ignore-inhibit
// forms. The policy file declares exactly these, chvt and
// set-reboot-to-firmware-setup.
func powerActions() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range powerRules {
		for _, a := range []string{r.action, r.action + "-multiple-sessions", r.action + "-ignore-inhibit"} {
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out
}

// sdLogindInteractive is systemd's flag for "an agent may prompt" in the
// flags of the *WithFlags calls (login-util.h); the older calls pass it
// as their boolean.
const sdLogindInteractive uint64 = 1 << 63

// The public flags of the *WithFlags calls (login-util.h).
const (
	sdLogindRootCheckInhibitors     uint64 = 1 << 0
	sdLogindRebootViaKexec          uint64 = 1 << 1
	sdLogindSoftReboot              uint64 = 1 << 2
	sdLogindSoftRebootIfNextrootSet uint64 = 1 << 3
	sdLogindSkipInhibitors          uint64 = 1 << 4
	sdLogindFlagsPublic                    = sdLogindRootCheckInhibitors | sdLogindRebootViaKexec |
		sdLogindSoftReboot | sdLogindSoftRebootIfNextrootSet | sdLogindSkipInhibitors
)

// inhibitorLikeClasses are the session classes systemd counts when it asks
// whether other users are logged in (SESSION_CLASS_IS_INHIBITOR_LIKE): a
// greeter, a lock screen or a background session is not someone to warn.
var inhibitorLikeClasses = map[string]bool{
	"user": true, "user-early": true, "user-light": true, "user-early-light": true,
}

// otherUsersLoggedIn says whether someone other than uid has a session
// that counts, which makes a power call the -multiple-sessions action.
func otherUsersLoggedIn(uid uint32) bool {
	for _, rec := range loadSessionRecords() {
		class := rec.Class
		if class == "" {
			class = "user"
		}
		if inhibitorLikeClasses[class] && rec.UserID != uid {
			return true
		}
	}
	return false
}

// powerQuestions are the polkit actions a power call is decided by, as
// systemd-logind asks them (manager_verify_shutdown_creds): the
// -multiple-sessions form when other users are logged in, the
// -ignore-inhibit form when a block lock covers the call, and the plain
// action when neither.
func (m *manager) powerQuestions(uid uint32, rule powerRule) (multiple, blocked bool) {
	multiple = otherUsersLoggedIn(uid)
	if m.inhibitors != nil {
		in, _ := m.inhibitors.blockedFor(rule.class, uid)
		blocked = in != nil
	}
	return multiple, blocked
}

// authorizePower decides a power or sleep call. Root may make every one,
// as before. Anyone else is polkitd's to decide, on the actions systemd
// asks about, so that a rule an administrator writes (no reboot for these
// users, or suspend without asking) applies here as it does under
// systemd-logind. When polkitd is not on the bus (polkit.Absent) the
// decision is mayPower's, which is polkit's default rule built in, so a
// machine without polkit keeps its power menu; any other failure of
// polkitd's refuses, as systemd's bus_verify_polkit_async does, or a
// prompt left to time out would grant what the rule asks a password for.
//
// A block lock refuses the operation outright, for root too, unless the
// caller set SD_LOGIND_SKIP_INHIBITORS (skipInhibit): then root may go
// ahead and anyone else needs polkit's -ignore-inhibit action. That is
// systemd 257's rule ("logind now always obeys block inhibitor locks");
// before, root ignored block locks and polkit was asked to override one
// whether or not the caller meant to.
func (m *manager) authorizePower(sender dbus.Sender, what string, interactive, skipInhibit bool) *dbus.Error {
	return m.authorizePowerWith(sender, what, interactive, skipInhibit, false)
}

// authorizePowerWith is authorizePower; rootCheck is
// SD_LOGIND_ROOT_CHECK_INHIBITORS, which makes a block-weak lock refuse
// root too.
func (m *manager) authorizePowerWith(sender dbus.Sender, what string, interactive, skipInhibit, rootCheck bool) *dbus.Error {
	if what == "kexec" || what == "soft-reboot" {
		what = "reboot" // polkit's reboot actions, as systemd's HANDLE_KEXEC/SOFT_REBOOT
	}
	if isVarlinkSender(sender) {
		// polkitd is asked about bus names; it cannot be asked about a
		// Varlink peer, and a name nobody owns reads as polkitd being
		// absent, which would hand the decision to the built-in rule.
		// So a Varlink caller is root or nobody (io.systemd.Shutdown).
		if uid, err := senderUID(m, sender); err != nil || uid != 0 {
			return errAccessDenied("%s: access denied, over Varlink to root only", what)
		}
	}
	if err := m.checkBlockLocks(sender, what, skipInhibit, rootCheck); err != nil {
		return err
	}
	uid, err := senderUID(m, sender)
	if err != nil || uid == 0 || m.polkit == nil {
		return m.mayPower(sender, what)
	}
	rule, ok := powerRules[what]
	if !ok {
		return m.mayPower(sender, what)
	}
	// The questions are asked again after each round of answers: polkitd
	// may take as long as its prompt, and a block lock taken or a user
	// logged in meanwhile changes what has to be allowed. systemd re-runs
	// the method from the top on each reply. An action granted is not
	// asked twice, so this ends after at most three.
	granted := map[string]bool{}
	for {
		if len(granted) > 0 {
			if err := m.checkBlockLocks(sender, what, skipInhibit, rootCheck); err != nil {
				return err
			}
		}
		multiple, blocked := m.powerQuestions(uid, rule)
		var asks []string
		if multiple {
			asks = append(asks, rule.action+"-multiple-sessions")
		}
		if blocked {
			asks = append(asks, rule.action+"-ignore-inhibit")
		}
		if len(asks) == 0 && len(granted) == 0 {
			asks = append(asks, rule.action)
		}
		asks = slices.DeleteFunc(asks, func(a string) bool { return granted[a] })
		if len(asks) == 0 {
			return nil
		}
		for _, action := range asks {
			ok, challenge, err := m.polkit.CheckUID(sender, uid, action, nil, interactive)
			if err != nil {
				if !polkit.Absent(err) {
					m.dbgf("%s: refused, polkitd failed on %s (%v)", what, action, err)
					return errNoAnswer(err, action, what)
				}
				m.dbgf("%s: polkitd not there (%v), built-in rule decides", what, err)
				return m.mayPower(sender, what)
			}
			if ok {
				granted[action] = true
				continue
			}
			m.dbgf("%s: refused uid %d by polkit on %s", what, uid, action)
			if challenge {
				return polkit.ErrInteractiveAuthRequired(action)
			}
			if action == rule.action+"-ignore-inhibit" {
				return dbus.NewError("org.freedesktop.login1.BlockedByInhibitorLock",
					[]any{"Operation denied due to active block inhibitor"})
			}
			return errAccessDenied("%s: access denied", what)
		}
	}
}

// checkBlockLocks refuses what while a block lock covers it and the
// caller did not ask to skip inhibitors.
//
// A block lock refuses outright; a block-weak one (systemd 257) only
// root with SD_LOGIND_ROOT_CHECK_INHIBITORS, and not at all a caller of
// the user holding it — for anyone else it is the polkit question (or
// built-in rule) that follows, which lets root through.
func (m *manager) checkBlockLocks(sender dbus.Sender, what string, skipInhibit, rootCheck bool) *dbus.Error {
	in := m.blockingLock(sender, what, skipInhibit, rootCheck)
	if in == nil {
		return nil
	}
	m.dbgf("%s: refused, blocked by %q (no SD_LOGIND_SKIP_INHIBITORS)", what, in.Who)
	return dbus.NewError("org.freedesktop.login1.BlockedByInhibitorLock",
		[]any{fmt.Sprintf("Operation denied due to active block inhibitor (held by %s: %s)", util.EscapeLine(in.Who), util.EscapeLine(in.Why))})
}

// blockingLock is the block lock checkBlockLocks refuses the call for,
// or nil.
func (m *manager) blockingLock(sender dbus.Sender, what string, skipInhibit, rootCheck bool) *inhibitor {
	if what == "kexec" || what == "soft-reboot" {
		what = "reboot" // reboots to the inhibitors (ScheduleShutdown's types)
	}
	rule, ok := powerRules[what]
	if !ok || skipInhibit || m.inhibitors == nil {
		return nil
	}
	uid, err := senderUID(m, sender)
	if err != nil {
		uid = 1<<32 - 1 // unknown: no weak lock is its own
	}
	in, strong := m.inhibitors.blockedFor(rule.class, uid)
	if in == nil || (!strong && !(uid == 0 && rootCheck)) {
		return nil
	}
	return in
}

// powerAnswer is what CanPowerOff and the rest say for a caller polkitd
// decides, computed as systemd-logind's method_can_shutdown_or_sleep
// does: "yes", "no" or "challenge" from the plain action, lowered by the
// -multiple-sessions action when others are logged in, and turned into
// "inhibited", "inhibitor-blocked" or "challenge-inhibitor-blocked" by the
// -ignore-inhibit action when a block lock is held. ok is false when
// polkitd could not be asked, and the built-in rule answers instead.
func (m *manager) powerAnswer(sender dbus.Sender, uid uint32, what string) (string, bool) {
	rule, found := powerRules[what]
	if !found {
		return "", false
	}
	// polkitd not there: the built-in rule answers (ok false). Any other
	// failure is a refusal, as the call itself would be.
	failed := func(err error) (string, bool) {
		if polkit.Absent(err) {
			return "", false
		}
		return "no", true
	}
	test := func(action string) (bool, bool, error) {
		return m.polkit.CheckUID(sender, uid, action, nil, false)
	}
	multiple, blocked := m.powerQuestions(uid, rule)
	ok, challenge, err := test(rule.action)
	if err != nil {
		return failed(err)
	}
	result := "no"
	if ok {
		result = "yes"
	} else if challenge {
		result = "challenge"
	}
	if multiple {
		ok, challenge, err = test(rule.action + "-multiple-sessions")
		if err != nil {
			return failed(err)
		}
		if !ok {
			if !challenge {
				result = "no"
			} else if result == "yes" {
				result = "challenge"
			}
		}
	}
	if blocked {
		ok, challenge, err = test(rule.action + "-ignore-inhibit")
		if err != nil {
			return failed(err)
		}
		if !ok {
			switch {
			case challenge && result == "yes":
				result = "inhibited"
			case !challenge && result == "yes":
				result = "inhibitor-blocked"
			case !challenge && result == "challenge":
				result = "challenge-inhibitor-blocked"
			}
		}
	}
	return result, true
}

// senderProc and sessionOfProc are variables so tests can stand in for the
// bus daemon and for /proc.
var (
	senderProc = func(m *manager, sender dbus.Sender) (callerProc, error) {
		return m.callerProcOf(sender)
	}
	sessionOfProc = func(p callerProc) string {
		if id, _ := findSessionByLeaderProc(p); id != "" {
			return id
		}
		return findSessionByCgroup(p.pid)
	}
)

// callerActiveLocalSession returns the id of the session the calling
// process belongs to when that session is uid's own, local and in the
// foreground of its seat, and otherwise "" with the reason.
//
// The session must be uid's own. Where the bus daemon gives no pidfd the
// process is found by pid alone, which can be reused between the bus
// naming it and this lookup: with the uid check, a reused pid can only land
// in a session of the same user.
func (m *manager) callerActiveLocalSession(sender dbus.Sender, uid uint32) (string, string) {
	rec, why := m.callerLocalSession(sender, uid)
	if rec == nil {
		return "", why
	}
	// sessionIsActive calls a session with no VT active, which is right
	// for what a desktop is shown and wrong for granting power: here the
	// foreground has to be known, and this has to be the session in it.
	if currentVT.Load() == 0 || rec.VTNr == 0 {
		return "", "foreground VT unknown"
	}
	active, ok := activeSessionOnSeat(loadSessionRecords(), rec.SeatID)
	if !ok || active.ID != rec.ID {
		return "", "caller's session is not in the foreground"
	}
	return rec.ID, ""
}

// callerLocalSession returns the session record of the calling process
// when it is uid's own and local (it has a seat and is not remote),
// whether or not it is in the foreground: polkit's allow_inactive. It
// returns nil and the reason otherwise.
func (m *manager) callerLocalSession(sender dbus.Sender, uid uint32) (*SessionRecord, string) {
	p, err := senderProc(m, sender)
	if err != nil {
		return nil, "caller pid unknown"
	}
	defer p.Close()
	if p.pid == 0 {
		return nil, "caller pid unknown"
	}
	id := sessionOfProc(p)
	if !p.stillThere() {
		return nil, "caller has exited"
	}
	if id == "" {
		return nil, "caller is in no session"
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return nil, "caller's session has no record"
	}
	if rec.UserID != uid {
		return nil, "caller's session belongs to another user"
	}
	if rec.Remote || rec.SeatID == "" {
		return nil, "caller's session is not local"
	}
	return &rec, ""
}

// inhibitAction is the polkit action systemd's method_inhibit asks about
// for one class of a lock: a block or block-weak lock on shutdown or
// sleep is inhibit-block-*, a delay lock inhibit-delay-*, idle is always
// inhibit-block-idle, and the key locks are inhibit-handle-*.
func inhibitAction(class, mode string) string {
	switch class {
	case "shutdown", "sleep":
		if mode == "delay" {
			return "org.freedesktop.login1.inhibit-delay-" + class
		}
		return "org.freedesktop.login1.inhibit-block-" + class
	case "idle":
		return "org.freedesktop.login1.inhibit-block-idle"
	}
	return "org.freedesktop.login1.inhibit-" + class
}

// inhibitActions are the actions inhibitAction names, with whether
// polkit's default lets anyone take the lock (allow_any = yes) rather
// than the user of a local session only (allow_inactive and
// allow_active = yes, allow_any auth_admin_keep or no). The shipped
// policy declares these defaults.
var inhibitActions = map[string]bool{
	"org.freedesktop.login1.inhibit-block-shutdown":       false,
	"org.freedesktop.login1.inhibit-delay-shutdown":       true,
	"org.freedesktop.login1.inhibit-block-sleep":          false,
	"org.freedesktop.login1.inhibit-delay-sleep":          true,
	"org.freedesktop.login1.inhibit-block-idle":           true,
	"org.freedesktop.login1.inhibit-handle-power-key":     false,
	"org.freedesktop.login1.inhibit-handle-suspend-key":   false,
	"org.freedesktop.login1.inhibit-handle-hibernate-key": false,
	"org.freedesktop.login1.inhibit-handle-lid-switch":    false,
	"org.freedesktop.login1.inhibit-handle-reboot-key":    false,
}

// mayInhibit decides an Inhibit call as systemd's method_inhibit does:
// root may take any lock; anyone else needs, for each class in what, the
// polkit action inhibitAction names, asked of polkitd with interaction
// if the call's header allows it, so that a site's rule for
// org.freedesktop.login1.inhibit-* applies. When polkitd is not on the
// bus (polkit.Absent) the action's default decides, built in; any other
// failure, the Checker's timeout among them, refuses:
//
//   - a delay lock on shutdown or sleep, and a block on idle, are
//     allow_any = yes: anyone may take one. A delay lock only buys the
//     holder InhibitDelayMaxSec before the action goes ahead anyway.
//   - a block on shutdown or sleep, and the handle-* key locks, are
//     allow_inactive/allow_active = yes, allow_any no or auth_admin: the
//     user of a local session, in the foreground or not, may take one.
//
// Root's own power calls are not held back by a user's block lock; it
// refuses other users' power calls, as polkit's -ignore-inhibit rule does.
// Until 4.15.0 the defaults were applied without asking polkitd, so a
// rule of the site's was never consulted.
func (m *manager) mayInhibit(sender dbus.Sender, what, mode string, interactive bool) *dbus.Error {
	uid, err := senderUID(m, sender)
	if err != nil {
		m.dbgf("Inhibit: refused %s, uid unknown: %v", sender, err)
		return errAccessDenied("Inhibit: cannot identify the caller")
	}
	if uid == 0 {
		return nil
	}
	asked := map[string]bool{}
	local := false
	for _, tok := range strings.Split(what, ":") {
		if tok == "" {
			continue
		}
		action := inhibitAction(tok, mode)
		anyMay, known := inhibitActions[action]
		if !known {
			// checkInhibitArgs refuses an unknown class first; a class
			// it lets through without an action here is refused, not
			// granted (TestInhibitClassesHaveActions keeps them aligned).
			m.dbgf("Inhibit %s/%s: refused uid %d, no polkit action for %q", what, mode, uid, tok)
			return errAccessDenied("Inhibit: access denied")
		}
		if asked[action] {
			continue
		}
		asked[action] = true
		if m.polkit != nil {
			ok, challenge, perr := m.polkit.CheckUID(sender, uid, action, nil, interactive)
			if perr == nil {
				if ok {
					continue
				}
				m.dbgf("Inhibit %s/%s: refused uid %d by polkit on %s", what, mode, uid, action)
				if challenge {
					return polkit.ErrInteractiveAuthRequired(action)
				}
				return errAccessDenied("Inhibit: access denied")
			}
			if !polkit.Absent(perr) {
				m.dbgf("Inhibit %s/%s: refused uid %d, polkitd failed on %s (%v)", what, mode, uid, action, perr)
				return errNoAnswer(perr, action, "Inhibit")
			}
			m.dbgf("Inhibit: polkitd not there (%v), built-in rule decides on %s", perr, action)
		}
		if anyMay {
			continue
		}
		if !local {
			if rec, why := m.callerLocalSession(sender, uid); rec == nil {
				m.dbgf("Inhibit %s/%s: refused uid %d: %s", what, mode, uid, why)
				return errAccessDenied("Inhibit: access denied")
			}
			local = true
		}
	}
	return nil
}

// authorizeSessionOwner allows root and the user owning session id.
func (m *manager) authorizeSessionOwner(sender dbus.Sender, id, what string) *dbus.Error {
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	return m.authorize(sender, int64(rec.UserID), what)
}

// noteUserPower leaves a line on stderr when someone other than root
// powers off or sleeps the machine, so the journal says who did. Root's
// calls are the administrator's own and were never logged here.
func (m *manager) noteUserPower(sender dbus.Sender, what string) {
	uid, err := senderUID(m, sender)
	if err != nil || uid == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "slinit-logind: %s requested by uid %d (%s), user of the active session\n", what, uid, sender)
}
