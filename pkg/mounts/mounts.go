// Package mounts is a thin wrapper around pkg/fstab that reads
// /proc/mounts (the kernel's view of the currently-mounted
// filesystems), and adds the "is this path mounted?" and "does fstab
// flag this as _netdev?" helpers that mountinfo(8) needs. The format is
// that of /etc/fstab, but for the fields: one space ends each, and an
// empty source is written as nothing.
package mounts

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/fstab"
)

// DefaultPath is the standard procfs mount table.
var DefaultPath = "/proc/mounts"

// Read parses the current mount table. Kept as a var so tests can
// point at a fixture without touching /proc.
func Read() ([]fstab.Entry, error) {
	return ReadFile(DefaultPath)
}

// ReadFile parses the mount table at path.
func ReadFile(path string) ([]fstab.Entry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []fstab.Entry
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, " ")
		if len(f) < 4 {
			continue
		}
		entries = append(entries, fstab.Entry{
			Spec: fstab.Unescape(f[0]), File: fstab.Unescape(f[1]), VFSType: f[2], MntOps: f[3],
		})
	}
	return entries, nil
}

// IsMounted returns true iff any entry in the current mount table
// has File == path. Useful for the pre-mount duplicate-check init.d
// scripts perform.
func IsMounted(path string) (bool, error) {
	entries, err := Read()
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.File == path {
			return true, nil
		}
	}
	return false, nil
}

// IsNetwork reports a filesystem type with a server behind it: systemd's
// @network set plus the FUSE network filesystems it names.
func IsNetwork(fstype string) bool {
	switch strings.TrimPrefix(fstype, "fuse.") {
	case "afs", "ceph", "cifs", "gfs", "gfs2", "ncp", "ncpfs", "nfs", "nfs4",
		"ocfs2", "orangefs", "pvfs2", "smb3", "smbfs",
		"davfs", "glusterfs", "lustre", "sshfs":
		return true
	}
	return false
}

// MayNotAnswer reports a filesystem type on which a call waits for
// somebody else, a server or a daemon, with no limit in time: a network
// filesystem, one shared by the host of a virtual machine, FUSE, and
// autofs, whose daemon is asked to mount something first.
func MayNotAnswer(fstype string) bool {
	switch fstype {
	case "fuse", "fuseblk", "autofs", "9p", "virtiofs":
		return true
	}
	return strings.HasPrefix(fstype, "fuse.") || IsNetwork(fstype)
}

// NetdevStatus reports how a mountpoint is annotated in /etc/fstab
// with respect to the "_netdev" option. This is what mountinfo(8)'s
// --netdev / --nonetdev filters key off of.
type NetdevStatus int

const (
	// NetdevUnknown means the mountpoint is not present in fstab; the
	// filter treats this as "cannot decide" and skips the entry.
	NetdevUnknown NetdevStatus = -1
	// NetdevYes means fstab flags the mountpoint as _netdev.
	NetdevYes NetdevStatus = 0
	// NetdevNo means fstab knows the mountpoint but does not flag it
	// _netdev.
	NetdevNo NetdevStatus = 1
)

// LookupNetdev checks fstabEntries (already parsed via pkg/fstab) for
// mntpath and reports whether it carries the _netdev mount option.
// The polarity matches OpenRC's process_mount() so the filter logic
// downstream is a straight port. The option is matched exactly, the path
// by what it names: fstab may say "/mnt/nfs/" or "/mnt//nfs" where the
// kernel says /mnt/nfs, and such an entry was taken for no entry.
func LookupNetdev(fstabEntries []fstab.Entry, mntpath string) NetdevStatus {
	mntpath = filepath.Clean(mntpath)
	i := slices.IndexFunc(fstabEntries, func(e fstab.Entry) bool { return filepath.Clean(e.File) == mntpath })
	if i < 0 {
		return NetdevUnknown
	}
	e := &fstabEntries[i]
	// The option itself. OpenRC searches the string (strstr), which
	// also finds it inside another option's name or value.
	for _, o := range e.Options() {
		if o == "_netdev" {
			return NetdevYes
		}
	}
	return NetdevNo
}
