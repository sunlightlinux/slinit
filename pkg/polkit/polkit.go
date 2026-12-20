// Package polkit asks polkitd whether a D-Bus caller may perform an action,
// the way systemd's daemons do (bus_verify_polkit_async). Sunlight runs
// polkitd and GNOME Shell carries an authentication agent, so a request
// marked interactive can prompt for an administrator's password.
//
// Without polkitd on the bus the answer is root's alone: the daemons that
// use this act on the whole machine, and failing open there is not an
// option.
package polkit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	authorityName  = "org.freedesktop.PolicyKit1"
	authorityPath  = "/org/freedesktop/PolicyKit1/Authority"
	checkMethod    = authorityName + ".Authority.CheckAuthorization"
	cancelMethod   = authorityName + ".Authority.CancelCheckAuthorization"
	allowUserInter = 1 // CheckAuthorizationFlags.AllowUserInteraction
)

// DefaultTimeout bounds each question to polkitd: sd-bus's default for a
// method call (BUS_DEFAULT_TIMEOUT), which is what systemd's daemons give
// polkitd, an agent's password prompt included.
const DefaultTimeout = 25 * time.Second

// ErrAccessDenied is the D-Bus error a refused caller gets.
func ErrAccessDenied(action string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.AccessDenied",
		[]any{fmt.Sprintf("access denied for %s", action)})
}

// ErrInteractiveAuthRequired is what systemd answers when polkitd says
// "challenge": the action needs authentication, and the caller did not allow
// interaction or has no agent to prompt. (A prompt that was dismissed or
// failed is neither authorized nor a challenge, which is AccessDenied.)
func ErrInteractiveAuthRequired(action string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.InteractiveAuthorizationRequired",
		[]any{fmt.Sprintf("interactive authentication required for %s", action)})
}

// Checker decides for one bus connection. The function fields are there
// so tests can stand in for the bus daemon and for polkitd.
type Checker struct {
	Conn *dbus.Conn
	// UID returns the uid behind a bus name.
	UID func(sender dbus.Sender) (uint32, error)
	// Check asks polkitd; it returns (authorized, challenge, err). Who
	// knows the caller's uid already calls CheckUID instead.
	Check func(sender dbus.Sender, action string, details map[string]string, interactive bool) (bool, bool, error)
	// Timeout bounds each of UID's call to the bus daemon; Check's question
	// to polkitd, the wait for its turn included; and the prompt that may
	// follow, which has a Timeout of its own as a person answers it. Past
	// it the call fails with an error that is not Absent: a refusal.
	Timeout time.Duration

	// checkUID is New's CheckUID; nil in a test's Checker, whose Check is
	// all there is.
	checkUID func(sender dbus.Sender, uid uint32, action string, details map[string]string, interactive bool) (bool, bool, error)
	prompts  places        // prompts waiting for an answer
	asking   places        // questions with no prompt, those waiting for a turn too
	plain    chan struct{} // a turn for each question with no prompt
	lastID   atomic.Uint64
}

// New returns a Checker that talks to the bus daemon and polkitd on conn.
func New(conn *dbus.Conn) *Checker {
	c := &Checker{Conn: conn, Timeout: DefaultTimeout, plain: make(chan struct{}, maxPlain)}
	c.UID = c.busUID
	c.Check = c.polkitCheck
	c.checkUID = c.polkitCheckUID
	return c
}

// CheckUID is Check for a sender known to be uid, which Check would ask the
// bus daemon for: what may wait for polkitd is counted by user.
func (c *Checker) CheckUID(sender dbus.Sender, uid uint32, action string, details map[string]string, interactive bool) (bool, bool, error) {
	if c.checkUID == nil {
		return c.Check(sender, action, details, interactive)
	}
	return c.checkUID(sender, uid, action, details, interactive)
}

// Authorize returns nil when sender may perform action. Root always may;
// anyone else is decided by polkitd, with details passed along (systemd
// passes e.g. the new time zone). When polkitd cannot be asked, only root
// is allowed.
func (c *Checker) Authorize(sender dbus.Sender, action string, details map[string]string, interactive bool) *dbus.Error {
	uid, err := c.UID(sender)
	if err != nil {
		return ErrAccessDenied(action)
	}
	if uid == 0 {
		return nil
	}
	ok, challenge, err := c.CheckUID(sender, uid, action, details, interactive)
	if err != nil {
		return Refusal(err, action)
	}
	if ok {
		return nil
	}
	if challenge {
		return ErrInteractiveAuthRequired(action)
	}
	return ErrAccessDenied(action)
}

// ErrNoBus is Check's and UID's error without a bus connection.
var ErrNoBus = errors.New("no bus connection")

// Absent says whether err from Check means polkitd is not there: no bus,
// or the bus's answer that nobody owns or can activate its name, as
// systemd's bus_error_is_unknown_service. Only then may a caller fall
// back to a built-in rule; any other failure — polkitd's own error, no
// reply, the Timeout — is to be taken as a refusal, as systemd's
// bus_verify_polkit_async does.
func Absent(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoBus) {
		return true
	}
	var name string
	var e dbus.Error
	var pe *dbus.Error
	switch {
	case errors.As(err, &pe) && pe != nil:
		name = pe.Name
	case errors.As(err, &e):
		name = e.Name
	}
	switch name {
	case "org.freedesktop.DBus.Error.ServiceUnknown",
		"org.freedesktop.DBus.Error.NameHasNoOwner",
		"org.freedesktop.systemd1.NoSuchUnit":
		return true
	}
	return false
}

func (c *Checker) busUID(sender dbus.Sender) (uint32, error) {
	if c.Conn == nil {
		return 0, ErrNoBus
	}
	ctx, cancel := c.bounded()
	defer cancel()
	var uid uint32
	err := c.Conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixUser", 0, string(sender)).Store(&uid)
	return uid, err
}

// bounded is the context of one question, ended by Timeout.
func (c *Checker) bounded() (context.Context, context.CancelFunc) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

// polkitCheck is Check on the bus.
func (c *Checker) polkitCheck(sender dbus.Sender, action string, details map[string]string, interactive bool) (bool, bool, error) {
	if c.Conn == nil {
		return false, false, ErrNoBus
	}
	uid, err := c.UID(sender)
	if err != nil {
		return false, false, notAbsent("cannot identify the caller", err)
	}
	return c.polkitCheckUID(sender, uid, action, details, interactive)
}

// polkitCheckUID is CheckUID on the bus. A prompt is only asked for once
// polkitd has said that the action takes one, so that what it decides by
// itself never counts as a prompt (a desktop takes a handful of inhibitor
// locks at login, each allowing one), and only with room for it (limits.go).
func (c *Checker) polkitCheckUID(sender dbus.Sender, uid uint32, action string, details map[string]string, interactive bool) (bool, bool, error) {
	if c.Conn == nil {
		return false, false, ErrNoBus
	}
	ok, challenge, err := c.askPlain(sender, uid, action, details)
	if err != nil || ok || !challenge || !interactive {
		return ok, challenge, err
	}
	if !c.prompts.take(uid, maxPromptsPerUID, maxPrompts) {
		return false, false, ErrTooManyWaiting
	}
	defer c.prompts.release(uid)
	ctx, cancel := c.bounded()
	defer cancel()
	ok, challenge, err = c.ask(ctx, sender, action, details, true)
	if err != nil {
		// polkitd has said that it takes a password. Gone since, it is
		// not absent: no built-in rule may say yes instead.
		return false, false, notAbsent("after a challenge", err)
	}
	return ok, challenge, nil
}

// notAbsent is err with the D-Bus error in it out of reach of Absent.
func notAbsent(what string, err error) error {
	return fmt.Errorf("%s: %v", what, err)
}

// askPlain asks with no prompt, once there is a turn for it. Both have to be
// over within one Timeout.
func (c *Checker) askPlain(sender dbus.Sender, uid uint32, action string, details map[string]string) (bool, bool, error) {
	if !c.asking.take(uid, maxPlainPerUID, math.MaxInt) {
		return false, false, ErrTooManyWaiting
	}
	defer c.asking.release(uid)
	ctx, cancel := c.bounded()
	defer cancel()
	if c.plain != nil {
		select {
		case c.plain <- struct{}{}:
			defer func() { <-c.plain }()
		case <-ctx.Done():
			return false, false, ctx.Err()
		}
	}
	return c.ask(ctx, sender, action, details, false)
}

// ask calls CheckAuthorization for the subject "system-bus-name", which
// polkitd resolves to the caller's process and session itself. The call
// blocks while an agent prompts; godbus runs each method call in its own
// goroutine, so the daemon keeps answering others meanwhile. The wait is
// bounded by ctx. A prompt still up then is taken back: its answer
// would count for nothing, and until polkitd gives one the bus goes on
// counting the question against this connection. (polkitd itself takes
// back the prompts of a caller that has left the bus.)
func (c *Checker) ask(ctx context.Context, sender dbus.Sender, action string, details map[string]string, prompt bool) (bool, bool, error) {
	subject := struct {
		Kind    string
		Details map[string]dbus.Variant
	}{"system-bus-name", map[string]dbus.Variant{"name": dbus.MakeVariant(string(sender))}}
	if details == nil {
		details = map[string]string{}
	}
	var result struct {
		Authorized bool
		Challenge  bool
		Details    map[string]string
	}
	var flags uint32
	id := ""
	if prompt {
		// polkitd wants an id that this connection has in use only once.
		flags, id = allowUserInter, "slinit-"+strconv.FormatUint(c.lastID.Add(1), 10)
	}
	authority := c.Conn.Object(authorityName, authorityPath)
	err := authority.CallWithContext(ctx, checkMethod, 0, subject, action, details, flags, id).Store(&result)
	if err != nil {
		if prompt && ctx.Err() != nil {
			authority.Go(cancelMethod, dbus.FlagNoReplyExpected, nil, id)
		}
		return false, false, err
	}
	return result.Authorized, result.Challenge, nil
}
