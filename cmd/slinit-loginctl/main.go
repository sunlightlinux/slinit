// slinit-loginctl — systemd loginctl(1) for slinit-logind.
//
// Unlike slinit-hostnamectl and slinit-timedatectl, which read their
// files directly, this one is a D-Bus client: sessions, users and seats
// exist only in slinit-logind, so every command asks it over
// org.freedesktop.login1, as systemd's loginctl asks systemd-logind.
// The same commands work against elogind or systemd-logind.
//
// Commands:
//
//	list[-sessions] | list-users | list-seats
//	session-status [ID...] | show-session [ID...]
//	activate [ID] | lock-session [ID...] | unlock-session [ID...]
//	lock-sessions | unlock-sessions
//	terminate-session ID... | kill-session ID...
//	user-status [USER...] | show-user [USER...]
//	enable-linger [USER...] | disable-linger [USER...]
//	terminate-user USER... | kill-user USER...
//	seat-status [NAME...] | show-seat [NAME...] | terminate-seat NAME...
//	daemon-reload | help
//
// With no ID a session command acts on the caller's own session (the
// "auto" session of login1), a user command on the caller's user and a
// seat command on the seat of the caller's session.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
)

// version stamped at build time via ldflags -X main.version=vX.Y.Z.
var version = "dev"

type options struct {
	cmd  string
	args []string

	noLegend bool
	json     string // "", "pretty", "short" or "auto" (-j): list-* as JSON, as loginctl --json
	all      bool
	value    bool
	property []string
	signal   unix.Signal
	killWhom string
	lines    int // -n: journal lines user-status ends with; 0, the default, none

	output string // -o: the format of those lines, "" for short

	outputHelp    bool
	help          bool
	showVersion   bool
	noAskPassword bool

	power powerOptions
}

func main() {
	var stdout util.Stdout
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "loginctl: %v\n", err)
		os.Exit(2)
	}
	if opts.help {
		printHelp(&stdout)
		stdout.Exit("loginctl", 0)
	}
	if opts.outputHelp {
		fmt.Fprintln(&stdout, strings.Join(journalOutputs, "\n"))
		stdout.Exit("loginctl", 0)
	}
	if opts.showVersion {
		fmt.Fprintln(&stdout, version)
		stdout.Exit("loginctl", 0)
	}
	bus, err := connect()
	if err != nil {
		fmt.Fprintf(os.Stderr, "loginctl: cannot connect to the system bus: %v\n", err)
		os.Exit(1)
	}
	// polkit may ask for a password through an agent, as loginctl lets
	// it unless --no-ask-password.
	bus.interactive = !opts.noAskPassword
	if err := dispatch(&stdout, bus, opts); err != nil {
		fmt.Fprintf(os.Stderr, "loginctl: %s\n", errText(err))
		os.Exit(1)
	}
	stdout.Exit("loginctl", 0)
}

// errText is an error for the terminal. The daemon's refusals quote what
// another user gave, as an inhibitor's who and why.
func errText(err error) string { return util.EscapeLine(err.Error()) }

// flagValue matches a flag that takes a value, as --long=V, --long V,
// -s V or -sV, and returns the value.
func flagValue(argv []string, i *int, a, long, short string) (string, bool, error) {
	if v, ok := strings.CutPrefix(a, long+"="); long != "" && ok {
		return v, true, nil
	}
	if (long != "" && a == long) || (short != "" && a == short) {
		if *i+1 >= len(argv) {
			return "", true, fmt.Errorf("%s requires an argument", a)
		}
		*i++
		return argv[*i], true, nil
	}
	if short != "" && strings.HasPrefix(a, short) && len(a) > len(short) && !strings.HasPrefix(a, "--") {
		return a[len(short):], true, nil
	}
	return "", false, nil
}

func parseArgs(argv []string) (options, error) {
	opts := options{signal: unix.SIGTERM, killWhom: "all"}

	var pos []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if v, ok, err := flagValue(argv, &i, a, "--property", "-p"); ok {
			if err != nil {
				return opts, err
			}
			opts.property = append(opts.property, propertyNames(v)...)
			continue
		}
		if v, ok, err := flagValue(argv, &i, a, "", "-P"); ok {
			// loginctl's -P NAME: --value --property=NAME.
			if err != nil {
				return opts, err
			}
			if v != "" {
				opts.property = append(opts.property, v)
			}
			opts.value = true
			continue
		}
		if v, ok, err := flagValue(argv, &i, a, "--lines", "-n"); ok {
			// loginctl's journal excerpt in the status verbs: user-status
			// ends with this many of the user's journal lines (selected
			// by _UID). session-status and seat-status show none, and
			// the count is checked and accepted there (STABILITY.md: it
			// exited 0 since 4.6.0): the journal records no session, and
			// loginctl's seat-status has no excerpt.
			if err != nil {
				return opts, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return opts, fmt.Errorf("--lines must be a non-negative integer, not %q", v)
			}
			opts.lines = n
			continue
		}
		if v, ok, err := flagValue(argv, &i, a, "--output", "-o"); ok {
			// The format of those journal lines; as -n, accepted by the
			// commands that show none.
			if err != nil {
				return opts, err
			}
			if v == "help" {
				opts.outputHelp = true
				return opts, nil
			}
			if !slices.Contains(journalOutputs, v) {
				return opts, fmt.Errorf("unknown output %q (-o help lists them)", v)
			}
			opts.output = v
			continue
		}
		matched := false
		for _, f := range []struct {
			long string
			dst  *string
		}{
			{"--when", &opts.power.when},
			{"--boot-loader-menu", &opts.power.bootLoaderMenu},
			{"--boot-loader-entry", &opts.power.bootLoaderEntry},
			{"--reboot-argument", &opts.power.rebootArgument},
			{"--check-inhibitors", &opts.power.checkInhibitors},
		} {
			v, ok, err := flagValue(argv, &i, a, f.long, "")
			if !ok {
				continue
			}
			if err != nil {
				return opts, err
			}
			*f.dst, matched = v, true
			break
		}
		if matched {
			continue
		}
		if v, ok, err := flagValue(argv, &i, a, "--signal", "-s"); ok {
			if err != nil {
				return opts, err
			}
			sig, err := parseSignal(v)
			if err != nil {
				return opts, err
			}
			opts.signal = sig
			continue
		}
		if v, ok, err := flagValue(argv, &i, a, "--json", ""); ok {
			if err != nil {
				return opts, err
			}
			switch v {
			case "pretty", "short":
				opts.json = v
			case "off":
				opts.json = ""
			default:
				return opts, fmt.Errorf("--json must be pretty, short or off, not %q", v)
			}
			continue
		}
		if v, ok, err := flagValue(argv, &i, a, "--kill-whom", ""); ok {
			if err != nil {
				return opts, err
			}
			if v != "all" && v != "leader" {
				return opts, fmt.Errorf("--kill-whom must be leader or all, not %q", v)
			}
			opts.killWhom = v
			continue
		}
		if _, ok, err := flagValue(argv, &i, a, "--host", "-H"); ok {
			if err != nil {
				return opts, err
			}
			return opts, errors.New("--host is not supported by slinit-loginctl")
		}
		if _, ok, err := flagValue(argv, &i, a, "--machine", "-M"); ok {
			if err != nil {
				return opts, err
			}
			return opts, errors.New("--machine is not supported by slinit-loginctl")
		}
		switch {
		case a == "-h" || a == "--help":
			opts.help = true
			return opts, nil
		case a == "--version":
			opts.showVersion = true
			return opts, nil
		case a == "--no-legend":
			opts.noLegend = true
		case a == "-j":
			// loginctl's: --json=pretty on a terminal, short
			// otherwise, and no legend.
			opts.json, opts.noLegend = "auto", true
		case a == "-a" || a == "--all":
			opts.all = true
		case a == "--value":
			opts.value = true
		case a == "-i" || a == "--ignore-inhibitors":
			opts.power.ignoreInhibitors = true
		case a == "--dry-run":
			opts.power.dryRun = true
		case a == "--no-wall":
			opts.power.noWall = true
		case a == "--firmware-setup":
			opts.power.firmwareSetup = true
		case a == "--no-ask-password":
			opts.noAskPassword = true
		case a == "--no-pager", a == "-l", a == "--full":
			// Accepted for compatibility: there is no pager, no agent,
			// and nothing is ellipsized.
		case a == "--":
			pos = append(pos, argv[i+1:]...)
			i = len(argv)
		case strings.HasPrefix(a, "-") && a != "-":
			return opts, fmt.Errorf("unknown option %s", a)
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 {
		opts.cmd = "list-sessions"
	} else {
		opts.cmd, opts.args = pos[0], pos[1:]
	}
	if opts.cmd == "help" {
		opts.help = true // no login manager is needed for it
	}
	return opts, nil
}

// propertyNames splits what -p was given: names separated by commas, the
// last of which may be NAME=VALUE. The value is all that follows, commas
// too.
func propertyNames(s string) []string {
	names, value, hasValue := strings.Cut(s, "=")
	var out []string
	for _, p := range strings.Split(names, ",") {
		if p != "" {
			out = append(out, p)
		}
	}
	if hasValue && !strings.HasSuffix(names, ",") && len(out) > 0 {
		out[len(out)-1] += "=" + value
	}
	return out
}

// journalOutputs are the modes of -o, which slinit-journalctl takes.
var journalOutputs = []string{
	"short", "short-full", "short-iso", "short-iso-precise", "short-precise",
	"short-monotonic", "short-delta", "short-boottime", "short-unix",
	"verbose", "export", "json", "json-pretty", "json-sse", "json-seq",
	"cat", "with-unit",
}

// parseSignal accepts a number, SIGTERM or TERM.
func parseSignal(s string) (unix.Signal, error) {
	if n, err := strconv.Atoi(s); err == nil && n > 0 && n < 65 {
		return unix.Signal(n), nil
	}
	name := strings.ToUpper(s)
	if !strings.HasPrefix(name, "SIG") {
		name = "SIG" + name
	}
	if sig := unix.SignalNum(name); sig != 0 {
		return sig, nil
	}
	return 0, fmt.Errorf("unknown signal %q", s)
}

func printHelp(w io.Writer) {
	fmt.Fprint(w, `slinit-loginctl [OPTIONS...] COMMAND ...

Send control commands to or query the login manager (slinit-logind).

Session commands:
  list[-sessions]          List sessions (default command)
  session-status [ID...]   Show session status
  show-session [ID...]     Show properties of sessions or the manager
  activate [ID]            Activate a session
  lock-session [ID...]     Screen lock one or more sessions
  unlock-session [ID...]   Screen unlock one or more sessions
  lock-sessions            Screen lock all current sessions
  unlock-sessions          Screen unlock all current sessions
  terminate-session ID...  Terminate one or more sessions
  kill-session ID...       Send signal to processes of a session

User commands:
  list-users               List users
  user-status [USER...]    Show user status
  show-user [USER...]      Show properties of users or the manager
  enable-linger [USER...]  Enable linger state of one or more users
  disable-linger [USER...] Disable linger state of one or more users
  terminate-user USER...   Terminate all sessions of one or more users
  kill-user USER...        Send signal to processes of a user

Seat commands:
  list-seats               List seats
  seat-status [NAME...]    Show seat status
  show-seat [NAME...]      Show properties of seats or the manager
  terminate-seat NAME...   Terminate all sessions on one or more seats

System commands (as elogind's loginctl):
  daemon-reload            Reload the login manager's configuration
  poweroff [WALL...]       Turn off the machine
  reboot [ARG] [WALL...]   Reboot the machine, ARG as the reboot parameter
  halt [WALL...]           Halt the machine
  kexec [WALL...]          Reboot into the kexec-loaded kernel
  suspend                  Suspend the machine to memory
  hibernate                Hibernate the machine to disk
  hybrid-sleep             Hibernate and suspend the machine
  suspend-then-hibernate   Suspend, then hibernate after a while
  sleep                    Put the machine to sleep the best way it can

Options:
  -h --help                Show this help
     --version             Show package version
     --no-legend           Do not show the headers and footers
     --json=MODE           List as JSON: pretty, short or off
  -j                       Same as --json=pretty on a terminal, --json=short otherwise
  -p --property=NAME       Show only properties by this name, or NAME=VALUE
     --value               When showing properties, only print the value
  -P NAME                  Equivalent to --value --property=NAME
  -a --all                 Show all properties, including empty ones
  -n --lines=N             user-status: end with the user's last N journal lines
  -o --output=MODE         user-status: the format of those lines, as
                           slinit-journalctl -o ("help" lists them)
     --kill-whom=WHOM      Whom to send signal to (leader or all)
  -s --signal=SIGNAL       Which signal to send
  -i --ignore-inhibitors   Override block inhibitor locks (polkit permitting)
     --when=TIME           Schedule the shutdown: +SPAN, HH:MM, a date,
                           "cancel" or "show"
     --check-inhibitors=yes|no|auto  yes: block-weak locks bind root too; no: as -i
     --no-wall             Do not send a wall message
     --dry-run             Only say what would be done
     --firmware-setup      Reboot into the firmware setup
     --boot-loader-menu=TIMEOUT  Reboot into the boot loader menu
     --boot-loader-entry=NAME    Reboot into this entry ("help" lists them)
     --reboot-argument=ARG       The reboot parameter
     --no-ask-password     Do not let polkit ask for a password
`)
}

func dispatch(w io.Writer, b login1, o options) error {
	need := func(n int) error {
		if len(o.args) < n {
			return fmt.Errorf("%s needs at least %d argument(s)", o.cmd, n)
		}
		return nil
	}
	none := func() error {
		if len(o.args) > 0 {
			return fmt.Errorf("%s takes no arguments", o.cmd)
		}
		return nil
	}
	orSelf := func() []string {
		if len(o.args) == 0 {
			return []string{""}
		}
		return o.args
	}
	if isPowerVerb(o.cmd) {
		return power(w, b, o)
	}
	switch o.cmd {
	case "list-sessions", "list":
		// "list" is elogind's shorthand.
		if err := none(); err != nil {
			return err
		}
		return listSessions(w, b, o)
	case "list-users":
		if err := none(); err != nil {
			return err
		}
		return listUsers(w, b, o)
	case "list-seats":
		if err := none(); err != nil {
			return err
		}
		return listSeats(w, b, o)

	case "session-status":
		return eachOf(w, orSelf(), func(id string) error { return sessionStatus(w, b, id) })
	case "show-session":
		if len(o.args) == 0 {
			return showObject(w, b, login1Path, managerIface, o)
		}
		return eachOf(w, o.args, func(id string) error {
			p, _, err := resolveSession(b, id)
			if err != nil {
				return err
			}
			return showObject(w, b, p, sessionIface, o)
		})
	case "activate":
		if len(o.args) > 1 {
			return errors.New("activate takes at most one session")
		}
		return sessionCall(b, orSelf(), "ActivateSession")
	case "lock-session":
		return sessionCall(b, orSelf(), "LockSession")
	case "unlock-session":
		return sessionCall(b, orSelf(), "UnlockSession")
	case "lock-sessions", "unlock-sessions":
		if err := none(); err != nil {
			return err
		}
		method := "LockSessions"
		if o.cmd == "unlock-sessions" {
			method = "UnlockSessions"
		}
		_, err := b.Call(login1Path, managerIface, method)
		return err
	case "terminate-session":
		if err := need(1); err != nil {
			return err
		}
		return sessionCall(b, o.args, "TerminateSession")
	case "kill-session":
		if err := need(1); err != nil {
			return err
		}
		for _, a := range o.args {
			_, id, err := resolveSession(b, a)
			if err != nil {
				return err
			}
			if _, err := b.Call(login1Path, managerIface, "KillSession", id, o.killWhom, int32(o.signal)); err != nil {
				return err
			}
		}
		return nil

	case "user-status":
		return eachOf(w, orSelf(), func(u string) error { return userStatus(w, b, u, o.lines, o.output) })
	case "show-user":
		if len(o.args) == 0 {
			return showObject(w, b, login1Path, managerIface, o)
		}
		return eachOf(w, o.args, func(u string) error {
			uid, err := resolveUID(u)
			if err != nil {
				return err
			}
			p, err := userPath(b, uid)
			if err != nil {
				return err
			}
			return showObject(w, b, p, userIface, o)
		})
	case "enable-linger", "disable-linger":
		linger := func(uid uint32) error {
			_, err := b.Call(login1Path, managerIface, "SetUserLinger", uid, o.cmd == "enable-linger", !o.noAskPassword)
			return err
		}
		for _, u := range orSelf() {
			// As loginctl, the login manager says whose session this
			// is: under sudo that is the user, not root.
			if u == "" {
				err := linger(uidInvalid)
				if notLoggedIn(err) {
					err = linger(uint32(os.Getuid()))
				}
				if err != nil {
					return err
				}
				continue
			}
			uid, err := resolveUID(u)
			if err != nil {
				return err
			}
			if err := linger(uid); err != nil {
				return err
			}
		}
		return nil
	case "terminate-user", "kill-user":
		if err := need(1); err != nil {
			return err
		}
		for _, u := range o.args {
			uid, err := resolveUID(u)
			if err != nil {
				return err
			}
			var cerr error
			if o.cmd == "terminate-user" {
				_, cerr = b.Call(login1Path, managerIface, "TerminateUser", uid)
			} else {
				_, cerr = b.Call(login1Path, managerIface, "KillUser", uid, int32(o.signal))
			}
			if cerr != nil {
				return cerr
			}
		}
		return nil

	case "seat-status":
		return eachOf(w, orSelf(), func(s string) error { return seatStatus(w, b, s) })
	case "show-seat":
		if len(o.args) == 0 {
			return showObject(w, b, login1Path, managerIface, o)
		}
		return eachOf(w, o.args, func(s string) error {
			p, _, err := resolveSeat(b, s)
			if err != nil {
				return err
			}
			return showObject(w, b, p, seatIface, o)
		})
	case "terminate-seat":
		if err := need(1); err != nil {
			return err
		}
		for _, s := range o.args {
			if _, err := b.Call(login1Path, managerIface, "TerminateSeat", s); err != nil {
				return err
			}
		}
		return nil

	case "daemon-reload":
		// elogind's loginctl daemon-reload: Manager.Reload, which
		// re-reads logind.conf and sleep.conf with their drop-ins.
		if err := none(); err != nil {
			return err
		}
		if _, err := b.Call(login1Path, managerIface, "Reload"); err != nil {
			return fmt.Errorf("could not reload the login manager's configuration: %w", err)
		}
		return nil

	case "attach", "flush-devices":
		return fmt.Errorf("%s is not supported: slinit-logind manages seat0 only", o.cmd)
	}
	return fmt.Errorf("unknown command %q", o.cmd)
}

// eachOf runs fn for every item, a blank line between the outputs, as
// loginctl separates several status blocks.
func eachOf(w io.Writer, items []string, fn func(string) error) error {
	for i, it := range items {
		if i > 0 {
			fmt.Fprintln(w)
		}
		if err := fn(it); err != nil {
			return err
		}
	}
	return nil
}

// sessionCall resolves each session (the caller's for "") and calls a
// Manager method taking its id.
func sessionCall(b login1, ids []string, method string) error {
	for _, a := range ids {
		_, id, err := resolveSession(b, a)
		if err != nil {
			return err
		}
		if _, err := b.Call(login1Path, managerIface, method, id); err != nil {
			return err
		}
	}
	return nil
}

// resolveSession returns the object path and real id of a session; ""
// means the caller's own ("auto", which login1 answers for the calling
// process).
func resolveSession(b login1, id string) (dbus.ObjectPath, string, error) {
	if id == "" {
		id = "auto"
	}
	body, err := b.Call(login1Path, managerIface, "GetSession", id)
	if err != nil {
		if id == "auto" {
			return "", "", fmt.Errorf("no session given and the caller is not in one: %w", err)
		}
		return "", "", lookupError("session", id, err)
	}
	var p dbus.ObjectPath
	if err := dbus.Store(body, &p); err != nil {
		return "", "", err
	}
	props, err := b.GetAll(p, sessionIface)
	if err != nil {
		return "", "", err
	}
	real, _ := props["Id"].Value().(string)
	if real == "" {
		real = id
	}
	return p, real, nil
}

// uidInvalid stands for the caller's own user in SetUserLinger.
const uidInvalid = ^uint32(0)

// notLoggedIn says whether err is that the caller is in no session and its
// user is not logged in either: a cron job, say.
func notLoggedIn(err error) bool {
	var e dbus.Error
	return errors.As(err, &e) && e.Name == "org.freedesktop.login1.NoUserForPID"
}

// resolveUID takes a uid, a user name, or "" for the caller.
func resolveUID(s string) (uint32, error) {
	if s == "" {
		return uint32(os.Getuid()), nil
	}
	if n, err := strconv.ParseUint(s, 10, 32); err == nil {
		return uint32(n), nil
	}
	u, err := user.Lookup(s)
	if err != nil {
		return 0, fmt.Errorf("unknown user %q", s)
	}
	n, err := strconv.ParseUint(u.Uid, 10, 32)
	return uint32(n), err
}

func userPath(b login1, uid uint32) (dbus.ObjectPath, error) {
	body, err := b.Call(login1Path, managerIface, "GetUser", uid)
	if err != nil {
		return "", lookupError("user", strconv.FormatUint(uint64(uid), 10), err)
	}
	var p dbus.ObjectPath
	err = dbus.Store(body, &p)
	return p, err
}

// resolveSeat returns a seat's path and name; "" is the seat of the
// caller's session, or seat0 when that has none.
func resolveSeat(b login1, name string) (dbus.ObjectPath, string, error) {
	if name == "" {
		name = "seat0"
		if p, _, err := resolveSession(b, ""); err == nil {
			if props, err := b.GetAll(p, sessionIface); err == nil {
				if s := firstField(props["Seat"].Value()); s != "" {
					name = s
				}
			}
		}
	}
	body, err := b.Call(login1Path, managerIface, "GetSeat", name)
	if err != nil {
		return "", "", lookupError("seat", name, err)
	}
	var p dbus.ObjectPath
	err = dbus.Store(body, &p)
	return p, name, err
}

// lookupError words a failed GetSession/GetUser/GetSeat as loginctl
// does. A NoSuch* error's text differs between daemons and versions
// (slinit-logind's NoSuchSession had only the id before 4.24.0), so the
// message is rebuilt from the error name:
// org.freedesktop.login1.NoSuchSession as systemd names it, or
// org.freedesktop.login1.Error.NoSuchSession as slinit-logind did before
// 4.4.0. Anything else keeps the daemon's text.
func lookupError(kind, name string, err error) error {
	var e dbus.Error
	if errors.As(err, &e) && strings.HasPrefix(e.Name, "org.freedesktop.login1.") && strings.Contains(e.Name, ".NoSuch") {
		return fmt.Errorf("no %s '%s' known", kind, name)
	}
	return fmt.Errorf("failed to get %s '%s': %w", kind, name, err)
}
