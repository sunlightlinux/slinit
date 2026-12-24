package bpfiface

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// lookupTimeout bounds the lookup of a service's interfaces. PID 1 waits
// for it, and the kernel answers only once it has the lock that whoever
// configures the network holds.
var lookupTimeout = 5 * time.Second

// lookUp returns the index of each interface, 0 for one that does not
// exist. A lookup that takes too long is given up, and left to end.
func lookUp(names []string) ([]int, error) {
	if len(names) == 0 {
		return nil, nil
	}
	type result struct {
		found []int
		err   error
	}
	done := make(chan result, 1)
	ask := index
	crashguard.Go("bpfiface.lookUp", func() {
		found := make([]int, len(names))
		for i, n := range names {
			switch at, err := ask(n); {
			case errors.Is(err, unix.ENODEV):
			case err != nil:
				done <- result{nil, fmt.Errorf("network interface %s: %w", n, err)}
				return
			default:
				found[i] = at
			}
		}
		done <- result{found, nil}
	})
	t := time.NewTimer(lookupTimeout)
	defer t.Stop()
	select {
	case r := <-done:
		return r.found, r.err
	case <-t.C:
		return nil, fmt.Errorf("the kernel did not look the network interfaces up within %v", lookupTimeout)
	}
}

// index is the index of the network interface called name, which may be an
// alternative name; ENODEV when there is none. A test replaces it. It asks
// over rtnetlink: for a name that does not exist SIOCGIFINDEX has the
// kernel run modprobe, and waits for it.
var index = func(name string) (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	tv := unix.NsecToTimeval(int64(lookupTimeout))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		return 0, err
	}
	if err := unix.Sendto(fd, linkRequest(name), 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return 0, err
	}
	buf := make([]byte, 64<<10)
	for {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if sa, ok := from.(*unix.SockaddrNetlink); !ok || sa.Pid != 0 {
			continue // not from the kernel
		}
		return linkIndex(buf[:n])
	}
}

const skipStats = 1 << 3 // RTEXT_FILTER_SKIP_STATS

// linkRequest is an RTM_GETLINK for one interface by name.
func linkRequest(name string) []byte {
	ne := binary.NativeEndian
	b := make([]byte, unix.SizeofNlMsghdr+unix.SizeofIfInfomsg)
	attr := func(typ uint16, data []byte) {
		b = ne.AppendUint16(b, uint16(unix.SizeofRtAttr+len(data)))
		b = ne.AppendUint16(b, typ)
		b = append(b, data...)
		for len(b)%unix.NLMSG_ALIGNTO != 0 {
			b = append(b, 0)
		}
	}
	// IFLA_IFNAME holds 15 bytes, and finds an alternative name too.
	typ := uint16(unix.IFLA_IFNAME)
	if len(name) >= unix.IFNAMSIZ {
		typ = unix.IFLA_ALT_IFNAME
	}
	attr(typ, append([]byte(name), 0))
	attr(unix.IFLA_EXT_MASK, ne.AppendUint32(nil, skipStats))
	ne.PutUint32(b[0:], uint32(len(b)))
	ne.PutUint16(b[4:], unix.RTM_GETLINK)
	ne.PutUint16(b[6:], unix.NLM_F_REQUEST)
	ne.PutUint32(b[8:], 1)
	return b
}

// linkIndex reads the answer: the interface, or the error.
func linkIndex(b []byte) (int, error) {
	ne := binary.NativeEndian
	if len(b) >= unix.SizeofNlMsghdr+4 {
		switch body := b[unix.SizeofNlMsghdr:]; ne.Uint16(b[4:]) {
		case unix.NLMSG_ERROR:
			if e := int32(ne.Uint32(body)); e < 0 {
				return 0, unix.Errno(-e)
			}
		case unix.RTM_NEWLINK:
			if len(body) >= unix.SizeofIfInfomsg {
				if i := int32(ne.Uint32(body[4:])); i > 0 {
					return int(i), nil
				}
			}
		}
	}
	return 0, errors.New("unexpected answer from rtnetlink")
}
