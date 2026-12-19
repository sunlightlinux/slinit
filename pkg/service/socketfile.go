package service

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

// socketFile is a Unix socket file slinit bound for socket-listen: its
// path, and the device and inode of the file and of the directory it
// was bound in. closeSocket removes exactly these, so what it unlinks
// is what openSocketsAt made, whatever the configuration says by then.
//
// It used to remove every path the current socket-listen named. A
// reload updates the record in place while the socket stays open (and
// openSocketsAt does not run again for an open socket), so a socket-listen
// changed from /run/a.sock to /run/b.sock left /run/a.sock behind and
// removed /run/b.sock — a path slinit never bound, and possibly someone
// else's file. The failure path had the same flaw: when a later
// socket-listen failed because its path was a regular file, the cleanup
// removed that file.
type socketFile struct {
	path           string
	dirDev, dirIno uint64
	dev, ino       uint64
}

// recordSocketFileAt notes the socket file the socket sfd was just bound
// to as base in the directory open at dfd (named path). That file must be
// there: bind(2) goes by path, so a directory on the path swapped for a
// symlink between the resolution and the bind put it elsewhere, and the
// start fails rather than record (and at the stop remove), or chmod and
// chown, a file in the wrong place. It is identified as the file sfd is
// bound to (checkBoundHere), not merely as a socket of that name, which
// the user who swapped the directory can bind there themselves.
func (s *ProcessService) recordSocketFileAt(dfd int, base, path string, sfd int) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	var dst, fst unix.Stat_t
	if unix.Fstat(dfd, &dst) != nil ||
		unix.Fstatat(dfd, base, &fst, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		fst.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return fmt.Errorf("socket %s: not bound in the directory resolved for it", path)
	}
	if err := checkBoundHere(sfd, &fst, uint32(os.Geteuid())); err != nil {
		return fmt.Errorf("socket %s: not bound in the directory resolved for it "+
			"(a directory on the path was replaced while it was bound): %v", path, err)
	}
	// The one of a listener opened again (reopenDeadSockets) is gone.
	s.socketFiles = slices.DeleteFunc(s.socketFiles, func(f socketFile) bool { return f.path == abs })
	s.socketFiles = append(s.socketFiles, socketFile{
		path:   abs,
		dirDev: uint64(dst.Dev), dirIno: uint64(dst.Ino),
		dev: uint64(fst.Dev), ino: uint64(fst.Ino),
	})
	return nil
}

// removeSocketFiles unlinks the socket files recordSocketFile noted,
// each only if it is still the same socket inode in the same directory
// (opened without following a swapped-in symlink), and forgets them.
func (s *ProcessService) removeSocketFiles() {
	for _, f := range s.socketFiles {
		dir, base := filepath.Split(f.path)
		dfd, err := openLinkDir(dir)
		if err != nil {
			continue
		}
		var dst, fst unix.Stat_t
		if unix.Fstat(dfd, &dst) == nil && uint64(dst.Dev) == f.dirDev && uint64(dst.Ino) == f.dirIno &&
			unix.Fstatat(dfd, base, &fst, unix.AT_SYMLINK_NOFOLLOW) == nil &&
			fst.Mode&unix.S_IFMT == unix.S_IFSOCK && uint64(fst.Dev) == f.dev && uint64(fst.Ino) == f.ino {
			_ = unix.Unlinkat(dfd, base, 0)
		}
		unix.Close(dfd)
	}
	s.socketFiles = nil
}
