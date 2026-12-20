package main

import (
	"context"
	"fmt"
	"os"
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
	b, err := os.ReadFile(passwdPath)
	if err != nil {
		return dbUser{}, false
	}
	uidStr := strconv.FormatUint(uint64(uid), 10)
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.SplitN(line, ":", 5)
		if len(fields) < 4 || fields[2] != uidStr {
			continue
		}
		if gid, err := strconv.ParseUint(fields[3], 10, 32); err == nil {
			return dbUser{fields[0], uint32(gid)}, true
		}
	}
	return dbUser{}, false
}

// nssCache keeps libc's answers: they are asked for with sessionMu held, and
// a server that is gone must not hold every login up, each time. Nor does a
// user lose the name they had because of one.
type nssCache struct {
	mu sync.Mutex
	m  map[uint32]nssAnswer
}

type nssAnswer struct {
	user  dbUser
	ok    bool
	until time.Time // ask again then
}

var nssUsers nssCache

const (
	nssWait    = 2 * time.Second
	nssKeep    = 5 * time.Minute
	nssKeepBad = 30 * time.Second
)

// nssUserID is a variable for the tests.
var nssUserID = nss.UserID

func (c *nssCache) get(uid uint32) (dbUser, bool) {
	c.mu.Lock()
	a, have := c.m[uid]
	c.mu.Unlock()
	if have && time.Now().Before(a.until) {
		return a.user, a.ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), nssWait)
	defer cancel()
	u, err := nssUserID(ctx, strconv.FormatUint(uint64(uid), 10))
	switch {
	case err == nil:
		a = nssAnswer{until: time.Now().Add(nssKeep)}
		if gid, gerr := strconv.ParseUint(u.Gid, 10, 32); gerr == nil && u.Username != "" {
			a.user, a.ok = dbUser{u.Username, uint32(gid)}, true
		}
	case nss.NotFound(err):
		a = nssAnswer{until: time.Now().Add(nssKeepBad)}
	default:
		a.until = time.Now().Add(nssKeepBad) // what it was before, if anything
	}
	c.mu.Lock()
	defer c.mu.Unlock()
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
