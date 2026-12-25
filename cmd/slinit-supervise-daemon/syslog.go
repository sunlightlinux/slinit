package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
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
//
// Without one, as in many containers, --start says it, if it still waits.
func superErrorf(opts Options, format string, args ...any) {
	superLogf(opts, format, args...)
	msg := opts.Service + ": " + fmt.Sprintf(format, args...)
	if logError(msg) != nil && startReport != nil {
		_, _ = fmt.Fprintln(startReport, msg) // EPIPE: --start has returned
	}
}

func logError(msg string) error {
	conn, err := net.DialTimeout("unixgram", syslogSocket, syslogTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(syslogTimeout))
	const daemonErr = 3<<3 | 3
	_, err = fmt.Fprintf(conn, "<%d>%s supervise-daemon[%d]: %s", daemonErr,
		time.Now().Format(time.Stamp), os.Getpid(), msg)
	return err
}

// startReport is the pipe to the --start that started this supervisor.
var startReport *os.File

// startReportFD is its descriptor in the supervisor.
const startReportFD = 3

// openStartReport takes the pipe over, and keeps it from the daemon and
// its loggers.
func openStartReport() {
	var st unix.Stat_t
	if unix.Fstat(startReportFD, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO {
		return
	}
	unix.CloseOnExec(startReportFD)
	_ = unix.SetNonblock(startReportFD, true) // never wait for a --start that does not read
	startReport = os.NewFile(startReportFD, "start")
}

// readStartReport is what a supervisor that has ended wrote to r.
func readStartReport(r *os.File) string {
	_ = r.SetReadDeadline(time.Now().Add(syslogTimeout))
	b, _ := io.ReadAll(io.LimitReader(r, 4096))
	return strings.TrimSpace(string(b))
}
