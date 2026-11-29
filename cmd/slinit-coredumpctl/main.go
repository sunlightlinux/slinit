// slinit-coredumpctl — list and retrieve the crashes slinit-coredump
// recorded, after systemd's coredumpctl.
//
//	slinit-coredumpctl [OPTIONS] [list|info|dump|debug] [MATCH...]
//
// It reads the per-crash records slinit-coredump leaves beside the cores
// in /var/lib/systemd/coredump, not the journal: slinit's journal has no
// query API to read them from. A MATCH is a PID, a command name (comm) or
// an executable path; several are ORed.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/coredump"
)

var version = "dev"

// Variables so tests can redirect them.
var (
	storageDir = coredump.DefaultDir
	now        = time.Now
	debugger   = "gdb"
	stdoutTTY  = func() bool {
		_, err := unix.IoctlGetTermios(1, unix.TCGETS)
		return err == nil
	}
)

const usage = `Usage: slinit-coredumpctl [OPTIONS] [COMMAND] [MATCH...]

List or retrieve crashes recorded by slinit-coredump.

Commands:
  list [MATCH...]    list crashes (default)
  info [MATCH...]    show details of crashes
  dump [MATCH...]    write the most recent matching core (-o FILE or stdout)
  debug [MATCH...]   start gdb on the most recent matching core (alias: gdb)

A MATCH is a PID, a command name or an executable path.

Options:
  -1                 show only the most recent crash
  -S, --since TIME   only crashes at or after TIME
  -r, --reverse      newest first
      --no-legend    do not print the column headers
  -o, --output FILE  write the core to FILE
      --version      print the version
  -h, --help         show this help
`

type options struct {
	one, reverse, noLegend bool
	since                  time.Time
	output                 string
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// parseArgs takes options anywhere on the line, as coredumpctl does
// (`coredumpctl dump firefox -o core`), which the flag package alone
// does not.
func parseArgs(args []string) (options, []string, error) {
	var o options
	var since string
	fs := flag.NewFlagSet("slinit-coredumpctl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&o.one, "1", false, "")
	fs.BoolVar(&o.reverse, "r", false, "")
	fs.BoolVar(&o.reverse, "reverse", false, "")
	fs.BoolVar(&o.noLegend, "no-legend", false, "")
	fs.StringVar(&since, "S", "", "")
	fs.StringVar(&since, "since", "", "")
	fs.StringVar(&o.output, "o", "", "")
	fs.StringVar(&o.output, "output", "", "")
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return o, nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if since != "" {
		t, err := parseSince(since, now())
		if err != nil {
			return o, nil, err
		}
		o.since = t
	}
	return o, pos, nil
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintf(stdout, "slinit-coredumpctl %s\n", version)
		return 0
	}
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprint(stdout, usage)
			return 0
		}
	}
	o, pos, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "slinit-coredumpctl: %v\n", err)
		return 1
	}
	verb := "list"
	if len(pos) > 0 {
		verb, pos = pos[0], pos[1:]
	}
	switch verb {
	case "list", "info", "dump", "debug", "gdb":
	default:
		fmt.Fprintf(stderr, "slinit-coredumpctl: unknown command %q\n", verb)
		return 1
	}

	entries, denied, err := load()
	if err != nil {
		fmt.Fprintf(stderr, "slinit-coredumpctl: %v\n", err)
		return 1
	}
	if denied > 0 {
		fmt.Fprintf(stderr, "slinit-coredumpctl: %d crash record(s) in %s could not be read: permission denied; run as root to see every crash\n",
			denied, storageDir)
	}
	entries = filter(entries, pos, o.since)
	if len(entries) == 0 {
		if len(pos) > 0 || !o.since.IsZero() {
			fmt.Fprintln(stderr, "No match found.")
		} else {
			fmt.Fprintln(stderr, "No coredumps found.")
		}
		return 1
	}
	if o.one || verb == "dump" || verb == "debug" || verb == "gdb" {
		entries = entries[len(entries)-1:]
	}
	if o.reverse {
		for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
			entries[i], entries[j] = entries[j], entries[i]
		}
	}

	switch verb {
	case "list":
		list(stdout, entries, o.noLegend)
	case "info":
		for i, r := range entries {
			if i > 0 {
				fmt.Fprintln(stdout)
			}
			info(stdout, r)
		}
	case "dump":
		if err := dump(entries[0], o.output, stdout); err != nil {
			fmt.Fprintf(stderr, "slinit-coredumpctl: %v\n", err)
			return 1
		}
	default:
		code, err := debug(entries[0])
		if err != nil {
			fmt.Fprintf(stderr, "slinit-coredumpctl: %v\n", err)
		}
		return code
	}
	return 0
}

// load reads every record, oldest first. denied counts those this user
// may not read: a crash of another user, or one of a setuid process.
func load() ([]*coredump.Record, int, error) {
	ents, err := os.ReadDir(storageDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var out []*coredump.Record
	denied := 0
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, "core.") || !strings.HasSuffix(n, coredump.RecordSuffix) || !e.Type().IsRegular() {
			continue
		}
		r, err := coredump.ReadRecord(filepath.Join(storageDir, n))
		switch {
		case errors.Is(err, fs.ErrPermission):
			denied++
		case err != nil:
			fmt.Fprintf(os.Stderr, "slinit-coredumpctl: skipping %v\n", err)
		default:
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Timestamp != out[j].Timestamp {
			return out[i].Timestamp < out[j].Timestamp
		}
		return out[i].PID < out[j].PID
	})
	return out, denied, nil
}

// filter keeps the records at or after since that match any of matches
// (all of them when there are none).
func filter(in []*coredump.Record, matches []string, since time.Time) []*coredump.Record {
	var out []*coredump.Record
	for _, r := range in {
		if !since.IsZero() && r.Timestamp < uint64(since.UnixMicro()) {
			continue
		}
		ok := len(matches) == 0
		for _, m := range matches {
			if matchOne(r, m) {
				ok = true
				break
			}
		}
		if ok {
			out = append(out, r)
		}
	}
	return out
}

// matchOne is coredumpctl's rule: digits are a PID, a path is the
// executable, anything else the command name.
func matchOne(r *coredump.Record, m string) bool {
	if pid, err := strconv.Atoi(m); err == nil {
		return r.PID == pid
	}
	if strings.Contains(m, "/") {
		return r.Exe == m
	}
	return r.Comm == m
}

// corePath is where the record's core is, inside the storage directory
// whatever path the record names.
func corePath(r *coredump.Record) string {
	if r.Filename == "" {
		return ""
	}
	return filepath.Join(storageDir, filepath.Base(r.Filename))
}

// coreState is the COREFILE column.
func coreState(r *coredump.Record) string {
	p := corePath(r)
	if p == "" {
		return "none"
	}
	if _, err := os.Lstat(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "missing"
		}
		return "error"
	}
	if unix.Access(p, unix.R_OK) != nil {
		return "inaccessible"
	}
	if r.Truncated {
		return "truncated"
	}
	return "present"
}

func when(r *coredump.Record) time.Time {
	return time.UnixMicro(int64(r.Timestamp))
}

func list(w io.Writer, rs []*coredump.Record, noLegend bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 1, ' ', 0)
	if !noLegend {
		fmt.Fprintln(tw, "TIME\tPID\tUID\tGID\tSIG\tCOREFILE\tEXE")
	}
	for _, r := range rs {
		exe := r.Exe
		if exe == "" {
			exe = "n/a"
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\t%s\n", when(r).Format("Mon 2006-01-02 15:04:05 MST"),
			r.PID, r.UID, r.GID, strings.TrimPrefix(r.SignalName, "SIG"), coreState(r), exe)
	}
	tw.Flush()
}

func info(w io.Writer, r *coredump.Record) {
	field := func(k, v string) {
		if v != "" {
			fmt.Fprintf(w, "%14s: %s\n", k, v)
		}
	}
	field("PID", fmt.Sprintf("%d (%s)", r.PID, r.Comm))
	uid := strconv.FormatUint(uint64(r.UID), 10)
	if u, err := user.LookupId(uid); err == nil {
		uid += " (" + u.Username + ")"
	}
	field("UID", uid)
	gid := strconv.FormatUint(uint64(r.GID), 10)
	if g, err := user.LookupGroupId(gid); err == nil {
		gid += " (" + g.Name + ")"
	}
	field("GID", gid)
	field("Signal", fmt.Sprintf("%d (%s)", r.Signal, strings.TrimPrefix(r.SignalName, "SIG")))
	t := when(r)
	field("Timestamp", fmt.Sprintf("%s (%s ago)", t.Format("Mon 2006-01-02 15:04:05 MST"),
		now().Sub(t).Truncate(time.Second)))
	field("Command Line", r.Cmdline)
	field("Executable", r.Exe)
	field("Control Group", r.Cgroup)
	field("Working Dir", r.Cwd)
	if r.Root != "/" {
		field("Root Dir", r.Root)
	}
	field("Boot ID", r.BootID)
	field("Hostname", r.Hostname)
	if r.RLimit == 1<<64-1 {
		field("RLIMIT_CORE", "infinity")
	} else {
		field("RLIMIT_CORE", strconv.FormatUint(r.RLimit, 10))
	}
	if p := corePath(r); p != "" {
		field("Storage", fmt.Sprintf("%s (%s)", p, coreState(r)))
	} else {
		field("Storage", "none ("+r.NotStored+")")
	}
	field("Message", r.Message)
}

// openCore opens the decompressed core of r.
func openCore(r *coredump.Record) (io.Reader, io.Closer, error) {
	p := corePath(r)
	if p == "" {
		return nil, nil, fmt.Errorf("crash of PID %d has no stored core: %s", r.PID, r.NotStored)
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("core %s is missing (removed by vacuum or by hand)", p)
	}
	if errors.Is(err, fs.ErrPermission) {
		return nil, nil, fmt.Errorf("cannot read %s: permission denied; a core is readable by root and, unless the process changed credentials (setuid, setgid, capabilities), by the user it belonged to", p)
	}
	if err != nil {
		return nil, nil, err
	}
	zr, err := coredump.Decompress(p, f)
	if err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("%s: %w", p, err)
	}
	return zr, f, nil
}

func dump(r *coredump.Record, output string, stdout io.Writer) error {
	if output == "" && stdoutTTY() {
		return errors.New("refusing to dump core to a terminal; use --output or redirect standard output")
	}
	zr, c, err := openCore(r)
	if err != nil {
		return err
	}
	defer c.Close()
	w := stdout
	if output != "" {
		f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	if _, err := io.Copy(w, zr); err != nil {
		return fmt.Errorf("writing core: %w", err)
	}
	return nil
}

// debug runs the debugger on the executable and the decompressed core,
// kept in a private temporary file for the session.
func debug(r *coredump.Record) (int, error) {
	if r.Exe == "" {
		return 1, fmt.Errorf("crash of PID %d has no executable path recorded", r.PID)
	}
	exe := strings.TrimSuffix(r.Exe, " (deleted)")
	if exe != r.Exe {
		fmt.Fprintf(os.Stderr, "slinit-coredumpctl: warning: %s was deleted or replaced since the crash\n", exe)
	}
	zr, c, err := openCore(r)
	if err != nil {
		return 1, err
	}
	defer c.Close()
	tmp, err := os.CreateTemp("", "slinit-coredump-")
	if err != nil {
		return 1, err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, zr)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 1, fmt.Errorf("decompressing core: %w", err)
	}

	cmd := exec.Command(debugger, exe, tmp.Name())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// Ctrl-C belongs to the debugger, which uses it to interrupt.
	signal.Ignore(syscall.SIGINT)
	defer signal.Reset(syscall.SIGINT)
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 1, fmt.Errorf("running %s: %w", debugger, err)
	}
	return 0, nil
}

// parseSince reads --since: "now", "today", "yesterday", "-SPAN" with a
// systemd time span ("-1h", "-2d 3h"), or a date with an optional time.
func parseSince(s string, now time.Time) (time.Time, error) {
	switch s {
	case "now":
		return now, nil
	case "today", "yesterday":
		d := now
		if s == "yesterday" {
			d = d.AddDate(0, 0, -1)
		}
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, d.Location()), nil
	}
	if span, ok := strings.CutPrefix(s, "-"); ok {
		if d, ok := config.SystemdTimespan(span); ok {
			return now.Add(-d), nil
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("--since: cannot parse %q", s)
}
