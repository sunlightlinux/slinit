package process

import (
	"errors"
	"fmt"
	"slices"
	"syscall"
)

// The values of ExecParams.PrivateUsers (private-users), systemd's
// PrivateUsers= modes of the same names.
const (
	// PrivateUsersSelf maps root and the service's own user and groups
	// to themselves; every other ID shows as nobody (65534).
	PrivateUsersSelf = "self"
	// PrivateUsersIdentity maps the first 65536 IDs to themselves.
	PrivateUsersIdentity = "identity"
)

// setPrivateUsers makes attr clone the child into a user namespace of
// its own with the ID maps of private-users. uid and gid are slinit's.
//
// The namespace is made by the clone itself, together with the others
// the service has, so they belong to it, where systemd under root makes
// it last, from a single-threaded process (setup_private_users).
// slinit-runner cannot do that: the kernel lets no multi-threaded
// process into a new user namespace, and a Go program always is one.
// What needs privilege over the host is therefore out of the runner's
// reach; the loader refuses those settings beside private-users. In
// return the kernel fails the clone, and the start, when the namespace
// or its maps cannot be made: the service never runs without them.
func setPrivateUsers(attr *syscall.SysProcAttr, p *ExecParams, uid, gid int) error {
	same := func(ids ...int) []syscall.SysProcIDMap {
		var maps []syscall.SysProcIDMap
		for i, id := range ids {
			if !slices.Contains(ids[:i], id) {
				maps = append(maps, syscall.SysProcIDMap{ContainerID: id, HostID: id, Size: 1})
			}
		}
		return maps
	}
	attr.Cloneflags |= syscall.CLONE_NEWUSER
	switch {
	case p.PrivateUsers == PrivateUsersIdentity:
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 65536}}
		attr.GidMappings = attr.UidMappings
	case p.PrivateUsers == PrivateUsersSelf && uid == 0:
		attr.UidMappings = same(0, int(p.RunAsUID))
		gids := []int{0, int(p.RunAsGID)}
		for _, g := range p.SupplementaryGIDs {
			gids = append(gids, int(g))
		}
		attr.GidMappings = same(gids...)
	case p.PrivateUsers == PrivateUsersSelf:
		// A user's own slinit may map itself only, and the kernel takes
		// a group from it only with setgroups(2) turned off for good.
		attr.UidMappings, attr.GidMappings = same(uid), same(gid)
		return nil
	default:
		return fmt.Errorf("private-users: unknown mode %q", p.PrivateUsers)
	}
	// The credential drop sets the supplementary groups inside the
	// namespace, and needs setgroups(2) there. It gives the service
	// nothing new: to call it takes CAP_SETGID, with which a root
	// service could drop a group outside a namespace too.
	attr.GidMappingsEnableSetgroups = true
	return nil
}

// explainPrivateUsersError adds to a failed start what the kernel says
// with no more than "fork/exec /usr/bin/foo: no space left on device".
func explainPrivateUsersError(err error) error {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return fmt.Errorf("%w (private-users: no more user namespaces are allowed, see /proc/sys/user/max_user_namespaces)", err)
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EINVAL):
		return fmt.Errorf("%w (private-users: the kernel may have refused the user namespace or its ID maps)", err)
	}
	return err
}
