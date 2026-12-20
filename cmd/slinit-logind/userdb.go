package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sunlightlinux/slinit/internal/nss"
)

// passwdPath is the user database that is read first; a variable for the
// tests.
var passwdPath = "/etc/passwd"

// dbUser is what slinit-logind wants to know of a user.
type dbUser struct {
	name string
	gid  uint32
}

// lookupUser finds a user by uid: in /etc/passwd, then, for one who is not
// there, with libc (LDAP, sssd, winbind).
func lookupUser(uid uint32) (dbUser, bool) {
	if u, ok := passwdFileUser(uid); ok {
		return u, true
	}
	return nssUsers.get(uid)
}

func passwdFileUser(uid uint32) (dbUser, bool) {
	uidStr := strconv.FormatUint(uint64(uid), 10)
	u, _, ok := passwdFileEntry(func(f []string) bool { return f[2] == uidStr })
	return u, ok
}

// passwdFileUID is the uid of a name in /etc/passwd.
func passwdFileUID(name string) (uint32, bool) {
	_, uid, ok := passwdFileEntry(func(f []string) bool { return f[0] == name })
	return uid, ok
}

func passwdFileEntry(is func(fields []string) bool) (u dbUser, uid uint32, ok bool) {
	b, err := os.ReadFile(passwdPath)
	if err != nil {
		return dbUser{}, 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.IndexAny(line, "#+-") == 0 {
			continue // a comment, or an entry of the old NIS compat syntax
		}
		fields := strings.SplitN(line, ":", 5)
		if len(fields) < 4 || !is(fields) {
			continue
		}
		uid, uerr := strconv.ParseUint(fields[2], 10, 32)
		gid, gerr := strconv.ParseUint(fields[3], 10, 32)
		if uerr == nil && gerr == nil {
			return dbUser{fields[0], uint32(gid)}, uint32(uid), true
		}
	}
	return dbUser{}, 0, false
}

// knownUser is lookupUser without asking libc: what /etc/passwd or an earlier
// answer says. For a uid that a caller names who is not authorised yet.
func knownUser(uid uint32) (dbUser, bool) {
	if u, ok := passwdFileUser(uid); ok {
		return u, true
	}
	nssUsers.mu.Lock()
	defer nssUsers.mu.Unlock()
	a := nssUsers.m[uid]
	return a.user, a.ok
}

// nssCache keeps libc's answers: they are asked for with sessionMu held, and
// a server that is gone must not hold every login up, each time. Nor does a
// user lose the name they had because of one.
type nssCache struct {
	mu      sync.Mutex
	m       map[uint32]nssAnswer // nssKept at most
	pending map[uint32]*nssLookup
}

type nssAnswer struct {
	user  dbUser
	ok    bool
	until time.Time // ask again then
}

// nssLookup is a question to libc, for all who ask meanwhile.
type nssLookup struct {
	done   chan struct{}
	answer nssAnswer // once done is closed
}

var nssUsers nssCache

const (
	nssWait    = 2 * time.Second
	nssKeep    = 5 * time.Minute
	nssKeepBad = 30 * time.Second
	nssKept    = 1024
)

// nssSlots bounds the questions to libc at a time. One that gets no answer
// keeps its slot, as it keeps a thread, also when nobody waits for it any
// more.
var nssSlots = make(chan struct{}, 4)

// nssUserID is a variable for the tests.
var nssUserID = nss.UserID

func (c *nssCache) get(uid uint32) (dbUser, bool) {
	c.mu.Lock()
	a, have := c.m[uid]
	if have && time.Now().Before(a.until) {
		c.mu.Unlock()
		return a.user, a.ok
	}
	l := c.pending[uid]
	if l == nil {
		l = &nssLookup{done: make(chan struct{})}
		if c.pending == nil {
			c.pending = map[uint32]*nssLookup{}
		}
		c.pending[uid] = l
		go c.look(uid, l, nssUserID)
	}
	c.mu.Unlock()
	t := time.NewTimer(nssWait)
	defer t.Stop()
	select {
	case <-l.done:
		return l.answer.user, l.answer.ok
	case <-t.C:
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending[uid] != l { // just now
		return l.answer.user, l.answer.ok
	}
	return c.keepLocked(uid, nil, context.DeadlineExceeded)
}

func (c *nssCache) look(uid uint32, l *nssLookup, ask func(context.Context, string) (*user.User, error)) {
	t := time.NewTimer(nssWait)
	defer t.Stop()
	var u *user.User
	err := context.DeadlineExceeded
	select {
	case nssSlots <- struct{}{}:
		u, err = ask(context.Background(), strconv.FormatUint(uint64(uid), 10))
		<-nssSlots
	case <-t.C:
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending[uid] == l {
		delete(c.pending, uid)
		c.keepLocked(uid, u, err)
		l.answer = c.m[uid]
	}
	close(l.done)
}

// keepLocked notes libc's answer about uid and returns what is known now.
// Called with mu held.
func (c *nssCache) keepLocked(uid uint32, u *user.User, err error) (dbUser, bool) {
	now := time.Now()
	a := c.m[uid]
	switch {
	case err == nil:
		a = nssAnswer{until: now.Add(nssKeep)}
		if gid, gerr := strconv.ParseUint(u.Gid, 10, 32); gerr == nil && u.Username != "" {
			a.user, a.ok = dbUser{u.Username, uint32(gid)}, true
		}
	case nss.NotFound(err):
		a = nssAnswer{until: now.Add(nssKeepBad)}
	default:
		a.until = now.Add(nssKeepBad) // what it was before, if anything
	}
	// An answer that has expired goes, but for a user's name, which is
	// still good while the server does not answer: that when there are
	// too many.
	delete(c.m, uid)
	maps.DeleteFunc(c.m, func(_ uint32, o nssAnswer) bool {
		return now.After(o.until) && (!o.ok || len(c.m) >= nssKept)
	})
	for other := range c.m {
		if len(c.m) < nssKept {
			break
		}
		delete(c.m, other)
	}
	if c.m == nil {
		c.m = map[uint32]nssAnswer{}
	}
	c.m[uid] = a
	return a.user, a.ok
}

// lookupUsername is the user's name, "uid=N" for a uid that has none (a
// dynamic user, a stale entry).
func lookupUsername(uid uint32) string {
	if u, ok := lookupUser(uid); ok {
		return u.name
	}
	return fmt.Sprintf("uid=%d", uid)
}

// lookupGID returns the uid's primary group. Without an entry it is the uid,
// which is what User.GID always reported before.
func lookupGID(uid uint32) uint32 {
	if u, ok := lookupUser(uid); ok {
		return u.gid
	}
	return uid
}
