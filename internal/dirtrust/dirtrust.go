// Package dirtrust is the one rule PID 1 (pkg/process) and slinit-runner
// share for which symbolic link on a service directory's path is
// followed.
package dirtrust

import (
	"os"

	"golang.org/x/sys/unix"
)

// TrustedOwner is root, or the user this process runs as (slinit's own
// user in a user instance; the mapped root in the runner's namespace).
func TrustedOwner(uid uint32) bool {
	return uid == 0 || uid == uint32(os.Geteuid())
}

// OnlyTrustedCanWrite reports whether the directory open at dirfd is
// owned by a trusted user and writable by no group or other.
func OnlyTrustedCanWrite(dirfd int) bool {
	var st unix.Stat_t
	if unix.Fstat(dirfd, &st) != nil {
		return false
	}
	return TrustedOwner(st.Uid) && st.Mode&0o022 == 0
}

// FollowBelowBase reports whether the symlink name in the directory open
// at dirfd may be followed, for component index i of a service
// directory's path whose first component below the base is strictFrom:
// only an admin's link directly in the base (ln -s /data/foo
// /var/lib/foo), as systemd follows it, which means i == strictFrom, not
// the leaf (refused since 3.10.0), a base only trusted users can write,
// and a link a trusted user made. Every deeper link is the service's
// own doing, or a shared parent's, and is refused.
func FollowBelowBase(dirfd int, name string, i, strictFrom int, last bool) bool {
	if last || i != strictFrom || !OnlyTrustedCanWrite(dirfd) {
		return false
	}
	var st unix.Stat_t
	if unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFLNK {
		return false
	}
	return TrustedOwner(st.Uid)
}
