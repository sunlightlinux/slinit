package shutdown

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// UnixDgramQlenPath is net.unix.max_dgram_qlen: how many datagrams may
// wait on a Unix datagram socket before a sender blocks.
const UnixDgramQlenPath = "/proc/sys/net/unix/max_dgram_qlen"

// UnixDgramQlen is what RaiseUnixDgramQlen raises the limit to:
// systemd's value, an 8 MiB socket buffer of full Ethernet frames.
const UnixDgramQlen = 5540

// RaiseUnixDgramQlen raises the limit at path to UnixDgramQlen when it
// is lower, and reports the value it found. A socket takes the limit
// when it is created, so this has to come before /dev/log and the
// services' sockets are made: a sysctl.conf line is applied too late
// for those. A value already as high, an administrator's on the kernel
// command line, is left alone.
func RaiseUnixDgramQlen(path string) (old int, raised bool, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false, err
	}
	old, err = strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", path, err)
	}
	if old >= UnixDgramQlen {
		return old, false, nil
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(UnixDgramQlen)+"\n"), 0o644); err != nil {
		return old, false, err
	}
	return old, true, nil
}
