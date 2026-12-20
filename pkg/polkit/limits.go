package polkit

import (
	"errors"
	"sync"

	"github.com/godbus/dbus/v5"
)

// The bus lets a connection have so many calls waiting for an answer, 128
// with dbus-daemon's defaults (max_replies_per_connection), and refuses the
// next. A prompt waits as long as a person does, so anyone who allowed one in
// each of many calls could use up the daemon's, and every other question to
// polkitd was refused until theirs had timed out. maxPrompts and maxPlain add
// up to 96 and leave the rest to the daemon's other calls.
const (
	// maxPromptsPerUID: a person answers one prompt at a time, and a few
	// programs or logins of theirs may each have one up.
	maxPromptsPerUID = 4
	// maxPrompts is for all callers together, eight users with every
	// prompt they may have.
	maxPrompts = 32
	// maxPlain is for the questions with no prompt, which polkitd answers
	// at once: past it they wait their turn.
	maxPlain = 64
	// maxPlainPerUID is how many of those a user may have, waiting for a
	// turn or asked, so that nobody's queue is in front of everybody else.
	// A desktop that starts asks about a dozen Can* and takes a few locks
	// at once; this is twice that, and half of the turns there are.
	maxPlainPerUID = 32
)

// ErrTooManyWaiting is Check's error when the caller's user, or with prompts
// everybody together, has as many questions waiting as there may be.
var ErrTooManyWaiting = errors.New("too many calls are waiting for polkit already")

// Refusal is the D-Bus error for a call refused because Check failed with
// err: LimitsExceeded for ErrTooManyWaiting, otherwise AccessDenied.
func Refusal(err error, action string) *dbus.Error {
	if errors.Is(err, ErrTooManyWaiting) {
		return dbus.NewError("org.freedesktop.DBus.Error.LimitsExceeded",
			[]any{action + ": " + ErrTooManyWaiting.Error()})
	}
	return ErrAccessDenied(action)
}

// places counts questions by the user who asks.
type places struct {
	mu    sync.Mutex
	byUID map[uint32]int
	all   int
}

// take counts one more of uid's, unless that is more than perUID of the
// user's or than all of everybody's.
func (p *places) take(uid uint32, perUID, all int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.all >= all || p.byUID[uid] >= perUID {
		return false
	}
	if p.byUID == nil {
		p.byUID = map[uint32]int{}
	}
	p.byUID[uid]++
	p.all++
	return true
}

func (p *places) release(uid uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all--
	if p.byUID[uid]--; p.byUID[uid] == 0 {
		delete(p.byUID, uid)
	}
}
