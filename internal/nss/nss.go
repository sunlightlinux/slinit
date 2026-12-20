// Package nss looks users and groups up without waiting for them for ever.
//
// In a cgo build, which the distribution package is, os/user asks libc, and
// libc asks whatever nsswitch.conf names: with users from LDAP or sssd and the
// server gone, that takes minutes. Such a call cannot be ended, and holds its
// goroutine and thread until libc returns. So it runs on a goroutine of its
// own: the caller's context ends the wait, not the call, and there is one call
// at most for a name, which later look-ups of the name wait for too.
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

// call is a look-up under way. v and err are set once done is closed.
type call[T any] struct {
	done chan struct{}
	v    T
	err  error
}

// calls holds the look-ups under way, by name.
type calls[T any] struct {
	mu sync.Mutex
	m  map[string]*call[T]
}

func (cs *calls[T]) do(ctx context.Context, name string, lookup func(string) (T, error)) (T, error) {
	var none T
	for first := true; ; first = false {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		cs.mu.Lock()
		c, joined := cs.m[name]
		if !joined {
			c = &call[T]{done: make(chan struct{}), err: errors.New("the look-up failed")}
			if cs.m == nil {
				cs.m = make(map[string]*call[T])
			}
			cs.m[name] = c
			crashguard.Go("nss.look-up", func() {
				defer func() {
					cs.mu.Lock()
					delete(cs.m, name)
					cs.mu.Unlock()
					close(c.done)
				}()
				c.v, c.err = lookup(name)
			})
		}
		cs.mu.Unlock()
		select {
		case <-c.done:
		case <-ctx.Done():
			return none, ctx.Err()
		}
		// One that began before this look-up was asked for may have missed
		// a user created since: ask once more.
		if joined && first && c.err != nil {
			continue
		}
		return c.v, c.err
	}
}
