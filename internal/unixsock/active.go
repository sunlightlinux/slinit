package unixsock

import (
	"errors"
	"net"
	"syscall"
	"time"
)

// Active reports whether something is bound to the Unix socket at path, for
// a daemon about to replace a file a dead instance left there. network is
// the kind the caller is going to listen on, "unix" or "unixgram".
//
// A stale file refuses the connection. A listener whose queue is full
// (EAGAIN) is alive and behind with its work, and only a bound socket, of
// another type, answers EPROTOTYPE. Any other error counts as stale.
func Active(network, path string) bool {
	c, err := net.DialTimeout(network, path, time.Second)
	if err != nil {
		return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EPROTOTYPE)
	}
	c.Close()
	return true
}
