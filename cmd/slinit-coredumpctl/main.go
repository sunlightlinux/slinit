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
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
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
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/coredump"
	"github.com/sunlightlinux/slinit/pkg/sdtime"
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

A MATCH is a PID, a command name or an executable path, or FIELD=VALUE for
a field of the record (COREDUMP_UID=1000, COREDUMP_SIGNAL=11, ...). The
values of one field are alternatives; different fields must all match.

Options:
  -1                 show only the most recent crash
  -n N               show at most the N most recent crashes
  -S, --since TIME   only crashes at or after TIME
  -U, --until TIME   only crashes at or before TIME
  -r, --reverse      newest first
  -F, --field FIELD  list the values FIELD (e.g. COREDUMP_EXE) takes
      --no-legend    do not print the column headers
      --file FILE    read this crash record (repeatable) instead of the storage
                     directory; the core is looked up beside it
      --json=MODE    list as JSON: pretty, short or off
  -q, --quiet        no informational messages or permission warning
  -o, --output FILE  write the core to FILE
      --debugger DBG the debugger for debug (default $SYSTEMD_DEBUGGER, gdb)
  -A, --debugger-arguments ARGS
                     arguments to put before the executable
      --version      print the version
  -h, --help         show this help
`

type options struct {
	one, reverse, noLegend, quiet bool
	since, until                  time.Time
	output                        string
	limit                         int // -n; 0 for all
	field                         string
	json                          string // "", "short" or "pretty"
	debugger                      string
	debuggerArgs                  []string
	files                         []string // --file
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// parseArgs takes options anywhere on the line, as coredumpctl does
// (`coredumpctl dump firefox -o core`), which the flag package alone
// does not.
func parseArgs(args []string) (options, []string, error) {
	var o options
	var since, until, jsonMode, dbgArgs string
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
	fs.StringVar(&until, "U", "", "")
	fs.StringVar(&until, "until", "", "")
	fs.IntVar(&o.limit, "n", 0, "")
	fs.BoolVar(&o.quiet, "q", false, "")
	fs.BoolVar(&o.quiet, "quiet", false, "")
	fs.StringVar(&o.field, "F", "", "")
	fs.StringVar(&o.field, "field", "", "")
	fs.StringVar(&jsonMode, "json", "off", "")
	fs.StringVar(&o.debugger, "debugger", "", "")
	fs.Func("file", "", func(v string) error {
		if v == "" {
			return errors.New("--file needs a file name")
		}
		o.files = append(o.files, v)
		return nil
	})
	fs.StringVar(&dbgArgs, "A", "", "")
	fs.StringVar(&dbgArgs, "debugger-arguments", "", "")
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
	start := now() // --since and --until are relative to one instant
	if since != "" {
		t, err := parseSince(since, start)
		if err != nil {
			return o, nil, fmt.Errorf("--since: %w", err)
		}
		o.since = t
	}
	if until != "" {
		t, err := parseSince(until, start)
		if err != nil {
			return o, nil, fmt.Errorf("--until: %w", err)
		}
		o.until = t
	}
	if o.limit < 0 {
		return o, nil, errors.New("-n must not be negative")
	}
	switch jsonMode {
	case "off":
	case "short", "pretty":
		o.json = jsonMode
	default:
		return o, nil, fmt.Errorf("--json must be pretty, short or off, not %q", jsonMode)
	}
	o.debuggerArgs = strings.Fields(dbgArgs)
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
		fmt.Fprintf(stderr, "slinit-coredumpctl: %s\n", clean(err.Error()))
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

	var entries []*coredump.Record
	var denied int
	if len(o.files) > 0 {
		entries, err = loadFiles(o.files)
	} else {
		entries, denied, err = load(stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "slinit-coredumpctl: %s\n", clean(err.Error()))
		return 1
	}
	if denied > 0 && !o.quiet {
		fmt.Fprintf(stderr, "slinit-coredumpctl: %d crash record(s) in %s could not be read: permission denied; run as root to see every crash\n",
			denied, storageDir)
	}
	entries = filter(entries, pos, o.since, o.until)
	if o.field != "" && verb != "list" {
		fmt.Fprintln(stderr, "slinit-coredumpctl: --field only makes sense with list")
		return 1
	}
	if len(entries) == 0 {
		if o.quiet {
			return 1
		}
		if len(pos) > 0 || !o.since.IsZero() || !o.until.IsZero() {
			fmt.Fprintln(stderr, "No match found.")
		} else {
			fmt.Fprintln(stderr, "No coredumps found.")
		}
		return 1
	}
	if o.one || verb == "dump" || verb == "debug" || verb == "gdb" {
		entries = entries[len(entries)-1:]
	}
	if o.limit > 0 && len(entries) > o.limit {
		entries = entries[len(entries)-o.limit:]
	}
	if o.reverse {
		for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
			entries[i], entries[j] = entries[j], entries[i]
		}
	}

	switch verb {
	case "list":
		switch {
		case o.field != "":
			if err := listField(stdout, entries, o.field); err != nil {
				fmt.Fprintf(stderr, "slinit-coredumpctl: %s\n", clean(err.Error()))
				return 1
			}
		case o.json != "":
			listJSON(stdout, entries, o.json == "pretty")
		default:
			list(stdout, entries, o.noLegend)
		}
	case "info":
		for i, r := range entries {
			if i > 0 {
				fmt.Fprintln(stdout)
			}
			info(stdout, r)
		}
	case "dump":
		if err := dump(entries[0], o.output, stdout); err != nil {
			fmt.Fprintf(stderr, "slinit-coredumpctl: %s\n", clean(err.Error()))
			return 1
		}
	default:
		code, err := debug(entries[0], o, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "slinit-coredumpctl: %s\n", clean(err.Error()))
		}
		return code
	}
	return 0
}

// load reads every record, oldest first. denied counts those this user
// may not read: a crash of another user, or one of a setuid process.
func load(stderr io.Writer) ([]*coredump.Record, int, error) {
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
			fmt.Fprintf(stderr, "slinit-coredumpctl: skipping %s\n", clean(err.Error()))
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

// loadFiles reads the named record files, oldest first. The cores are
// looked for beside the records, so they must share a directory.
func loadFiles(files []string) ([]*coredump.Record, error) {
	var out []*coredump.Record
	dir := filepath.Dir(files[0])
	for _, f := range files {
		if filepath.Dir(f) != dir {
			return nil, errors.New("--file: the records must be in one directory, where their cores are")
		}
		st, err := os.Stat(f)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", f)
		}
		r, err := coredump.ReadRecord(f)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	storageDir = dir
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp < out[j].Timestamp })
	return out, nil
}

// fieldMatch splits a FIELD=VALUE match; the name is upper-case letters,
// digits and underscores, not starting with a digit, so a path that
// holds an = (it has a / before it) stays a path.
func fieldMatch(m string) (field, value string, ok bool) {
	field, value, ok = strings.Cut(m, "=")
	if !ok || field == "" || field[0] >= '0' && field[0] <= '9' {
		return "", "", false
	}
	for _, c := range field {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return "", "", false
		}
	}
	return field, value, true
}

// recordFields is r by its journal field names. Numbers stay as they are
// written (json.Number): as a float64 a PID of 1234567 is 1.234567e+06.
func recordFields(r *coredump.Record) map[string]any {
	b, _ := json.Marshal(r)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	_ = dec.Decode(&m)
	return m
}

// recordField is the value of a journal-named field of r, as text, and
// whether the record has it.
func recordField(r *coredump.Record, field string) (string, bool) {
	v, ok := recordFields(r)[field]
	if !ok {
		return "", false
	}
	if s, isStr := v.(string); isStr {
		return coredump.Unescape(s), true
	}
	return fmt.Sprint(v), true
}

// filter keeps the records between since and until (either zero for
// unbounded) that match matches (all of them when there are none).
func filter(in []*coredump.Record, matches []string, since, until time.Time) []*coredump.Record {
	var out []*coredump.Record
	for _, r := range in {
		if !since.IsZero() && r.Timestamp < uint64(since.UnixMicro()) {
			continue
		}
		if !until.IsZero() && r.Timestamp > uint64(until.UnixMicro()) {
			continue
		}
		// PID, name and path matches are alternatives, as before; the
		// values of one FIELD= are alternatives; the groups all must hold.
		plain, plainOK := false, false
		fields := map[string]bool{} // field -> some value matched
		for _, m := range matches {
			if f, v, ok := fieldMatch(m); ok {
				got, has := recordField(r, f)
				fields[f] = fields[f] || has && got == v
				continue
			}
			plain = true
			plainOK = plainOK || matchOne(r, m)
		}
		ok := !plain || plainOK
		for _, hit := range fields {
			ok = ok && hit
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
		return coredump.Unescape(r.Exe) == m
	}
	return coredump.Unescape(r.Comm) == m
}

// clean makes a string from a record safe to print: control characters
// (C0, DEL, C1) and bytes that are not UTF-8 become \xNN. The record's
// strings come from the crashing process, and printed raw they could
// move root's cursor, rewrite its terminal, or forge rows in the list.
func clean(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteString(s[i : i+n])
		}
		i += max(n, 1)
	}
	return b.String()
}

// corePath is where the record's core is, inside the storage directory
// whatever path the record names.
func corePath(r *coredump.Record) string {
	if r.Filename == "" {
		return ""
	}
	return filepath.Join(storageDir, filepath.Base(r.Filename))
}

// coreState is the COREFILE column. What openRegular refuses is not shown
// as present: a link, where one was put in place of the core, is "symlink"
// wherever it leads, and anything else but a regular file an "error".
func coreState(r *coredump.Record) string {
	p := corePath(r)
	if p == "" {
		return "none"
	}
	switch fi, err := os.Lstat(p); {
	case errors.Is(err, fs.ErrNotExist):
		return "missing"
	case err != nil:
		return "error"
	case fi.Mode()&fs.ModeSymlink != 0:
		return "symlink"
	case !fi.Mode().IsRegular():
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
		exe := clean(r.Exe)
		if exe == "" {
			exe = "n/a"
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\t%s\n", when(r).Format("Mon 2006-01-02 15:04:05 MST"),
			r.PID, r.UID, r.GID, clean(strings.TrimPrefix(r.SignalName, "SIG")), coreState(r), exe)
	}
	tw.Flush()
}

// listField prints each distinct value field takes, in order of first
// appearance, as coredumpctl -F does. Fields are the record's journal
// names (COREDUMP_EXE, COREDUMP_UID, ...).
func listField(w io.Writer, rs []*coredump.Record, field string) error {
	seen := map[string]bool{}
	known := false
	for _, r := range rs {
		v, ok := recordFields(r)[field]
		if !ok {
			continue
		}
		known = true
		s := clean(fmt.Sprint(v))
		if !seen[s] {
			seen[s] = true
			fmt.Fprintln(w, s)
		}
	}
	if !known {
		return fmt.Errorf("no crash has a field %q", field)
	}
	return nil
}

// listJSON is list's table as JSON, with coredumpctl's keys (the column
// names) and its time in microseconds since the epoch.
func listJSON(w io.Writer, rs []*coredump.Record, pretty bool) {
	type row struct {
		Time     uint64 `json:"time"`
		PID      int    `json:"pid"`
		UID      uint32 `json:"uid"`
		GID      uint32 `json:"gid"`
		Sig      int    `json:"sig"`
		Corefile string `json:"corefile"`
		Exe      string `json:"exe"`
		Size     uint64 `json:"size"`
	}
	rows := []row{}
	for _, r := range rs {
		rows = append(rows, row{r.Timestamp, r.PID, r.UID, r.GID, r.Signal, coreState(r), r.Exe, coreSize(r)})
	}
	enc := json.NewEncoder(w)
	if pretty {
		enc.SetIndent("", "\t")
	}
	_ = enc.Encode(rows)
}

func info(w io.Writer, r *coredump.Record) {
	field := func(k, v string) {
		if v != "" {
			fmt.Fprintf(w, "%14s: %s\n", k, clean(v))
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

// fallbackMax caps the decompression of a record that predates
// COREDUMP_SIZE: systemd's default ExternalSizeMax=.
const fallbackMax = 32 << 30

// coreSize is the most a core of r may decompress to.
func coreSize(r *coredump.Record) uint64 {
	if r.Size > 0 {
		return r.Size
	}
	return fallbackMax
}

// checkSpace refuses to decompress onto a file system without room.
func checkSpace(dir string, need uint64) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return nil // unknown: the write will fail on its own if it must
	}
	if free := st.Bavail * uint64(st.Bsize); free < need {
		return fmt.Errorf("%s has %d bytes free, the core needs %d", dir, free, need)
	}
	return nil
}

// copyCore decompresses into w, refusing more than the recorded size:
// a gzip stream can expand far beyond what was stored.
func copyCore(w io.Writer, zr io.Reader, r *coredump.Record) error {
	max := coreSize(r)
	n, err := io.Copy(w, io.LimitReader(zr, int64(min(max, math.MaxInt64-1))+1))
	if err != nil {
		return fmt.Errorf("writing core: %w", err)
	}
	if uint64(n) > max {
		return fmt.Errorf("core decompresses to more than %d bytes; refusing", max)
	}
	// A record that says how big the core was tells a stored file that
	// ends early (a gzip stream cut at a member boundary, or a file
	// changed by hand) from a whole one; a dump that stops short must
	// not look like a complete one.
	if r.Size > 0 && uint64(n) < r.Size {
		return fmt.Errorf("core has %d bytes, the record says %d: the stored file is incomplete", n, r.Size)
	}
	return nil
}

// openCore opens the decompressed core of r.
func openCore(r *coredump.Record) (io.Reader, io.Closer, error) {
	p := corePath(r)
	if p == "" {
		return nil, nil, fmt.Errorf("crash of PID %d has no stored core: %s", r.PID, clean(r.NotStored))
	}
	// Never through a link, and only a regular file: with --file the
	// directory may be one a user can write, and a link planted there
	// would have root read (and dump) any file, a FIFO would block it.
	f, err := openRegular(p)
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

// stopWriter fails a write once a signal has arrived, so that whoever
// is copying stops and cleans up.
type stopWriter struct {
	w    io.Writer
	sigs <-chan os.Signal
}

func (s stopWriter) Write(p []byte) (int, error) {
	select {
	case sig := <-s.sigs:
		return 0, fmt.Errorf("stopped by a signal: %v", sig)
	default:
		return s.w.Write(p)
	}
}

// openRegular opens p for reading without following a link, and refuses
// anything but a regular file.
func openRegular(p string) (*os.File, error) {
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%s is a symbolic link; refusing to follow it", p)
		}
		return nil, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return os.NewFile(uintptr(fd), p), nil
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
	if output != "" {
		if err := checkSpace(filepath.Dir(output), r.Size); err != nil {
			return err
		}
		f, err := createOutput(output)
		if err != nil {
			return err
		}
		err = copyCore(f, zr, r)
		// A file system may report only here that the data did not fit
		// (NFS, a disk quota).
		if cerr := f.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("writing core: %w", cerr)
		}
		return err
	}
	return copyCore(stdout, zr, r)
}

// createOutput makes the file of dump --output; a test replaces it.
var createOutput = func(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
}

// debug runs the debugger on the executable and the decompressed core,
// kept in a private temporary file for the session.
func debug(r *coredump.Record, o options, stderr io.Writer) (int, error) {
	dbg := o.debugger
	if dbg == "" {
		dbg = os.Getenv("SYSTEMD_DEBUGGER")
	}
	if dbg == "" {
		dbg = debugger
	}
	if r.Exe == "" {
		return 1, fmt.Errorf("crash of PID %d has no executable path recorded", r.PID)
	}
	raw := coredump.Unescape(r.Exe)
	exe := strings.TrimSuffix(raw, " (deleted)")
	if exe != raw {
		fmt.Fprintf(stderr, "slinit-coredumpctl: warning: %s was deleted or replaced since the crash\n", clean(exe))
	}
	// gdb runs the executable's and the core's auto-load scripts and
	// reads files the crashing user may control; as root that is their
	// code in root's session. Auto-load is off below; the rest is a
	// warning, since debugging users' crashes is root's job.
	if os.Geteuid() == 0 {
		if r.UID != 0 {
			fmt.Fprintf(stderr, "slinit-coredumpctl: warning: debugging, as root, a crash of uid %d; the core and the files gdb reads are that user's\n", r.UID)
		}
		var st unix.Stat_t
		if unix.Stat(exe, &st) == nil && st.Uid != 0 && st.Uid != r.UID {
			fmt.Fprintf(stderr, "slinit-coredumpctl: warning: %s is now owned by uid %d, neither root nor the crashing user\n", clean(exe), st.Uid)
		}
	}
	zr, c, err := openCore(r)
	if err != nil {
		return 1, err
	}
	defer c.Close()
	if err := checkSpace(os.TempDir(), r.Size); err != nil {
		return 1, err
	}
	// From here on a signal must not end this process where it stands:
	// the decompressed core, which can be large and hold secrets, would
	// stay behind in the temporary directory.
	sigs := make(chan os.Signal, 4)
	caught := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup
		caught = append(caught, syscall.SIGHUP)
	}
	signal.Notify(sigs, caught...)
	defer signal.Stop(sigs)
	tmp, err := os.CreateTemp("", "slinit-coredump-")
	if err != nil {
		return 1, err
	}
	defer os.Remove(tmp.Name())
	err = copyCore(stopWriter{tmp, sigs}, zr, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 1, fmt.Errorf("decompressing core: %w", err)
	}

	// coredumpctl's call, DEBUGGER [ARGS] EXE -c CORE, which gdb and lldb
	// both take; gdb also gets auto-load turned off (see above).
	argv := append([]string{}, o.debuggerArgs...)
	if filepath.Base(dbg) == "gdb" {
		argv = append(argv, "-iex", "set auto-load off")
	}
	argv = append(argv, exe, "-c", tmp.Name())
	cmd := exec.Command(dbg, argv...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("running %s: %w", dbg, err)
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case sig := <-sigs:
				// Ctrl-C belongs to the debugger, which uses it to
				// interrupt, and the terminal has sent it there already.
				if sig != syscall.SIGINT {
					_ = cmd.Process.Signal(sig)
				}
			case <-done:
				return
			}
		}
	}()
	err = cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 1, fmt.Errorf("running %s: %w", dbg, err)
	}
	return 0, nil
}

// parseSince reads a --since or --until timestamp as journalctl reads
// it: the forms of systemd.time(7) that systemd's parse_timestamp()
// takes (see pkg/sdtime).
func parseSince(s string, now time.Time) (time.Time, error) {
	return sdtime.Parse(s, now)
}
