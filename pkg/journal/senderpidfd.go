package journal

import (
	"encoding/binary"
	"errors"

	"golang.org/x/sys/unix"
)

// What a sender's /proc entry says is read after its datagram arrived.
// The sender may have exited by then and its pid may be another process's,
// whose name the message would get. The pidfd the kernel attaches with
// SO_PASSPIDFD (Linux 6.5) tells: as long as the process it refers to is
// there, the pid is its own.

// SenderOOBSize is the ancillary data of a datagram on a socket with
// SO_PASSCRED and SO_PASSPIDFD.
var SenderOOBSize = unix.CmsgSpace(unix.SizeofUcred) + unix.CmsgSpace(4)

// PassSenderPidfd asks for the pidfd of every sender on the socket. Best
// effort: an older kernel has the credentials only.
func PassSenderPidfd(fd int) {
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PASSPIDFD, 1)
}

// SenderGone reports whether the sender of the datagram with the ancillary
// data oob has exited and been reaped, so that its pid may be another
// process's. Asked after /proc was read, false means that what was read is
// the sender's. It is false as well where it cannot be known.
func SenderGone(oob []byte) bool {
	fd, ok := senderPidfd(oob)
	if !ok {
		return false
	}
	if fd < 0 {
		// The kernel passes on why it made none: the process was gone
		// already, with an errno that depends on its version.
		return fd == -int(unix.ESRCH) || fd == -int(unix.EINVAL)
	}
	return errors.Is(unix.PidfdSendSignal(fd, 0, nil, 0), unix.ESRCH)
}

// CloseSenderPidfd closes the pidfd in oob, if there is one. To be called
// once for every datagram received.
func CloseSenderPidfd(oob []byte) {
	if fd, ok := senderPidfd(oob); ok && fd >= 0 {
		unix.Close(fd)
	}
}

func senderPidfd(oob []byte) (fd int, ok bool) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return 0, false
	}
	for _, m := range msgs {
		if m.Header.Level == unix.SOL_SOCKET && m.Header.Type == unix.SCM_PIDFD && len(m.Data) >= 4 {
			return int(int32(binary.NativeEndian.Uint32(m.Data))), true
		}
	}
	return 0, false
}
