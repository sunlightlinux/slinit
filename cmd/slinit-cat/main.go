// slinit-cat — systemd-cat(1) for slinit's journal.
//
// Connects a command's output, or its own standard input, to the log:
//
//	slinit-cat -t backup rsync -a /home /mnt/backup
//	echo "disk swapped" | slinit-cat -t ops -p warning
//
// Every line becomes one message on /dev/log, the socket slinit itself
// serves into the journal (and a syslog daemon, where one owns it, into
// its files). That is the only way into slinit's journal a client has:
// systemd's native and stream sockets do not exist, and events.sock is
// PID 1's own channel to slinit-journald. So the sender the journal
// records (_PID, _COMM) is slinit-cat, not the command, which systemd-cat
// would exec into; the identifier (-t, by default the command's name) is
// what names the command.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

var version = "dev"

// syslogSocket is where the lines go; a variable for the tests.
var syslogSocket = "/dev/log"

// maxLine bounds one message. /dev/log keeps 8 KiB of a non-root
// sender's message, so a longer line is sent in pieces of that size, as
// journald splits an overlong stream line, rather than cut short.
const maxLine = 8 * 1024

const logUser = 1 << 3 // LOG_USER: the facility, as syslog(3)'s default

type options struct {
	ident        string
	prio         int
	stderrPrio   int
	levelPrefix  bool
	command      []string
	help, setErr bool
}

func main() {
	os.Exit(run(os.Args, os.Stdin, os.Stderr))
}

func run(argv []string, stdin io.Reader, stderr io.Writer) int {
	if len(argv) == 2 && argv[1] == "--version" {
		fmt.Printf("slinit-cat %s\n", version)
		return 0
	}
	o, err := parseArgs(argv[1:])
	if err != nil {
		fmt.Fprintf(stderr, "slinit-cat: %v\n", err)
		return 1
	}
	if o.help {
		usage(os.Stdout)
		return 0
	}
	if o.ident == "" {
		if len(o.command) > 0 {
			o.ident = filepath.Base(o.command[0])
		} else {
			o.ident = filepath.Base(argv[0])
		}
	}
	// A file name may hold blanks, which end an identifier on /dev/log
	// (-t refuses them).
	o.ident = strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\n", r) {
			return '_'
		}
		return r
	}, o.ident)
	c, err := net.Dial("unixgram", syslogSocket)
	if err != nil {
		fmt.Fprintf(stderr, "slinit-cat: cannot reach the log: %v\n", err)
		return 1
	}
	conn := &logConn{c: c}
	defer conn.close(stderr)

	out := &lineWriter{conn: conn, ident: o.ident, prio: o.prio, levelPrefix: o.levelPrefix}
	if len(o.command) == 0 {
		_, err := io.Copy(out, stdin)
		if ferr := out.flush(); err == nil {
			err = ferr
		}
		if err != nil {
			fmt.Fprintf(stderr, "slinit-cat: %v\n", err)
			return 1
		}
		return 0
	}

	cmd := exec.Command(o.command[0], o.command[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout, cmd.Stderr = out, out // one pipe: the lines keep their order
	var errw *lineWriter
	if o.stderrPrio != o.prio {
		errw = &lineWriter{conn: conn, ident: o.ident, prio: o.stderrPrio, levelPrefix: o.levelPrefix}
		cmd.Stderr = errw
	}
	code := runCommand(cmd, stderr)
	out.flush()
	if errw != nil {
		errw.flush()
	}
	return code
}

func parseArgs(argv []string) (options, error) {
	o := options{prio: 6, levelPrefix: true}
	i := 0
	for ; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		name, val, hasVal := strings.Cut(a, "=")
		// -tNAME and -pPRIO, as getopt takes them.
		if !strings.HasPrefix(a, "--") && len(a) > 2 {
			name, val, hasVal = a[:2], a[2:], true
		}
		switch name {
		case "-h", "--help":
			o.help = true
			return o, nil
		case "-t", "--identifier", "-p", "--priority", "--stderr-priority", "--level-prefix":
		default:
			return o, fmt.Errorf("unknown option %q", a)
		}
		if !hasVal {
			if i+1 >= len(argv) {
				return o, fmt.Errorf("%s requires an argument", name)
			}
			i++
			val = argv[i]
		}
		var err error
		switch name {
		case "-t", "--identifier":
			if strings.ContainsAny(val, " \t\n") {
				return o, fmt.Errorf("identifier %q contains whitespace", val)
			}
			o.ident = val
		case "-p", "--priority":
			o.prio, err = parsePriority(val)
		case "--stderr-priority":
			o.stderrPrio, err = parsePriority(val)
			o.setErr = true
		case "--level-prefix":
			o.levelPrefix, err = parseBool(val)
		}
		if err != nil {
			return o, err
		}
	}
	o.command = argv[i:]
	if !o.setErr {
		o.stderrPrio = o.prio
	}
	return o, nil
}

var priorityNames = []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}

// parsePriority takes a level name or its number, 0 to 7.
func parsePriority(s string) (int, error) {
	for i, n := range priorityNames {
		if s == n {
			return i, nil
		}
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 && n <= 7 {
		return n, nil
	}
	return 0, fmt.Errorf("invalid priority %q: a name (emerg ... debug) or 0-7", s)
}

// parseBool is systemd's parse_boolean.
func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "1", "yes", "y", "true", "t", "on":
		return true, nil
	case "0", "no", "n", "false", "f", "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean %q", s)
}

// lineWriter sends each line written to it as one syslog datagram.
// exec.Cmd gives each writer its own copying goroutine, and a single one
// when stdout and stderr share it, so it needs no lock.
// logConn is the /dev/log socket shared by the stdout and stderr
// writers. A send that fails is retried once on a fresh socket — PID 1
// or a syslog daemon may have rebound /dev/log — and then dropped and
// counted: returning the error would make os/exec close the command's
// pipe, and the backup being logged would die of SIGPIPE.
type logConn struct {
	mu      sync.Mutex
	c       net.Conn
	dropped int
}

func (l *logConn) send(msg []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, err := l.c.Write(msg); err == nil {
		return
	}
	if c, err := net.Dial("unixgram", syslogSocket); err == nil {
		l.c.Close()
		l.c = c
		if _, err := l.c.Write(msg); err == nil {
			return
		}
	}
	l.dropped++
}

func (l *logConn) close(stderr io.Writer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped > 0 {
		fmt.Fprintf(stderr, "slinit-cat: %d line(s) could not be logged\n", l.dropped)
	}
	l.c.Close()
}

type lineWriter struct {
	conn        *logConn
	ident       string
	prio        int
	levelPrefix bool
	buf         []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			if len(w.buf) < maxLine {
				return len(p), nil
			}
			i = maxLine
		} else if i > maxLine {
			i = maxLine
		}
		line := w.buf[:i]
		if i < len(w.buf) && w.buf[i] == '\n' {
			i++
		}
		w.send(line)
		w.buf = w.buf[i:]
	}
}

// flush sends a last line that had no newline.
func (w *lineWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	w.send(w.buf)
	w.buf = nil
	return nil
}

func (w *lineWriter) send(line []byte) {
	prio := w.prio
	if w.levelPrefix {
		// "<N>" at the start of a line sets that line's level, as
		// sd-daemon(3) prefixes do.
		if len(line) >= 3 && line[0] == '<' && line[1] >= '0' && line[1] <= '7' && line[2] == '>' {
			prio = int(line[1] - '0')
			line = line[3:]
		}
	}
	w.conn.send([]byte(fmt.Sprintf("<%d>%s: %s", logUser|prio, w.ident, line)))
}

// runCommand runs cmd and returns its exit status, 128+N when signal N
// killed it. SIGTERM and SIGHUP are passed on, and SIGINT unless it came
// from the terminal, which sent it to the command too.
func runCommand(cmd *exec.Cmd, stderr io.Writer) int {
	sigs := make(chan os.Signal, 4)
	// A SIGHUP or SIGINT ignored at our start (nohup, a script's
	// "cmd &") is the command's to ignore too: Notify would take it over,
	// and a signal that is handled has the default action after exec.
	forward := []os.Signal{syscall.SIGTERM}
	for _, s := range []os.Signal{syscall.SIGINT, syscall.SIGHUP} {
		if !signal.Ignored(s) {
			forward = append(forward, s)
		}
	}
	signal.Notify(sigs, forward...)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "slinit-cat: cannot run %s: %v\n", cmd.Args[0], err)
		return 1
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sigs:
				if s == syscall.SIGINT && terminalSentIt() {
					continue
				}
				_ = cmd.Process.Signal(s)
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	close(done)
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		// The command ran, but its output could not all be logged.
		fmt.Fprintf(stderr, "slinit-cat: %v\n", err)
	}
	ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}

// terminalSentIt: this process is in the foreground of its controlling
// terminal, so a SIGINT is most likely the terminal's ^C.
func terminalSentIt() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close()
	pgrp, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == unix.Getpgrp()
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: slinit-cat [OPTIONS] [COMMAND [ARGS...]]

Run COMMAND with its output connected to the log, or log standard input,
as systemd-cat.

  -t --identifier=STRING     Identifier of the messages (default: the
                             command's name)
  -p --priority=PRIORITY     Level of stdout lines: emerg, alert, crit,
                             err, warning, notice, info (default), debug
     --stderr-priority=PRIO  Level of stderr lines (default: --priority)
     --level-prefix=BOOL     Read "<N>" level prefixes (default yes)
  -h --help                  Show this help
     --version               Show the version
`)
}
