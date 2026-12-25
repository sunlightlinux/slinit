package main

import (
	"fmt"
	"net"
	"os"
	"time"
)

// syslogSocket is where a syslog daemon, or slinit itself, listens. A
// test replaces it.
var syslogSocket = "/dev/log"

// syslogTimeout bounds a message: with a log daemon that does not read,
// a supervisor that gives up is not to wait for it.
const syslogTimeout = time.Second

// superErrorf reports why the daemon does not run. The supervisor has no
// terminal, and stderr only with --verbose: the system log, daemon.err as
// for OpenRC, is the one place where anyone can read it.
func superErrorf(opts Options, format string, args ...any) {
	superLogf(opts, format, args...)
	conn, err := net.DialTimeout("unixgram", syslogSocket, syslogTimeout)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(syslogTimeout))
	const daemonErr = 3<<3 | 3
	_, _ = fmt.Fprintf(conn, "<%d>%s supervise-daemon[%d]: %s: %s", daemonErr,
		time.Now().Format(time.Stamp), os.Getpid(), opts.Service, fmt.Sprintf(format, args...))
}
