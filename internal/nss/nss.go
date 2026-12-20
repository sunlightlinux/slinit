// Package nss looks users and groups up without waiting for them for ever.
//
// In a cgo build, which the distribution package is, os/user asks libc, and
// libc asks whatever nsswitch.conf names: with users from LDAP or sssd and the
// server gone, that takes minutes. Such a call cannot be ended, and holds its
// goroutine and thread until libc returns. So it runs on a goroutine of its
// own: the caller's context ends the wait, not the call, and there is one call
// at most for a name at a time. Who asks while it runs shares the next one.
package nss

import (
	"context"
	"errors"
	"io/fs"
	"os/user"
	"sync"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// The look-ups themselves, os/user's. A test replaces them.
var (
	LookupUser   = user.Lookup
	LookupUserID = user.LookupId
	LookupGroup  = user.LookupGroup
)

var (
	users   calls[*user.User]
	userIDs calls[*user.User]
	groups  calls[*user.Group]
)

// User is user.Lookup, given up when ctx ends, with its error.
func User(ctx context.Context, name string) (*user.User, error) {
	return users.do(ctx, name, LookupUser)
}

// UserID is user.LookupId, as User is user.Lookup.
func UserID(ctx context.Context, uid string) (*user.User, error) {
	return userIDs.do(ctx, uid, LookupUserID)
}

// Group is user.LookupGroup, as User is user.Lookup.
func Group(ctx context.Context, name string) (*user.Group, error) {
	return groups.do(ctx, name, LookupGroup)
}

// NotFound reports whether err, a look-up's, says that there is no such user
// or group, rather than that there is no telling.
func NotFound(err error) bool {
	var u user.UnknownUserError
	var id user.UnknownUserIdError
	var g user.UnknownGroupError
	return errors.As(err, &u) || errors.As(err, &id) || errors.As(err, &g) || errors.Is(err, fs.ErrNotExist)
}

// call is a look-up. v and err are set once done is closed.
type call[T any] struct {
	lookup func(string) (T, error)
	done   chan struct{}
	v      T
	err    error
	// next is made when this one is over, for all who asked while it ran:
	// it may have missed a user created or changed since it began.
	next *call[T]
}

// calls holds the look-ups under way, by name.
type calls[T any] struct {
	mu sync.Mutex
	m  map[string]*call[T]
}

func (cs *calls[T]) do(ctx context.Context, name string, lookup func(string) (T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, err
	}
	cs.mu.Lock()
	c := &call[T]{lookup: lookup, done: make(chan struct{}), err: errors.New("the look-up failed")}
	if running := cs.m[name]; running == nil {
		if cs.m == nil {
			cs.m = make(map[string]*call[T])
		}
		cs.startLocked(name, c)
	} else if running.next == nil {
		running.next = c
	} else {
		c = running.next
	}
	cs.mu.Unlock()
	select {
	case <-c.done:
		return c.v, c.err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

// startLocked makes the call c. Caller holds cs.mu.
func (cs *calls[T]) startLocked(name string, c *call[T]) {
	cs.m[name] = c
	crashguard.Go("nss.look-up", func() {
		defer func() {
			cs.mu.Lock()
			if c.next != nil {
				cs.startLocked(name, c.next)
			} else {
				delete(cs.m, name)
			}
			cs.mu.Unlock()
			close(c.done)
		}()
		c.v, c.err = c.lookup(name)
	})
}
