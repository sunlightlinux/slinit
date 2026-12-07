package service

import (
	"encoding/binary"
	"fmt"
	"math"

	"golang.org/x/sys/unix"
)

// unix_diag constants (linux/unix_diag.h); x/sys/unix does not have them.
const (
	udiagShowVFS = 0x2 // UDIAG_SHOW_VFS
	unixDiagVFS  = 1   // UNIX_DIAG_VFS
	diagReqLen   = unix.SizeofNlMsghdr + 24
	diagMsgLen   = 16 // struct unix_diag_msg
)

// socketVFS is unixSocketVFS; tests replace it to take the fallback.
var socketVFS = unixSocketVFS

// unixSocketVFS asks the kernel which file the Unix socket sfd is bound
// to: NETLINK_SOCK_DIAG's unix_diag, looked up by the socket's own inode
// (fstat on sfd), with UDIAG_SHOW_VFS. It returns the device and inode
// of the socket file as the kernel keeps them: dev is the kernel's
// internal dev_t (major<<20|minor), ino the low 32 bits of the inode
// number. Any failure is returned as an error: a kernel without
// CONFIG_UNIX_DIAG (ENOENT) or without sock_diag (EPROTONOSUPPORT), an
// LSM denial. The request is answered while sendto runs, so the
// non-blocking receive never waits. sendto itself can: where unix_diag
// is a module not yet loaded, the kernel runs modprobe for it and waits
// for that, once per load of the module (on every query where the
// module is missing).
func unixSocketVFS(sfd int) (dev, ino uint32, err error) {
	var sst unix.Stat_t
	if err := unix.Fstat(sfd, &sst); err != nil {
		return 0, 0, err
	}
	if sst.Ino > math.MaxUint32 {
		return 0, 0, unix.EOVERFLOW
	}
	nl, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return 0, 0, err
	}
	defer unix.Close(nl)
	ne := binary.NativeEndian
	req := make([]byte, diagReqLen)
	ne.PutUint32(req[0:], diagReqLen)
	ne.PutUint16(req[4:], unix.SOCK_DIAG_BY_FAMILY)
	ne.PutUint16(req[6:], unix.NLM_F_REQUEST)
	ne.PutUint32(req[8:], 1) // nlmsg_seq
	// struct unix_diag_req: family, protocol, pad, states, ino, show,
	// cookie[2] (INET_DIAG_NOCOOKIE: not checked).
	req[16] = unix.AF_UNIX
	ne.PutUint32(req[24:], uint32(sst.Ino))
	ne.PutUint32(req[28:], udiagShowVFS)
	ne.PutUint32(req[32:], math.MaxUint32)
	ne.PutUint32(req[36:], math.MaxUint32)
	if err := unix.Sendto(nl, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return 0, 0, err
	}
	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(nl, buf, 0)
	if err != nil {
		return 0, 0, err
	}
	buf = buf[:n]
	if n < unix.SizeofNlMsghdr {
		return 0, 0, unix.EBADMSG
	}
	mlen := int(ne.Uint32(buf[0:]))
	if mlen < unix.SizeofNlMsghdr || mlen > n {
		return 0, 0, unix.EBADMSG
	}
	buf = buf[:mlen]
	switch ne.Uint16(buf[4:]) {
	case unix.NLMSG_ERROR:
		if len(buf) < unix.SizeofNlMsghdr+4 {
			return 0, 0, unix.EBADMSG
		}
		if e := -int32(ne.Uint32(buf[16:])); e > 0 {
			return 0, 0, unix.Errno(e)
		}
		return 0, 0, unix.EBADMSG
	case unix.SOCK_DIAG_BY_FAMILY:
	default:
		return 0, 0, unix.EBADMSG
	}
	if len(buf) < unix.SizeofNlMsghdr+diagMsgLen || ne.Uint32(buf[20:]) != uint32(sst.Ino) {
		return 0, 0, unix.EBADMSG
	}
	for a := buf[unix.SizeofNlMsghdr+diagMsgLen:]; len(a) >= 4; {
		alen := int(ne.Uint16(a[0:]))
		if alen < 4 || alen > len(a) {
			break
		}
		if ne.Uint16(a[2:]) == unixDiagVFS && alen >= 12 {
			// struct unix_diag_vfs: udiag_vfs_ino, udiag_vfs_dev.
			return ne.Uint32(a[8:]), ne.Uint32(a[4:]), nil
		}
		alen = (alen + 3) &^ 3
		if alen > len(a) {
			break
		}
		a = a[alen:]
	}
	// A socket bound to a path always has the attribute.
	return 0, 0, fmt.Errorf("sock_diag: no UNIX_DIAG_VFS")
}

// checkBoundHere checks that fst, the file found at the socket's name in
// the directory resolved for it, is the file the socket sfd was bound
// to. bind(2) goes by path, so a directory on the path renamed away and
// replaced by a symlink in between put root's socket in the link's
// target, while the user who did it can bind a socket of that name in
// the renamed directory, which the resolved descriptor still holds.
//
// The kernel says which file the socket is bound to (unixSocketVFS); its
// inode must be fst's. Its device is the superblock's, which is st_dev
// on most filesystems but not on btrfs (each subvolume reports its own)
// or an overlayfs over several filesystems; where they differ, and
// where the kernel cannot say (no CONFIG_UNIX_DIAG), the file must also
// be owned by euid, which a socket another user bound is not. Either way
// it must have one link: a hard link of root's socket (with
// fs.protected_hardlinks off), which the kernel would vouch for, or of
// another daemon's, which the owner check would pass, is refused.
func checkBoundHere(sfd int, fst *unix.Stat_t, euid uint32) error {
	if fst.Nlink != 1 {
		return fmt.Errorf("it has %d links", fst.Nlink)
	}
	dev, ino, err := socketVFS(sfd)
	if err == nil {
		if ino != uint32(fst.Ino) {
			return fmt.Errorf("the socket was bound to another file (device %d:%d inode %d)",
				dev>>20, dev&0xfffff, ino)
		}
		if fdev := uint64(fst.Dev); dev>>20 == unix.Major(fdev) && dev&0xfffff == unix.Minor(fdev) {
			return nil
		}
		err = fmt.Errorf("device %d:%d is not st_dev %d:%d", dev>>20, dev&0xfffff,
			unix.Major(uint64(fst.Dev)), unix.Minor(uint64(fst.Dev)))
	}
	if fst.Uid != euid {
		return fmt.Errorf("it is owned by %d, not %d (sock_diag: %v)", fst.Uid, euid, err)
	}
	return nil
}
