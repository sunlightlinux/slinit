package process

import (
	"context"
	"errors"
	"fmt"
	"os/user"
	"strconv"
	"strings"
	"sync"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/internal/util"
)

// ResolveRunAs turns a `run-as` value — user[:group], each a name or a
// numeric id — into a UID and GID. Without a group, the user's primary
// GID is used. Any part that does not resolve is an error: the caller
// must not fall back to running as itself, which for slinit is root.
func ResolveRunAs(spec string) (uid, gid uint32, err error) {
	return ResolveRunAsContext(context.Background(), spec)
}

// ResolveRunAsContext is ResolveRunAs whose look-ups are given up when ctx
// ends. A number is taken as it is, and takes no look-up, but for the
// primary group of a numeric user.
func ResolveRunAsContext(ctx context.Context, spec string) (uid, gid uint32, err error) {
	userPart, groupPart := splitRunAs(spec)
	if userPart == "" {
		return 0, 0, fmt.Errorf("run-as %q: no user", spec)
	}

	uidNum, uidNumeric, err := util.ParseID(userPart)
	if err != nil {
		return 0, 0, fmt.Errorf("run-as: user %w", err)
	}
	gidNum, gidNumeric, err := util.ParseID(groupPart)
	if err != nil {
		return 0, 0, fmt.Errorf("run-as: group %w", err)
	}

	if !uidNumeric || groupPart == "" {
		lookup := nss.User
		if uidNumeric {
			lookup = nss.UserID
		}
		u, err := lookup(ctx, userPart)
		if err != nil {
			return 0, 0, runAsLookupError("user", userPart, err)
		}
		n, err := strconv.ParseUint(u.Uid, 10, 32)
		if err != nil {
			return 0, 0, fmt.Errorf("run-as: user %q: bad uid %q", userPart, u.Uid)
		}
		uidNum = int(n)
		lookedUp.Store(uint32(n), u)
		if groupPart == "" {
			if n, err = strconv.ParseUint(u.Gid, 10, 32); err != nil {
				return 0, 0, fmt.Errorf("run-as %q: bad gid %q", spec, u.Gid)
			}
			gidNum = int(n)
		}
	}
	if groupPart != "" && !gidNumeric {
		g, err := nss.Group(ctx, groupPart)
		if err != nil {
			return 0, 0, runAsLookupError("group", groupPart, err)
		}
		n, err := strconv.ParseUint(g.Gid, 10, 32)
		if err != nil {
			return 0, 0, fmt.Errorf("run-as %q: bad gid %q", spec, g.Gid)
		}
		gidNum = int(n)
	}
	return uint32(uidNum), uint32(gidNum), nil
}

// lookedUp has, by UID, the last answer about each user a run-as named.
var lookedUp sync.Map

// LookedUpUser is the user with this UID as the last ResolveRunAs that named
// them found them, without a look-up: for a user who is not in /etc/passwd.
func LookedUpUser(uid uint32) (u *user.User, ok bool) {
	v, ok := lookedUp.Load(uid)
	if !ok {
		return nil, false
	}
	return v.(*user.User), true
}

func splitRunAs(spec string) (userPart, groupPart string) {
	userPart, groupPart, _ = strings.Cut(spec, ":")
	return strings.TrimSpace(userPart), strings.TrimSpace(groupPart)
}

// notFoundError is for a name that does not exist: nss.NotFound tells it from
// a look-up without an answer.
type notFoundError struct {
	msg string
	err error
}

func (e notFoundError) Error() string { return e.msg }
func (e notFoundError) Unwrap() error { return e.err }

func runAsLookupError(what, name string, err error) error {
	switch {
	case nss.NotFound(err):
		return notFoundError{fmt.Sprintf("run-as: %s %q not found", what, name), err}
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("run-as: the look-up of %s %q got no answer in time: %w", what, name, err)
	}
	return fmt.Errorf("run-as: looking up %s %q: %w", what, name, err)
}

// RunAsHasNames reports whether resolving spec takes a look-up: a name in
// it, or a numeric user whose primary group is wanted.
func RunAsHasNames(spec string) bool {
	userPart, groupPart := splitRunAs(spec)
	_, uidNumeric, _ := util.ParseID(userPart)
	_, gidNumeric, _ := util.ParseID(groupPart)
	return userPart != "" && (!uidNumeric || !gidNumeric)
}
