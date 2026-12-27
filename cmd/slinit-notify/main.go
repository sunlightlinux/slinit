// slinit-notify — send sd_notify messages from a shell, as systemd-notify(1).
//
// A service started with ready-notification = sd-notify (systemd's
// Type=notify) is STARTED when it sends READY=1 on $NOTIFY_SOCKET. A
// daemon linked against libsystemd does that itself; a shell script
// cannot, and systemd ships systemd-notify for it. On a system without
// systemd there is no systemd-notify, so this is its counterpart, taking
// the same options for the messages slinit acts on:
//
//	slinit-notify --ready
//	slinit-notify --status="loading cache"
//	slinit-notify WATCHDOG=1
//	slinit-notify --ready --status=up MAINPID=1234
//
// It exits 1 when $NOTIFY_SOCKET is not set (the service was not started
// with sd-notify readiness), as systemd-notify fails then. --booted
// reports whether the system runs systemd, which under slinit it does
// not: exit 1.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/getopt"
)

var notifyOptions = []getopt.Option{
	{Long: "help", Short: 'h'},
	{Long: "version"},
	{Long: "ready"},
	{Long: "reloading"},
	{Long: "stopping"},
	{Long: "pid", Arg: getopt.OptionalArg},
	{Long: "status", Arg: getopt.RequiredArg},
	{Long: "booted"},
	{Long: "no-block"},
	{Long: "exec"},
	{Long: "fd", Arg: getopt.RequiredArg},
	{Long: "fdname", Arg: getopt.RequiredArg},
	{Long: "fdstore-wipe", Arg: getopt.RequiredArg},
}

var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv("NOTIFY_SOCKET"), os.Stdout, os.Stderr))
}

// run builds the message from args and sends it to socket. It returns
// the exit status.
func run(args []string, socket string, stdout, stderr io.Writer) int {
	var lines []string
	var fds []int
	var fdName, wipe string
	wipeSet := false
	block, doExec := true, false
	var cmdline []string
	// The command after ";" belongs to --exec, not to the option parser:
	// its own options ("ls -l") must reach it untouched.
	head := args
	var tail []string
	if semi := slices.Index(args, ";"); semi >= 0 {
		head, tail = args[:semi], args[semi+1:]
	}
	found, plain, perr := getopt.Parse("slinit-notify", head, notifyOptions)
	for _, f := range found {
		switch f.Name {
		case "exec":
			doExec = true
		case "fd":
			n, err := strconv.Atoi(f.Value)
			var st unix.Stat_t
			if err != nil || n < 0 || unix.Fstat(n, &st) != nil {
				fmt.Fprintf(stderr, "slinit-notify: --fd=%s is not an open descriptor\n", f.Value)
				return 1
			}
			fds = append(fds, n)
		case "fdname":
			fdName = f.Value
		case "fdstore-wipe":
			// An empty glob wipes everything, as systemd-notify says.
			wipe, wipeSet = f.Value, true
			if wipe == "" {
				wipe = "*"
			}
		case "version":
			fmt.Fprintf(stdout, "slinit-notify %s\n", version)
			return 0
		case "help":
			usage(stdout)
			return 0
		case "booted":
			// systemd-notify --booted: is this system running systemd?
			return 1
		case "ready":
			lines = append(lines, "READY=1")
		case "reloading":
			// With the CLOCK_MONOTONIC time, as systemd-notify sends it:
			// a reload-notify (Type=notify-reload) manager counts a
			// RELOADING=1 only with a timestamp no older than its signal.
			var ts unix.Timespec
			_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
			lines = append(lines, "RELOADING=1", "MONOTONIC_USEC="+strconv.FormatInt(ts.Nano()/1000, 10))
		case "stopping":
			lines = append(lines, "STOPPING=1")
		case "no-block":
			// Return once the message is sent, without the barrier.
			block = false
		case "status":
			lines = append(lines, "STATUS="+f.Value)
		case "pid":
			p := f.Value
			switch p {
			case "", "auto", "parent":
				p = strconv.Itoa(os.Getppid())
			case "self":
				p = strconv.Itoa(os.Getpid())
			}
			if n, err := strconv.Atoi(p); err != nil || n <= 0 {
				fmt.Fprintf(stderr, "slinit-notify: invalid --pid %q\n", p)
				return 1
			}
			lines = append(lines, "MAINPID="+p)
		}
	}
	if perr != nil {
		fmt.Fprintf(stderr, "%v\n", perr)
		usage(stderr)
		return 1
	}
	for _, a := range plain {
		// VARIABLE=VALUE, sent as it is (WATCHDOG=1, ERRNO=5, ...).
		if k, _, ok := strings.Cut(a, "="); !ok || k == "" || strings.ContainsAny(a, "\n") {
			fmt.Fprintf(stderr, "slinit-notify: %q is not VARIABLE=VALUE\n", a)
			return 1
		}
		lines = append(lines, a)
	}
	if doExec {
		cmdline = tail
		if len(cmdline) > 0 && cmdline[0] == "--" {
			cmdline = cmdline[1:] // as before: "--" may open the command
		}
	} else if len(tail) > 0 || slices.Contains(args, ";") {
		fmt.Fprintf(stderr, "slinit-notify: \";\" is not VARIABLE=VALUE\n")
		return 1
	}
	if len(fds) > 0 && wipeSet {
		fmt.Fprintln(stderr, "slinit-notify: --fdstore-wipe may not be combined with --fd")
		return 1
	}
	if fdName != "" && len(fds) == 0 {
		fmt.Fprintln(stderr, "slinit-notify: --fdname needs --fd")
		return 1
	}
	if len(fds) > 0 {
		// The descriptors go to the fd store, as systemd-notify --fd.
		lines = append(lines, "FDSTORE=1")
		if fdName != "" {
			lines = append(lines, "FDNAME="+fdName)
		}
	}
	if wipeSet {
		lines = append(lines, "FDSTOREWIPE="+wipe)
	}
	if doExec && len(cmdline) == 0 {
		fmt.Fprintln(stderr, "slinit-notify: --exec needs \";\" and a command line after it")
		return 1
	}
	if len(lines) == 0 {
		fmt.Fprintln(stderr, "slinit-notify: nothing to send")
		usage(stderr)
		return 1
	}
	if err := sendFDs(socket, strings.Join(lines, "\n"), fds, block); err != nil {
		fmt.Fprintf(stderr, "slinit-notify: %v\n", err)
		return 1
	}
	if doExec {
		// The descriptors handed to the store are not the command's, as
		// systemd-notify closes them before it executes.
		for _, fd := range fds {
			if fd > 2 {
				unix.Close(fd)
			}
		}
		path, err := exec.LookPath(cmdline[0])
		if errors.Is(err, exec.ErrDot) {
			err = nil // found through "." in PATH: execvp would run it
		}
		if err == nil {
			err = syscall.Exec(path, cmdline, os.Environ())
		}
		fmt.Fprintf(stderr, "slinit-notify: cannot run %s: %v\n", cmdline[0], err)
		return 1
	}
	return 0
}

// send writes msg as one datagram to the notify socket: a path, or an
// abstract socket written "@name" as in systemd. With block it then
// waits on a barrier, as systemd-notify does (sd_notify_barrier): a
// BARRIER=1 datagram carrying the write end of a pipe, which the
// service manager closes once it has handled every message before it.
// Until then this process is alive, so the manager can still tell it
// belongs to the service: exiting at once, it was often gone when slinit
// read the message, and READY=1 was refused as a stranger's.
func send(socket, msg string, block bool) error { return sendFDs(socket, msg, nil, block) }

// sendFDs is send with descriptors attached (SCM_RIGHTS).
func sendFDs(socket, msg string, fds []int, block bool) error {
	if socket == "" {
		return errors.New("$NOTIFY_SOCKET is not set: the service does not use sd-notify readiness")
	}
	name := socket
	if strings.HasPrefix(name, "@") {
		name = "\x00" + name[1:]
	} else if !strings.HasPrefix(name, "/") {
		return fmt.Errorf("$NOTIFY_SOCKET %q is neither a path nor an abstract socket", socket)
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: name, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	if len(fds) == 0 {
		if _, err := conn.Write([]byte(msg)); err != nil {
			return err
		}
	} else {
		raw, err := conn.SyscallConn()
		if err != nil {
			return err
		}
		var serr error
		if err := raw.Write(func(fd uintptr) bool {
			serr = syscall.Sendmsg(int(fd), []byte(msg), syscall.UnixRights(fds...), nil, 0)
			return serr != syscall.EAGAIN
		}); err != nil {
			return err
		}
		if serr != nil {
			return serr
		}
	}
	if !block {
		return nil
	}
	return barrier(conn)
}

// barrierTimeout bounds the wait, as systemd's 5 seconds do: a manager
// that never closes the descriptor does not hang the script.
var barrierTimeout = 5 * time.Second

func barrier(conn *net.UnixConn) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	// sendmsg on the connected socket itself: net's WriteMsgUnix
	// refuses a connected unixgram socket.
	raw, err := conn.SyscallConn()
	if err != nil {
		w.Close()
		return err
	}
	var serr error
	err = raw.Write(func(fd uintptr) bool {
		serr = syscall.Sendmsg(int(fd), []byte("BARRIER=1"), syscall.UnixRights(int(w.Fd())), nil, 0)
		return serr != syscall.EAGAIN
	})
	w.Close()
	if err == nil {
		err = serr
	}
	if err != nil {
		return fmt.Errorf("barrier: %w", err)
	}
	_ = r.SetReadDeadline(time.Now().Add(barrierTimeout))
	var b [1]byte
	if _, err := r.Read(b[:]); err != nil && !errors.Is(err, io.EOF) {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return errors.New("the service manager did not answer the barrier within 5s; the message was sent")
		}
		return fmt.Errorf("barrier: %w", err)
	}
	return nil
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: slinit-notify [OPTIONS] [VARIABLE=VALUE...]

Send an sd_notify message to the service manager ($NOTIFY_SOCKET).

  --ready            the service is ready (READY=1)
  --reloading        the service is reloading (RELOADING=1)
  --stopping         the service is stopping (STOPPING=1)
  --status=TEXT      a status line (STATUS=TEXT)
  --pid[=PID]        the service's main pid (MAINPID=); parent by default
  --booted           exit 0 if the system runs systemd (never, under slinit)
  --no-block         return once sent, without waiting for the manager
  --fd=N             pass descriptor N to the fd store (FDSTORE=1); repeatable
  --fdname=NAME      name for the --fd descriptors (FDNAME=)
  --fdstore-wipe=GLOB  remove the stored descriptors whose names match
  --exec             after the message, run the command that follows ";"
  --version          print the version
  --help             show this help

Any VARIABLE=VALUE is sent as it is, e.g. WATCHDOG=1.
`)
}
