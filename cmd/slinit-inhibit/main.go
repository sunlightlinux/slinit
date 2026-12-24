// slinit-inhibit — systemd-inhibit(1) for slinit-logind.
//
// Runs a command while holding an inhibitor lock, so the machine does
// not shut down, sleep or go idle under it:
//
//	slinit-inhibit --what=sleep --why="backup" rsync -a /home /mnt/backup
//	slinit-inhibit --list
//
// The lock is the descriptor org.freedesktop.login1.Manager.Inhibit
// returns: it lasts while the descriptor is open, and this process holds
// it until the command exits. The command does not inherit it (it is
// close-on-exec), so a daemon the command leaves behind does not keep
// the machine awake. The same works against elogind or systemd-logind.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

var version = "dev"

const (
	login1Dest   = "org.freedesktop.login1"
	login1Path   = dbus.ObjectPath("/org/freedesktop/login1")
	managerIface = "org.freedesktop.login1.Manager"
)

// inhibitor is the a(ssssuu) ListInhibitors returns.
type inhibitor struct {
	What, Who, Why, Mode string
	UID, PID             uint32
}

// login1 is what slinit-inhibit asks of org.freedesktop.login1; the
// tests stand in for the bus with it.
type login1 interface {
	// Inhibit returns the lock's descriptor, which the caller owns.
	Inhibit(what, who, why, mode string) (int, error)
	ListInhibitors() ([]inhibitor, error)
	// WatchPrepare delivers "sleep" or "go down" each time logind
	// announces PrepareForSleep(true) or PrepareForShutdown(true) for
	// one of what's operations (--signal).
	WatchPrepare(what string) (<-chan string, error)
}

type systemBus struct {
	conn        *dbus.Conn
	obj         dbus.BusObject
	interactive bool
}

// queryTimeout bounds what the bus daemon and the login manager are asked,
// as slinit-loginctl's does: one that has hung would otherwise hang the
// command, and the program it was to run never starts. A variable for the
// tests.
var queryTimeout = 25 * time.Second

func connect() (login1, error) {
	type result struct {
		conn *dbus.Conn
		err  error
	}
	// godbus has no bound of its own for a bus daemon that takes the
	// connection and says nothing.
	done := make(chan result, 1)
	go func() {
		conn, err := dbus.ConnectSystemBus()
		done <- result{conn, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		return systemBus{conn: r.conn, obj: r.conn.Object(login1Dest, login1Path), interactive: true}, nil
	case <-time.After(queryTimeout):
		return nil, fmt.Errorf("the bus daemon did not answer within %v", queryTimeout)
	}
}

// ask is a bounded call of obj; who names it in the error.
func ask(obj dbus.BusObject, who, method string, flags dbus.Flags, out any, args ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	err := obj.CallWithContext(ctx, method, flags, args...).Store(out)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s did not answer within %v", who, queryTimeout)
	}
	return err
}

func (b systemBus) login1Owner() (owner string, err error) {
	err = ask(b.conn.BusObject(), "the bus daemon", "org.freedesktop.DBus.GetNameOwner", 0, &owner, login1Dest)
	return owner, err
}

// Inhibit lets polkit's agent ask for a password, as systemd-inhibit
// does unless --no-ask-password: the block locks on shutdown and sleep
// need an administrator's consent outside a local session. Somebody typing
// a password is waited for; with nobody to ask, the answer is bounded.
func (b systemBus) Inhibit(what, who, why, mode string) (int, error) {
	var fd dbus.UnixFD
	if !b.interactive {
		err := ask(b.obj, "the login manager", managerIface+".Inhibit", 0, &fd, what, who, why, mode)
		return int(fd), err
	}
	err := dbusservice.CallMayPrompt(context.Background(), b.conn, login1Dest, login1Path, managerIface, "Inhibit",
		what, who, why, mode).Store(&fd)
	return int(fd), err
}

func (b systemBus) WatchPrepare(what string) (<-chan string, error) {
	signals := map[string]string{}
	for _, w := range strings.Split(what, ":") {
		switch w {
		case "sleep":
			signals["PrepareForSleep"] = "sleep"
		case "shutdown":
			signals["PrepareForShutdown"] = "go down"
		}
	}
	// Only logind's announcements count. Any client may broadcast a
	// signal on the system bus, so without the sender match any local
	// user could emit PrepareForShutdown(true) and have every
	// slinit-inhibit --signal send its signal; systemd-inhibit matches on
	// org.freedesktop.login1 too. The bus resolves the well-known name to
	// its owner for the match; the owner is checked again below.
	owner, err := b.login1Owner()
	if err != nil {
		return nil, fmt.Errorf("logind is not on the bus: %w", err)
	}
	for member := range signals {
		if err := b.conn.AddMatchSignal(dbus.WithMatchSender(login1Dest), dbus.WithMatchObjectPath(login1Path),
			dbus.WithMatchInterface(managerIface), dbus.WithMatchMember(member)); err != nil {
			return nil, err
		}
	}
	in := make(chan *dbus.Signal, 8)
	b.conn.Signal(in)
	out := make(chan string, 8)
	go func() {
		for sig := range in {
			op, ok := signals[strings.TrimPrefix(sig.Name, managerIface+".")]
			if !ok || sig.Path != login1Path || len(sig.Body) == 0 {
				continue
			}
			if !fromLogind(sig.Sender, owner) {
				// logind may have restarted under a new unique name: ask
				// the bus who owns login1 now before refusing.
				now, err := b.login1Owner()
				if err != nil || !fromLogind(sig.Sender, now) {
					continue
				}
				owner = now
			}
			if start, _ := sig.Body[0].(bool); start {
				select {
				case out <- op:
				default:
				}
			}
		}
	}()
	return out, nil
}

// fromLogind: a signal's sender is logind, by its unique name (what the
// bus puts in the header) or, from a test or a peer-to-peer bus, the
// well-known one.
func fromLogind(sender, owner string) bool {
	return sender != "" && (sender == owner || sender == login1Dest)
}

func (b systemBus) ListInhibitors() ([]inhibitor, error) {
	var out []inhibitor
	err := ask(b.obj, "the login manager", managerIface+".ListInhibitors", 0, &out)
	return out, err
}

type options struct {
	what, who, why, mode string
	list, noLegend       bool
	json                 string // --json: "", "pretty" or "short"
	noAskPassword        bool
	signal               syscall.Signal // --signal; 0 for none
	command              []string
	// filter is what --what, --who, --why and --mode given on the
	// command line make of --list.
	filter listFilter
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, connect))
}

func run(args []string, stdout, stderr io.Writer, connect func() (login1, error)) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintf(stdout, "slinit-inhibit %s\n", version)
		return 0
	}
	o, help, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "slinit-inhibit: %v\n", err)
		return 1
	}
	if help {
		usage(stdout)
		return 0
	}
	bus, err := connect()
	if err != nil {
		fmt.Fprintf(stderr, "slinit-inhibit: cannot connect to the system bus: %s\n", oneLine(err))
		return 1
	}
	if sb, ok := bus.(systemBus); ok && o.noAskPassword {
		sb.interactive = false
		bus = sb
	}
	if o.list {
		ins, err := bus.ListInhibitors()
		if err != nil {
			fmt.Fprintf(stderr, "slinit-inhibit: cannot list inhibitors: %s\n", oneLine(err))
			return 1
		}
		ins = filterAndSort(ins, o.filter)
		if o.json != "" {
			if err := printJSON(stdout, ins, o.json); err != nil {
				fmt.Fprintf(stderr, "slinit-inhibit: %s\n", oneLine(err))
				return 1
			}
			return 0
		}
		printList(stdout, ins, !o.noLegend)
		return 0
	}
	var prepare <-chan string
	if o.signal != 0 {
		// Before the lock, as systemd-inhibit: an announcement between
		// the two must not be missed.
		if prepare, err = bus.WatchPrepare(o.what); err != nil {
			fmt.Fprintf(stderr, "slinit-inhibit: cannot watch for logind's announcements: %s\n", oneLine(err))
			return 1
		}
	}
	fd, err := bus.Inhibit(o.what, o.who, o.why, o.mode)
	if err != nil {
		fmt.Fprintf(stderr, "slinit-inhibit: cannot take the inhibitor lock: %s\n", oneLine(err))
		return 1
	}
	// godbus receives descriptors without MSG_CMSG_CLOEXEC, and os/exec
	// leaves to the child every descriptor not marked close-on-exec.
	unix.CloseOnExec(fd)
	lock := os.NewFile(uintptr(fd), "inhibitor")
	defer lock.Close()
	return runCommand(o.command, stderr, prepare, o.signal)
}

// parseArgs takes options up to the first non-option, which starts the
// command, as systemd-inhibit's getopt does.
func parseArgs(argv []string) (o options, help bool, err error) {
	o = options{what: "idle:sleep:shutdown", why: "Unknown reason", mode: "block"}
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
		switch name {
		case "-h", "--help":
			return o, true, nil
		case "--list":
			o.list = true
			continue
		case "--no-legend":
			o.noLegend = true
			continue
		case "--no-pager":
			// Nothing is paged.
			continue
		case "--no-ask-password":
			o.noAskPassword = true
			continue
		case "--what", "--who", "--why", "--mode", "--signal", "--json":
		default:
			return o, false, fmt.Errorf("unknown option %q", a)
		}
		if !hasVal {
			if i+1 >= len(argv) {
				return o, false, fmt.Errorf("%s requires an argument", name)
			}
			i++
			val = argv[i]
		}
		switch name {
		case "--what":
			o.what = val
			o.filter.what, o.filter.byWhat = splitWords(val), true
		case "--who":
			o.who = val
			o.filter.who, o.filter.byWho = val, true
		case "--why":
			o.why = val
			o.filter.why, o.filter.byWhy = val, true
		case "--mode":
			if val != "block" && val != "block-weak" && val != "delay" {
				return o, false, fmt.Errorf("--mode must be block, block-weak or delay, got %q", val)
			}
			o.mode = val
			o.filter.mode, o.filter.byMod = val, true
		case "--signal":
			sig, err := parseSignal(val)
			if err != nil {
				return o, false, err
			}
			o.signal = sig
		case "--json":
			// As the other slinit tools and systemd's --json.
			switch val {
			case "pretty", "short":
				o.json = val
			case "off":
				o.json = ""
			default:
				return o, false, fmt.Errorf("--json must be pretty, short or off, not %q", val)
			}
		}
	}
	o.command = argv[i:]
	if o.list {
		if len(o.command) > 0 {
			return o, false, errors.New("--list takes no command")
		}
		if o.signal != 0 {
			return o, false, errors.New("--signal requires a command to execute")
		}
		return o, false, nil
	}
	if len(o.command) == 0 {
		return o, false, errors.New("missing command line")
	}
	if o.signal != 0 && o.mode != "delay" {
		return o, false, errors.New("--signal is only supported with --mode=delay")
	}
	if o.mode == "delay" && !o.filter.byWhat {
		o.what = "sleep:shutdown" // all logind delays
	}
	if o.who == "" {
		o.who = strings.Join(o.command, " ")
	}
	return o, false, nil
}

// parseSignal takes a signal name, with or without SIG, or a number.
func parseSignal(s string) (syscall.Signal, error) {
	if n, err := strconv.Atoi(s); err == nil {
		if n <= 0 || n > 64 {
			return 0, fmt.Errorf("invalid signal %q", s)
		}
		return syscall.Signal(n), nil
	}
	name := strings.ToUpper(s)
	if !strings.HasPrefix(name, "SIG") {
		name = "SIG" + name
	}
	if n := unix.SignalNum(name); n != 0 {
		return n, nil
	}
	return 0, fmt.Errorf("unknown signal %q", s)
}

// runCommand runs argv with this process's stdio and returns its exit
// status, 128+N when signal N killed it. SIGTERM and SIGHUP are passed
// on, and SIGINT unless it came from the terminal, which sent it to the
// command too. Each operation announced on prepare sends the command
// sig (--signal): its exit releases the delay lock, and the operation
// goes ahead.
func runCommand(argv []string, stderr io.Writer, prepare <-chan string, sig syscall.Signal) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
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
		fmt.Fprintf(stderr, "slinit-inhibit: cannot run %s: %s\n", argv[0], oneLine(err))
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
			case op := <-prepare:
				fmt.Fprintf(stderr, "slinit-inhibit: sending %s to '%s', because the system is about to %s.\n",
					unix.SignalName(sig), argv[0], op)
				if err := cmd.Process.Signal(sig); err != nil && !errors.Is(err, os.ErrProcessDone) {
					fmt.Fprintf(stderr, "slinit-inhibit: cannot send %s to '%s': %s\n", unix.SignalName(sig), argv[0], oneLine(err))
				}
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	close(done)
	return exitStatus(cmd, err, stderr)
}

func exitStatus(cmd *exec.Cmd, err error, stderr io.Writer) int {
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		fmt.Fprintf(stderr, "slinit-inhibit: %s\n", oneLine(err))
		return 1
	}
	ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}

// terminalSentIt: this process is in the foreground of its controlling
// terminal, so a SIGINT is most likely the terminal's ^C, which reached
// the command in the same process group already.
func terminalSentIt() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close()
	pgrp, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == unix.Getpgrp()
}

// printList is systemd-inhibit --list's table.
func printList(w io.Writer, ins []inhibitor, legend bool) {
	if len(ins) == 0 {
		if legend {
			fmt.Fprintln(w, "No inhibitors.")
		}
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 1, ' ', 0)
	if legend {
		fmt.Fprintln(tw, "WHO\tUID\tUSER\tPID\tCOMM\tWHAT\tWHY\tMODE")
	}
	for _, in := range ins {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s\n",
			cell(in.Who), in.UID, cell(userName(in.UID)), in.PID, cell(comm(in.PID)), cell(in.What), cell(in.Why), cell(in.Mode))
	}
	tw.Flush()
	if legend {
		fmt.Fprintf(w, "\n%d inhibitors listed.\n", len(ins))
	}
}

// cell is a table cell from text the lock's taker chose (who, why; what
// and mode are checked by logind, comm is the process's own): control
// characters escaped, so a lock cannot act on the terminal of whoever
// lists it, and tab and newline too, which would break the row.
func cell(s string) string { return util.EscapeLine(s) }

// printJSON is systemd-inhibit --list --json's: one object per lock,
// keyed by the column names, uid and pid as numbers, no legend; and, as
// there, nothing at all for no locks.
func printJSON(w io.Writer, ins []inhibitor, mode string) error {
	if len(ins) == 0 {
		return nil
	}
	type row struct {
		Who  string `json:"who"`
		UID  uint32 `json:"uid"`
		User string `json:"user"`
		PID  uint32 `json:"pid"`
		Comm string `json:"comm"`
		What string `json:"what"`
		Why  string `json:"why"`
		Mode string `json:"mode"`
	}
	rows := make([]row, 0, len(ins))
	for _, in := range ins {
		rows = append(rows, row{in.Who, in.UID, userName(in.UID), in.PID, comm(in.PID), in.What, in.Why, in.Mode})
	}
	var b []byte
	var err error
	if mode == "pretty" {
		b, err = json.MarshalIndent(rows, "", "  ")
	} else {
		b, err = json.Marshal(rows)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}

func userName(uid uint32) string {
	if u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10)); err == nil {
		return u.Username
	}
	return "n/a"
}

func comm(pid uint32) string {
	b, err := os.ReadFile("/proc/" + strconv.FormatUint(uint64(pid), 10) + "/comm")
	if err != nil {
		return "n/a"
	}
	return strings.TrimSpace(string(b))
}

// oneLine keeps an error, which may carry a bus message with newlines,
// on the one line it is printed on.
func oneLine(err error) string {
	return util.EscapeLine(strings.Join(strings.Fields(err.Error()), " "))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: slinit-inhibit [OPTIONS] COMMAND [ARGS...]
       slinit-inhibit [OPTIONS] --list

Run COMMAND while holding an inhibitor lock, as systemd-inhibit.

     --what=WHAT      Colon-separated list of what to inhibit: shutdown,
                      sleep, idle, handle-power-key, handle-suspend-key,
                      handle-hibernate-key, handle-lid-switch,
                      handle-reboot-key (default idle:sleep:shutdown)
     --who=STRING     Who is taking the lock (default: the command line)
     --why=STRING     Why the lock is taken (default "Unknown reason")
     --mode=MODE      block, block-weak or delay (default block)
     --signal=SIGNAL  With --mode=delay, send SIGNAL to COMMAND when the
                      delayed operation is about to happen
     --list           List the active inhibitor locks
     --no-legend      Do not print the header and footer of --list
     --json=MODE      Print --list as JSON: pretty, short or off
  -h --help           Show this help
     --version        Show the version

With --list, --what (locks with every word), --who and --mode (exact)
and --why (a pattern, case ignored) filter the list.
`)
}
