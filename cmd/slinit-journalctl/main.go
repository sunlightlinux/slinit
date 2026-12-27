// slinit-journalctl — query the slinit journal ring buffer over the
// control socket. Companion tool to slinit(1) / slinitctl(1); provides
// the operator surface for the journal pipeline that emit + hook code
// feed under the hood (see pkg/journal + pkg/service/journal_emit.go).
//
// Wire path in v1:
//
//	slinit-journalctl → CmdJournalQuery over /run/slinit.socket
//	  → pkg/control/journal.go handleJournalQuery
//	  → journal.GlobalBuffer().Query(filter, limit)
//	  → RplyJournalEntry* + RplyJournalDone
//
// Persistent files (Phase 3, /var/log/slinit-journal/*.jsonl) are a
// separate source that the CLI will merge in a later batch; v1 reads
// only the in-process ring buffer.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/internal/atomicfile"
	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/catalog"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/dissect"
	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
	"github.com/sunlightlinux/slinit/pkg/journald"
	"github.com/sunlightlinux/slinit/pkg/machine"
	"github.com/sunlightlinux/slinit/pkg/sdtime"
	"golang.org/x/sys/unix"
)

// defaultSystemSocket is a variable for the tests.
var defaultSystemSocket = "/run/slinit.socket"

const defaultUserSocket = ".slinitctl"

// version is stamped at build time via ldflags -X main.version=vX.Y.Z.
// Local builds without ldflags report "dev" (same convention as slinitctl).
var version = "dev"

// outputFormat is the -o/--output selector. Each format value maps
// to a renderer func in the render() switch below. The short list
// matches systemd's journalctl subset we cover in v1 (short, short-iso,
// cat, json, verbose); full systemd has ~16 modes but the rest are
// deferred to the v2.x scope in project_journal_pipeline.md.
type outputFormat string

const (
	fmtShort           outputFormat = "short"
	fmtShortPrecise    outputFormat = "short-precise"
	fmtShortISO        outputFormat = "short-iso"
	fmtShortISOPrecise outputFormat = "short-iso-precise"
	fmtShortFull       outputFormat = "short-full"
	fmtShortMonotonic  outputFormat = "short-monotonic"
	fmtShortBoottime   outputFormat = "short-boottime"
	fmtShortUnix       outputFormat = "short-unix"
	fmtShortDelta      outputFormat = "short-delta"
	fmtCat             outputFormat = "cat"
	fmtWithUnit        outputFormat = "with-unit"
	fmtJSON            outputFormat = "json"
	fmtJSONPretty      outputFormat = "json-pretty"
	fmtJSONSSE         outputFormat = "json-sse"
	fmtJSONSeq         outputFormat = "json-seq"
	fmtVerbose         outputFormat = "verbose"
	fmtExport          outputFormat = "export"
)

// validFormats lists every format value the -o flag accepts, in the
// order shown by --help. Kept as a slice (not a map) so error messages
// can print a stable, human-friendly enumeration.
var validFormats = []outputFormat{
	fmtShort, fmtShortPrecise, fmtShortISO, fmtShortISOPrecise,
	fmtShortFull, fmtShortMonotonic, fmtShortBoottime, fmtShortDelta, fmtShortUnix,
	fmtCat, fmtWithUnit,
	fmtJSON, fmtJSONPretty, fmtJSONSSE, fmtJSONSeq,
	fmtVerbose, fmtExport,
}

func main() {
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-journalctl: %v\n", err)
		os.Exit(2)
	}
	if opts.facilityHelp {
		printFacilities(os.Stdout, opts.quiet)
		return
	}
	if opts.showHelp {
		printHelp(os.Stdout)
		return
	}
	if opts.showVersion {
		fmt.Println(version)
		return
	}

	opts.color = stdoutColor()
	if err := runQuery(opts); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-journalctl: %v\n", err)
		os.Exit(1)
	}
}

// options holds parsed CLI state. 2b covers -n / -o / --socket-path /
// --user / --system / -h / --version; 2c adds -u / -p / --since / --until / -r;
// later batches (2d-2h) attach the remaining filter fields (-f, -k, -c,
// --list-boots) without renaming existing fields.
type options struct {
	limit       int
	oldest      int  // -n +N: the first N matches instead of the last
	oldestSet   bool // +0 is none of them, where limit 0 is all
	noLines     bool // -n 0: no entry at all (with -f, only what is logged from now on)
	format      outputFormat
	socketPath  string
	systemMode  bool
	userMode    bool
	units       []string         // -u NAME (repeatable) — OR-set of units
	priority    journal.Priority // -p LEVEL — highest priority kept (0..7)
	prioritySet bool             // sentinel distinguishing "not set" from "-p emerg"
	since       int64            // --since — Unix nanoseconds; 0 = unbounded
	until       int64            // --until — Unix nanoseconds; 0 = unbounded
	reverse     bool             // -r — newest first
	follow      bool             // -f — subscribe for new events after backlog
	kernelOnly  bool             // -k / --dmesg — Transport=kernel only
	sourceFile  string           // --file=PATH — read from a journal file instead of the control socket
	files       []string         // every --file, patterns expanded; sourceFile is the first
	listBoots   bool             // --list-boots — print boot index and exit
	bootID      string           // --boot [ID] — restrict to boot ID (empty = current)
	bootSet     bool             // sentinel: --boot was present (with or without ID)
	allBoots    bool             // --boot=all — no boot restriction, older boots on disk included
	exceptBoot  string           // boot whose entries selectFromFiles leaves out (see olderBoots)
	cursor      string           // -c CURSOR — resume from a cursor produced by --show-cursor
	showCursor  bool             // --show-cursor — print a resumable cursor after output
	color       bool             // stdout is a terminal that shows colours
	emptyArg    string           // the last option of emptyVerifyArg given an empty argument
	verify      bool             // --verify — walk FSS tag chain on a --file binary journal
	fssKeyPath  string           // --fss-key PATH — key for --verify

	// --- Group A additions (systemd journalctl parity) ---

	// Display modifiers.
	noHostname      bool     // --no-hostname — drop hostname column in short outputs
	utc             bool     // --utc — render timestamps in UTC instead of local
	truncateNewline bool     // --truncate-newline — cut MESSAGE at first \n
	quiet           bool     // -q/--quiet — suppress info messages (empty file etc.)
	noFull          bool     // --no-full — ellipsize long fields
	fullFlag        bool     // --full — inverse of --no-full (default, kept for parity)
	allFields       bool     // -a/--all — show all field values without ellipsizing
	noTail          bool     // --no-tail — show all matches (inverse of default -n heuristic)
	pagerEnd        bool     // -e/--pager-end — start pager at end (no-op: no pager wired)
	outputFields    []string // --output-fields=A,B,C — restrict verbose/JSON to these keys
	merge           bool     // -m/--merge — merge multiple journal sources (no-op single-source)

	// Filtering.
	identifiers        []string // -t IDENT — SYSLOG_IDENTIFIER include-set
	excludeIdentifiers []string // -T IDENT — SYSLOG_IDENTIFIER exclude-set
	facility           []int    // --facility=NAME|N — SYSLOG_FACILITY= matches (see addFacilityMatches)
	facilitySet        bool     // sentinel: --facility was present
	facilityHelp       bool     // --facility=help — list the names and exit
	grep               string   // -g PATTERN — RE2 regex on MESSAGE
	grepCaseSensitive  bool     // --case-sensitive[=BOOL] — override -g's default heuristic
	grepCaseSet        bool     // sentinel: user explicitly passed --case-sensitive
	thisBoot           bool     // --this-boot — alias for --boot=0
	userUnitFilters    []string // -U/--user-unit — user-scope unit filter

	// Introspection sub-commands (short-circuit before running a query).
	fieldName  string // -F/--field FIELD — list unique values for FIELD
	fieldsList bool   // --fields — list all known field names
	headerDump bool   // --header — dump journal file headers (--file mode)
	diskUsage  bool   // --disk-usage — total bytes across on-disk journals

	// Cursor / source extensions.
	afterCursor string // --after-cursor — same as -c but positions strictly after
	cursorFile  string // --cursor-file FILE — load+persist cursor via file
	directory   string // -D/--directory DIR — glob *.jsonl / *.slj under DIR
	root        string // --root PATH — filesystem root prefix for source lookups

	// foreignDir: directory is a container's or an image's, set by -M
	// and --image. A symlink in it may name a host file, so only its
	// regular files are read.
	foreignDir bool

	// --- Group B: maintenance ---

	sync        bool          // --sync — force daemon fsync via SIGUSR1
	rotate      bool          // --rotate — force daemon rotation via SIGUSR2
	vacuumSize  int64         // --vacuum-size=SIZE — prune to at most SIZE bytes
	vacuumFiles int           // --vacuum-files=N — keep at most N archived files
	vacuumTime  time.Duration // --vacuum-time=TIME — drop files older than TIME
	vacuumSet   bool          // sentinel — any of the three vacuum flags was passed
	pidFile     string        // --pid-file PATH — override /run/slinit-journald.pid

	// --- Group C: FSS ---

	setupKeys   bool          // --setup-keys — mint fresh FSS key + print verification token
	verifyKey   string        // --verify-key=KEY — inline verification token (alternative to --fss-key)
	fssInterval time.Duration // --interval=DUR — epoch duration for --setup-keys
	force       bool          // --force — overwrite existing --setup-keys output
	syncOnExit  bool          // --synchronize-on-exit — accepted for parity; we always fsync on Close

	// --- Sprint 2: volatile ⇄ persistent switching ---

	flush              bool // --flush — signal SIGRTMIN+0: migrate volatile → persistent
	relinquishVar      bool // --relinquish-var — SIGRTMIN+1: close persistent, reopen at volatile
	smartRelinquishVar bool // --smart-relinquish-var — only relinquish when /var is a separate mount

	// --- Sprint 3: journal namespaces ---

	namespace      string // --namespace=NS — filter + route to NS daemon
	listNamespaces bool   // --list-namespaces — enumerate namespaces from filesystem

	// --- Sprint 4: disk image dissection ---

	image       string // --image=PATH — losetup + mount + read journal from image
	imagePolicy string // --image-policy=POLICY — parsed via pkg/dissect.ParsePolicy

	// --- Group D: catalog ---

	catalog       bool // -x/--catalog — augment MESSAGE with catalog text
	dumpCatalog   bool // --dump-catalog
	updateCatalog bool // --update-catalog
	listCatalog   bool // --list-catalog

	// --- Group E: invocation ---

	invocation       string // --invocation=UUID — filter events by SLINIT_INVOCATION_ID
	latestInvocation bool   // -I — resolve to the latest invocation ID for -u UNIT at run time
	listInvocations  bool   // --list-invocations — list invocations for --unit
	machineTarget    string // -M --machine=CONTAINER — query a registered container

	// priorityFrom is the most urgent priority kept: the FROM of
	// -p FROM..TO; 0 (emerg) without a range.
	priorityFrom journal.Priority

	// matchArgs are the positional FIELD=VALUE, "+" and path
	// arguments; matches, the groups they make (see pkg/journal/match.go).
	matchArgs []string
	matches   [][]string

	// visit, when set, is given the entries selectFromFiles selects
	// without a -n, in the order the files hold them; none are kept.
	// See eachSelected.
	visit func(*journal.Event)

	showHelp    bool
	showVersion bool
}

// parseArgs is a bespoke flag parser matching slinitctl's style —
// hand-rolled so long forms (--socket-path=/tmp/x) coexist with short
// forms (-n 20) and future --key=value additions land without a stdlib
// flag package rewrite. Returns options fully populated with defaults
// for any flag not on the command line.
func parseArgs(args []string) (options, error) {
	opts := options{
		format: fmtShort,
	}
	now := time.Now() // --since and --until are relative to one instant
	for len(args) > 0 {
		a := args[0]
		if emptyVerifyArg(args) {
			opts.emptyArg, _, _ = strings.Cut(a, "=")
		}
		switch {
		case a == "-h" || a == "--help":
			opts.showHelp = true
			return opts, nil

		case a == "--version":
			opts.showVersion = true
			return opts, nil

		case a == "-n" || a == "--lines":
			// journalctl's -n takes the next word only when it is a
			// count; with none, or with the matches next, it is 10.
			if len(args) < 2 || startsMatches(args[1]) {
				opts.limit, opts.oldest, opts.oldestSet, opts.noLines = 10, 0, false, false
				args = args[1:]
				break
			}
			if err := opts.setLines(args[1]); err != nil {
				return opts, fmt.Errorf("%s: %w", a, err)
			}
			args = args[2:]

		case strings.HasPrefix(a, "-n"):
			// -n20 shorthand.
			if err := opts.setLines(strings.TrimPrefix(a, "-n")); err != nil {
				return opts, fmt.Errorf("-n: %w", err)
			}
			args = args[1:]

		case strings.HasPrefix(a, "--lines="):
			if err := opts.setLines(strings.TrimPrefix(a, "--lines=")); err != nil {
				return opts, fmt.Errorf("--lines: %w", err)
			}
			args = args[1:]

		case a == "-o" || a == "--output":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			f, err := parseFormat(args[1])
			if err != nil {
				return opts, err
			}
			opts.format = f
			args = args[2:]

		case strings.HasPrefix(a, "--output="):
			f, err := parseFormat(strings.TrimPrefix(a, "--output="))
			if err != nil {
				return opts, err
			}
			opts.format = f
			args = args[1:]

		case a == "--socket-path":
			if len(args) < 2 {
				return opts, errors.New("--socket-path requires an argument")
			}
			opts.socketPath = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--socket-path="):
			opts.socketPath = strings.TrimPrefix(a, "--socket-path=")
			args = args[1:]

		case a == "--system":
			opts.systemMode = true
			args = args[1:]

		case a == "--user":
			opts.userMode = true
			args = args[1:]

		case a == "-u" || a == "--unit":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.units = append(opts.units, args[1])
			args = args[2:]

		case strings.HasPrefix(a, "--unit="):
			opts.units = append(opts.units, strings.TrimPrefix(a, "--unit="))
			args = args[1:]

		case a == "-p" || a == "--priority":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			from, to, err := parsePriorityRange(args[1])
			if err != nil {
				return opts, err
			}
			opts.priorityFrom, opts.priority = from, to
			opts.prioritySet = true
			args = args[2:]

		case strings.HasPrefix(a, "--priority="):
			from, to, err := parsePriorityRange(strings.TrimPrefix(a, "--priority="))
			if err != nil {
				return opts, err
			}
			opts.priorityFrom, opts.priority = from, to
			opts.prioritySet = true
			args = args[1:]

		case a == "-S" || a == "--since":
			if len(args) < 2 {
				return opts, errors.New("--since requires an argument")
			}
			t, err := parseTimeArg(args[1], now)
			if err != nil {
				return opts, fmt.Errorf("--since: %w", err)
			}
			opts.since = t.UnixNano()
			args = args[2:]

		case strings.HasPrefix(a, "--since="):
			t, err := parseTimeArg(strings.TrimPrefix(a, "--since="), now)
			if err != nil {
				return opts, fmt.Errorf("--since: %w", err)
			}
			opts.since = t.UnixNano()
			args = args[1:]

		case a == "--until":
			if len(args) < 2 {
				return opts, errors.New("--until requires an argument")
			}
			t, err := parseTimeArg(args[1], now)
			if err != nil {
				return opts, fmt.Errorf("--until: %w", err)
			}
			opts.until = t.UnixNano()
			args = args[2:]

		case strings.HasPrefix(a, "--until="):
			t, err := parseTimeArg(strings.TrimPrefix(a, "--until="), now)
			if err != nil {
				return opts, fmt.Errorf("--until: %w", err)
			}
			opts.until = t.UnixNano()
			args = args[1:]

		case a == "-r" || a == "--reverse":
			opts.reverse = true
			args = args[1:]

		case a == "-f" || a == "--follow":
			opts.follow = true
			args = args[1:]

		case a == "-k" || a == "--dmesg":
			opts.kernelOnly = true
			args = args[1:]

		case a == "-i" || a == "--file":
			if len(args) < 2 {
				return opts, errors.New("--file requires an argument")
			}
			opts.addFiles(args[1])
			args = args[2:]

		case strings.HasPrefix(a, "--file="):
			opts.addFiles(strings.TrimPrefix(a, "--file="))
			args = args[1:]

		case a == "--list-boots":
			opts.listBoots = true
			args = args[1:]

		case a == "--no-legend":
			// journalctl drops the table heading of --list-boots with it;
			// slinit's list has none, so there is nothing to drop.
			args = args[1:]

		case a == "--boot" || a == "-b":
			// Optional ID argument. Peek: next token that DOESN'T look
			// like another flag (starts with '-' UNLESS it's a numeric
			// index like "0" or "-1") is treated as the boot spec.
			// See parseIDSpec for what a spec can be.
			if len(args) >= 2 && looksLikeBootSpec(args[1]) {
				opts.setBoot(args[1])
				args = args[2:]
			} else {
				opts.setBoot("")
				args = args[1:]
			}

		case strings.HasPrefix(a, "--boot="):
			opts.setBoot(strings.TrimPrefix(a, "--boot="))
			args = args[1:]

		case strings.HasPrefix(a, "-b"):
			// -b<spec> without space (systemd shorthand: -b0, -b-1)
			opts.setBoot(strings.TrimPrefix(a, "-b"))
			args = args[1:]

		case a == "-c" || a == "--cursor":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.cursor = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--cursor="):
			opts.cursor = strings.TrimPrefix(a, "--cursor=")
			args = args[1:]

		case a == "--show-cursor":
			opts.showCursor = true
			args = args[1:]

		case a == "--verify":
			opts.verify = true
			args = args[1:]

		case a == "--fss-key":
			if len(args) < 2 {
				return opts, errors.New("--fss-key requires an argument")
			}
			opts.fssKeyPath = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--fss-key="):
			opts.fssKeyPath = strings.TrimPrefix(a, "--fss-key=")
			args = args[1:]

		// --- Group A: display modifiers ---

		case a == "-W" || a == "--no-hostname":
			opts.noHostname = true
			args = args[1:]

		case a == "--utc":
			opts.utc = true
			args = args[1:]

		case a == "--truncate-newline":
			opts.truncateNewline = true
			args = args[1:]

		case a == "-q" || a == "--quiet":
			opts.quiet = true
			args = args[1:]

		case a == "--no-full":
			opts.noFull = true
			args = args[1:]

		case a == "-l" || a == "--full":
			opts.fullFlag = true
			args = args[1:]

		case a == "-a" || a == "--all":
			opts.allFields = true
			args = args[1:]

		case a == "--no-tail":
			opts.noTail = true
			args = args[1:]

		case a == "-e" || a == "--pager-end":
			opts.pagerEnd = true
			args = args[1:]

		case a == "--output-fields":
			if len(args) < 2 {
				return opts, errors.New("--output-fields requires an argument")
			}
			opts.outputFields = splitCSVFields(args[1])
			args = args[2:]

		case strings.HasPrefix(a, "--output-fields="):
			opts.outputFields = splitCSVFields(strings.TrimPrefix(a, "--output-fields="))
			args = args[1:]

		case a == "-m" || a == "--merge":
			opts.merge = true
			args = args[1:]

		// --- Group A: filtering ---

		case a == "-t" || a == "--identifier":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.identifiers = append(opts.identifiers, args[1])
			args = args[2:]

		case strings.HasPrefix(a, "--identifier="):
			opts.identifiers = append(opts.identifiers, strings.TrimPrefix(a, "--identifier="))
			args = args[1:]

		case a == "-T" || a == "--exclude-identifier":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.excludeIdentifiers = append(opts.excludeIdentifiers, args[1])
			args = args[2:]

		case strings.HasPrefix(a, "--exclude-identifier="):
			opts.excludeIdentifiers = append(opts.excludeIdentifiers, strings.TrimPrefix(a, "--exclude-identifier="))
			args = args[1:]

		case a == "--facility":
			if len(args) < 2 {
				return opts, errors.New("--facility requires an argument")
			}
			fs, err := parseFacilityList(args[1])
			if errors.Is(err, errFacilityHelp) {
				// journalctl lists the names and exits, there and then.
				opts.facilityHelp = true
				return opts, nil
			}
			if err != nil {
				return opts, err
			}
			opts.facility = append(opts.facility, fs...)
			opts.facilitySet = true
			args = args[2:]

		case strings.HasPrefix(a, "--facility="):
			fs, err := parseFacilityList(strings.TrimPrefix(a, "--facility="))
			if errors.Is(err, errFacilityHelp) {
				// journalctl lists the names and exits, there and then.
				opts.facilityHelp = true
				return opts, nil
			}
			if err != nil {
				return opts, err
			}
			opts.facility = append(opts.facility, fs...)
			opts.facilitySet = true
			args = args[1:]

		case a == "-g" || a == "--grep":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.grep = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--grep="):
			opts.grep = strings.TrimPrefix(a, "--grep=")
			args = args[1:]

		case a == "--case-sensitive":
			opts.grepCaseSensitive = true
			opts.grepCaseSet = true
			args = args[1:]

		case strings.HasPrefix(a, "--case-sensitive="):
			b, err := parseBoolArg(strings.TrimPrefix(a, "--case-sensitive="))
			if err != nil {
				return opts, fmt.Errorf("--case-sensitive: %w", err)
			}
			opts.grepCaseSensitive = b
			opts.grepCaseSet = true
			args = args[1:]

		case a == "--this-boot":
			opts.thisBoot = true
			opts.setBoot("0")
			args = args[1:]

		case a == "-U" || a == "--user-unit":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.userUnitFilters = append(opts.userUnitFilters, args[1])
			opts.userMode = true
			args = args[2:]

		case strings.HasPrefix(a, "--user-unit="):
			opts.userUnitFilters = append(opts.userUnitFilters, strings.TrimPrefix(a, "--user-unit="))
			opts.userMode = true
			args = args[1:]

		// --- Group A: introspection ---

		case a == "-F" || a == "--field":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.fieldName = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--field="):
			opts.fieldName = strings.TrimPrefix(a, "--field=")
			args = args[1:]

		case a == "-N" || a == "--fields":
			opts.fieldsList = true
			args = args[1:]

		case a == "--header":
			opts.headerDump = true
			args = args[1:]

		case a == "--disk-usage":
			opts.diskUsage = true
			args = args[1:]

		// --- Group A: cursor / source ---

		case a == "--after-cursor":
			if len(args) < 2 {
				return opts, errors.New("--after-cursor requires an argument")
			}
			opts.afterCursor = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--after-cursor="):
			opts.afterCursor = strings.TrimPrefix(a, "--after-cursor=")
			args = args[1:]

		case a == "--cursor-file":
			if len(args) < 2 {
				return opts, errors.New("--cursor-file requires an argument")
			}
			opts.cursorFile = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--cursor-file="):
			opts.cursorFile = strings.TrimPrefix(a, "--cursor-file=")
			args = args[1:]

		case a == "-D" || a == "--directory":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.directory = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--directory="):
			opts.directory = strings.TrimPrefix(a, "--directory=")
			args = args[1:]

		case a == "--root":
			if len(args) < 2 {
				return opts, errors.New("--root requires an argument")
			}
			opts.root = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--root="):
			opts.root = strings.TrimPrefix(a, "--root=")
			args = args[1:]

		// --- Group B: maintenance ---

		case a == "--sync":
			opts.sync = true
			args = args[1:]

		case a == "--rotate":
			opts.rotate = true
			args = args[1:]

		case a == "--vacuum-size":
			if len(args) < 2 {
				return opts, errors.New("--vacuum-size requires an argument")
			}
			n, err := parseSizeArg(args[1])
			if err != nil {
				return opts, fmt.Errorf("--vacuum-size: %w", err)
			}
			opts.vacuumSize = n
			opts.vacuumSet = true
			args = args[2:]

		case strings.HasPrefix(a, "--vacuum-size="):
			n, err := parseSizeArg(strings.TrimPrefix(a, "--vacuum-size="))
			if err != nil {
				return opts, fmt.Errorf("--vacuum-size: %w", err)
			}
			opts.vacuumSize = n
			opts.vacuumSet = true
			args = args[1:]

		case a == "--vacuum-files":
			if len(args) < 2 {
				return opts, errors.New("--vacuum-files requires an argument")
			}
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 0 {
				return opts, fmt.Errorf("--vacuum-files: invalid count %q", args[1])
			}
			opts.vacuumFiles = n
			opts.vacuumSet = true
			args = args[2:]

		case strings.HasPrefix(a, "--vacuum-files="):
			n, err := strconv.Atoi(strings.TrimPrefix(a, "--vacuum-files="))
			if err != nil || n < 0 {
				return opts, fmt.Errorf("--vacuum-files: invalid count %q", strings.TrimPrefix(a, "--vacuum-files="))
			}
			opts.vacuumFiles = n
			opts.vacuumSet = true
			args = args[1:]

		case a == "--vacuum-time":
			if len(args) < 2 {
				return opts, errors.New("--vacuum-time requires an argument")
			}
			d, err := parseDurationArg(args[1])
			if err != nil {
				return opts, fmt.Errorf("--vacuum-time: %w", err)
			}
			opts.vacuumTime = d
			opts.vacuumSet = true
			args = args[2:]

		case strings.HasPrefix(a, "--vacuum-time="):
			d, err := parseDurationArg(strings.TrimPrefix(a, "--vacuum-time="))
			if err != nil {
				return opts, fmt.Errorf("--vacuum-time: %w", err)
			}
			opts.vacuumTime = d
			opts.vacuumSet = true
			args = args[1:]

		case a == "--pid-file":
			if len(args) < 2 {
				return opts, errors.New("--pid-file requires an argument")
			}
			opts.pidFile = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--pid-file="):
			opts.pidFile = strings.TrimPrefix(a, "--pid-file=")
			args = args[1:]

		// --- Group C: FSS ---

		case a == "--setup-keys":
			opts.setupKeys = true
			args = args[1:]

		case a == "--verify-key":
			if len(args) < 2 {
				return opts, errors.New("--verify-key requires an argument")
			}
			opts.verifyKey = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--verify-key="):
			opts.verifyKey = strings.TrimPrefix(a, "--verify-key=")
			args = args[1:]

		case a == "--interval":
			if len(args) < 2 {
				return opts, errors.New("--interval requires an argument")
			}
			d, err := parseDurationArg(args[1])
			if err != nil {
				return opts, fmt.Errorf("--interval: %w", err)
			}
			opts.fssInterval = d
			args = args[2:]

		case strings.HasPrefix(a, "--interval="):
			d, err := parseDurationArg(strings.TrimPrefix(a, "--interval="))
			if err != nil {
				return opts, fmt.Errorf("--interval: %w", err)
			}
			opts.fssInterval = d
			args = args[1:]

		case a == "--force":
			opts.force = true
			args = args[1:]

		case a == "--synchronize-on-exit":
			// Accepted for systemd parity. Slinit already fsyncs the
			// active sink on Close (see FileSink.Close / BinarySink.Close)
			// so there's nothing extra to configure at exit time.
			opts.syncOnExit = true
			args = args[1:]

		case strings.HasPrefix(a, "--synchronize-on-exit="):
			b, err := parseBoolArg(strings.TrimPrefix(a, "--synchronize-on-exit="))
			if err != nil {
				return opts, fmt.Errorf("--synchronize-on-exit: %w", err)
			}
			opts.syncOnExit = b
			args = args[1:]

		// --- Sprint 2: volatile ⇄ persistent switching ---

		case a == "--flush":
			opts.flush = true
			args = args[1:]

		case a == "--relinquish-var":
			opts.relinquishVar = true
			args = args[1:]

		case a == "--smart-relinquish-var":
			opts.smartRelinquishVar = true
			args = args[1:]

		// --- Sprint 3: journal namespaces ---

		case a == "--namespace":
			if len(args) < 2 {
				return opts, errors.New("--namespace requires an argument")
			}
			opts.namespace = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--namespace="):
			opts.namespace = strings.TrimPrefix(a, "--namespace=")
			args = args[1:]

		case a == "--list-namespaces":
			opts.listNamespaces = true
			args = args[1:]

		// --- Sprint 4: disk image dissection ---

		case a == "--image":
			if len(args) < 2 {
				return opts, errors.New("--image requires an argument")
			}
			opts.image = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--image="):
			opts.image = strings.TrimPrefix(a, "--image=")
			args = args[1:]

		case a == "--image-policy":
			if len(args) < 2 {
				return opts, errors.New("--image-policy requires an argument")
			}
			opts.imagePolicy = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--image-policy="):
			opts.imagePolicy = strings.TrimPrefix(a, "--image-policy=")
			args = args[1:]

		// --- Group D: catalog ---

		case a == "-x" || a == "--catalog":
			opts.catalog = true
			args = args[1:]

		case a == "--dump-catalog":
			opts.dumpCatalog = true
			args = args[1:]

		case a == "--update-catalog":
			opts.updateCatalog = true
			args = args[1:]

		case a == "--list-catalog":
			opts.listCatalog = true
			args = args[1:]

		// --- Group E: invocation ---

		case a == "--invocation":
			if len(args) < 2 {
				return opts, errors.New("--invocation requires an argument")
			}
			opts.invocation = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--invocation="):
			opts.invocation = strings.TrimPrefix(a, "--invocation=")
			args = args[1:]

		case a == "--list-invocations":
			opts.listInvocations = true
			args = args[1:]

		case a == "-I":
			// systemd: "-I" is the shortcut for "the latest
			// invocation of the specified -u UNIT". Resolved at run
			// time (see runQuery) — needs a unit + event gather.
			opts.latestInvocation = true
			args = args[1:]

		case a == "--no-pager":
			// systemd invokes $PAGER for long output; slinit never
			// does — accept silently so scripts ported from systemd
			// keep working without a WARN spew.
			args = args[1:]

		case a == "-M" || a == "--machine":
			if len(args) < 2 {
				return opts, fmt.Errorf("%s requires an argument", a)
			}
			opts.machineTarget = args[1]
			args = args[2:]

		case strings.HasPrefix(a, "--machine="):
			opts.machineTarget = strings.TrimPrefix(a, "--machine=")
			args = args[1:]

		case a == "+" || !strings.HasPrefix(a, "-"):
			// journalctl's matches: FIELD=VALUE, "+", or a path.
			opts.matchArgs = append(opts.matchArgs, a)
			args = args[1:]

		case a == "--":
			// The end of the options: the rest are matches.
			opts.matchArgs = append(opts.matchArgs, args[1:]...)
			args = nil

		default:
			if split, ok := splitShortOptions(a); ok {
				args = append(split, args[1:]...)
				break
			}
			return opts, fmt.Errorf("unknown argument %q (try -h)", a)
		}
	}
	if opts.verify && opts.emptyArg != "" {
		return opts, fmt.Errorf("--verify: %s has an empty argument", opts.emptyArg)
	}
	if len(opts.matchArgs) > 0 {
		m, err := parseMatches(opts)
		if err != nil {
			return opts, err
		}
		opts.matches = m
	}
	opts.matches = addFacilityMatches(opts.matches, opts.facility)
	units := journal.QueryFilter{Units: wireUnits(opts)}
	if err := units.CompileUnits(); err != nil {
		return opts, fmt.Errorf("-u: %w", err)
	}
	idents := journal.QueryFilter{Identifiers: opts.identifiers, ExcludeIdentifiers: opts.excludeIdentifiers}
	if err := idents.CompileIdentifiers(); err != nil {
		return opts, fmt.Errorf("-t or -T: %w", err)
	}
	if opts.since != 0 && opts.until != 0 && opts.since > opts.until {
		return opts, errors.New("--since= must be before --until=")
	}
	// As journalctl refuses them: the first N of a journal that goes on,
	// or is read from its end, is not what either option shows.
	// The lists of boots and invocations are cut first, then reversed.
	if opts.oldestSet && (opts.reverse || opts.follow) && !opts.listBoots && !opts.listInvocations {
		return opts, errors.New("--lines=+N is unsupported when --reverse or --follow is specified")
	}
	return opts, nil
}

// emptyVerifyArg reports whether args starts with an option that names
// what is read, and an empty argument for it, as --file="$UNSET" gives.
// Such an option is passed over; --verify refuses it, or the system's
// journal would be checked, and pass, for one that was not looked at.
func emptyVerifyArg(args []string) bool {
	name, val, ok := strings.Cut(args[0], "=")
	if !ok && len(args) > 1 {
		val = args[1]
		ok = true
	}
	switch name {
	case "-i", "--file", "-D", "--directory", "-M", "--machine", "--root", "--image":
		return ok && val == ""
	}
	return false
}

// addFiles takes one --file, which may be given several times and be a
// shell pattern, as journalctl's. A pattern that matches nothing is a name:
// opening it gives the error. A second --file used to replace the first
// without a word. An empty one, as --file="$UNSET" gives, names no file.
func (o *options) addFiles(arg string) {
	if arg == "" {
		return
	}
	names := []string{arg}
	if _, err := os.Lstat(arg); err != nil {
		if m, err := filepath.Glob(arg); err == nil {
			// Not the sidecars a "*" takes in, nor a file twice.
			if m = journalFilesOf(m); len(m) > 0 {
				names = m
			}
		}
	}
	for _, n := range names {
		if !slices.Contains(o.files, n) {
			o.files = append(o.files, n)
		}
	}
	sortJournalFiles(o.files)
	o.sourceFile = o.files[0]
}

// fileList is the files of --file.
func (o *options) fileList() []string {
	if len(o.files) > 0 {
		return o.files
	}
	return []string{o.sourceFile}
}

// wireUnits is the -u and --user-unit names as the request carries
// them. A name with the ".service" suffix goes with its bare form too:
// slinit names services without it, and a PID 1 older than 4.18.0
// compares the names exactly.
func wireUnits(opts options) []string {
	return bothSpellings(append(append([]string{}, opts.units...), opts.userUnitFilters...))
}

// fileFilter is the filter for journal files. The system's hold the
// entries of root's user instance too, so --user-unit is kept apart from
// -u there; a live query of a user instance needs no such thing.
func fileFilter(opts options) journal.QueryFilter {
	f := buildRequest(opts).ToFilter()
	f.Units, f.UserUnits = bothSpellings(opts.units), bothSpellings(opts.userUnitFilters)
	return f
}

// bothSpellings adds the bare form of the names that end in ".service".
func bothSpellings(names []string) []string {
	var units []string
	for _, u := range names {
		units = append(units, u)
		if base, ok := strings.CutSuffix(u, ".service"); ok && base != "" &&
			!strings.ContainsAny(u, "*?[\\") {
			units = append(units, base)
		}
	}
	return units
}

// addFacilityMatches adds --facility to the matches the way journalctl
// does: SYSLOG_FACILITY= terms, which OR with each other and AND with
// the other fields of every group.
func addFacilityMatches(groups [][]string, facilities []int) [][]string {
	if len(facilities) == 0 {
		return groups
	}
	var terms []string
	for _, f := range facilities {
		terms = append(terms, "SYSLOG_FACILITY="+strconv.Itoa(f))
	}
	if len(groups) == 0 {
		return [][]string{terms}
	}
	for i := range groups {
		groups[i] = append(groups[i], terms...)
	}
	return groups
}

// Short options by what follows their letter, as journalctl declares
// them to getopt: nothing, an argument, or an optional one.
const (
	shortNoArg       = "aefhklmqrxINW"
	shortArg         = "cgioptuDFMSTU"
	shortOptionalArg = "bn"
)

// splitShortOptions splits a word of bundled short options the way
// getopt reads it, "-xeu" into "-x" "-e" "-u" and "-ocat" into "-o"
// "cat", so "journalctl -xeu UNIT" works. A letter that takes an
// argument ends the bundle: the rest of the word is its argument, or
// with none left it takes the next word. -b and -n keep the rest of the
// word attached ("-b-1", "-n20"), which is how their cases read an
// optional argument. It reports false unless every letter up to that
// point is an option, so a word it cannot split is still refused.
func splitShortOptions(a string) ([]string, bool) {
	if len(a) < 3 || a[0] != '-' || a[1] == '-' {
		return nil, false
	}
	var out []string
	for i := 1; i < len(a); i++ {
		c, rest := a[i:i+1], a[i+1:]
		switch {
		case strings.Contains(shortNoArg, c):
			out = append(out, "-"+c)
		case strings.Contains(shortArg, c):
			out = append(out, "-"+c)
			if rest != "" {
				out = append(out, rest)
			}
			return out, true
		case strings.Contains(shortOptionalArg, c):
			return append(out, "-"+c+rest), true
		default:
			return nil, false
		}
	}
	return out, true
}

// parseMatches turns the positional arguments into match groups, an
// absolute path into journalctl's matches for that file first.
func parseMatches(opts options) ([][]string, error) {
	terms := make([]string, 0, len(opts.matchArgs))
	for _, a := range opts.matchArgs {
		if !filepath.IsAbs(a) {
			terms = append(terms, a)
			continue
		}
		// The file is looked up here, not in the root or image
		// being read, as journalctl refuses to.
		if opts.root != "" || opts.image != "" || opts.machineTarget != "" {
			return nil, fmt.Errorf("a path match (%s) is not supported with --root, --image or -M", a)
		}
		pt, err := pathMatches(a)
		if err != nil {
			return nil, err
		}
		terms = append(terms, pt...)
	}
	return journal.ParseMatchArgs(terms)
}

// setBoot takes a -b spec. "all" takes back an earlier -b, as in
// journalctl, and asks for the older boots too, which a query of the
// live journal leaves out otherwise.
func (o *options) setBoot(spec string) {
	o.bootSet, o.bootID, o.allBoots = true, spec, false
	if spec == "all" {
		o.bootSet, o.bootID, o.allBoots = false, "", true
	}
}

// parseIDSpec reads a -b or --invocation spec as journalctl's
// parse_id_descriptor: OFFSET, ID, or ID and a signed OFFSET. It reports
// false for anything else.
func parseIDSpec(spec string) (id string, off int, ok bool) {
	if len(spec) >= 32 {
		if id, spec = spec[:32], spec[32:]; !isAllHex(id) {
			return "", 0, false
		}
		if spec == "" {
			return id, 0, true
		}
		if spec[0] != '-' && spec[0] != '+' {
			return "", 0, false
		}
	}
	off, err := strconv.Atoi(spec)
	return id, off, err == nil
}

// specIndex is the place in ids, oldest first, of what a spec names: an
// offset from id, or without one counted from 1 at the oldest when it is
// positive and back from 0 at the newest when it is not.
func specIndex(ids []string, id string, off int) (int, bool) {
	i := len(ids) - 1 + off
	switch {
	case id != "":
		at := slices.Index(ids, id)
		if at < 0 {
			return 0, false
		}
		i = at + off
	case off > 0:
		i = off - 1
	}
	return i, i >= 0 && i < len(ids)
}

// listWindow is the part of a list of n, oldest first, that -n asks for:
// the last N or with +N the first N.
func (o *options) listWindow(n int) (from, to int) {
	switch {
	case o.oldestSet:
		return 0, min(o.oldest, n)
	case o.limit > 0:
		return max(0, n-o.limit), n
	}
	return 0, n
}

// setLines reads the value of -n as journalctl's parse_lines: a count
// (the last N), "all" (no limit) or +N (the first N, oldest first).
func (o *options) setLines(v string) error {
	o.limit, o.oldest, o.oldestSet, o.noLines = 0, 0, false, false
	if v == "all" {
		return nil
	}
	first := strings.HasPrefix(v, "+")
	n, err := strconv.Atoi(strings.TrimPrefix(v, "+"))
	if err != nil || n < 0 || strings.HasPrefix(strings.TrimPrefix(v, "+"), "+") {
		return fmt.Errorf("invalid count %q", v)
	}
	if first {
		o.oldest, o.oldestSet = n, true
	} else {
		o.limit = n
		o.noLines = n == 0
	}
	return nil
}

// startsMatches reports whether s is a match argument: FIELD=VALUE,
// "+" or an absolute path. An option with an optional argument (-b,
// -n) leaves such a word to the matches, as journalctl's peek does:
// its parse_id_descriptor and parse_lines accept none of them.
func startsMatches(s string) bool {
	return s == "+" || filepath.IsAbs(s) || journal.IsMatchTerm(s)
}

// commLen is the kernel's TASK_COMM_LEN less its NUL: the longest _COMM.
const commLen = 15

// pathMatches is journalctl's add_matches_for_path: an executable gives
// _EXE= of its resolved path; a script gives _COMM= of its name, and
// _EXE= of its interpreter unless that is a symlink. journalctl gives a
// device node _KERNEL_DEVICE= matches; see deviceMatches.
func pathMatches(path string) ([]string, error) {
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("couldn't canonicalize path %q: %w", path, err)
	}
	pathRaceHook(p)
	interp, err := readExecutable(p)
	var dev *deviceNode
	if errors.As(err, &dev) {
		return deviceMatches(dev)
	}
	if err != nil {
		return nil, err
	}
	if interp == "" {
		return []string{"_EXE=" + p}, nil
	}
	comm := filepath.Base(p)
	if len(comm) > commLen {
		comm = comm[:commLen]
	}
	terms := []string{"_COMM=" + comm}
	if fi, err := os.Lstat(interp); err == nil && fi.Mode()&os.ModeSymlink == 0 {
		terms = append(terms, "_EXE="+interp)
	}
	return terms, nil
}

// deviceNode is readExecutable's answer for a device node.
type deviceNode struct {
	path  string
	block bool
	rdev  uint64
}

func (d *deviceNode) Error() string { return d.path + " is a device node" }

// sysfsRoot is where sysfs is mounted; tests change it.
var sysfsRoot = "/sys"

// deviceMatches is journalctl's add_matches_for_device: what the kernel
// logged in this boot for the device or for one it is on, such as the disk
// of a partition and the controller of a disk. Each is named in
// KERNEL_DEVICE by its number (b8:1) or, without one, by its subsystem and
// name (+scsi:0:0:0:0). A later boot can give the numbers to others. Only the
// kernel's own entries match: any sender can add a KERNEL_DEVICE field.
func deviceMatches(d *deviceNode) ([]string, error) {
	kind, class := "c", "char"
	if d.block {
		kind, class = "b", "block"
	}
	num := fmt.Sprintf("%d:%d", unix.Major(d.rdev), unix.Minor(d.rdev))
	dir, err := filepath.EvalSymlinks(filepath.Join(sysfsRoot, "dev", class, num))
	if err != nil {
		return nil, fmt.Errorf("failed to get device %s: %w", d.path, err)
	}
	terms := []string{"KERNEL_DEVICE=" + kind + num}
	top, err := filepath.EvalSymlinks(filepath.Join(sysfsRoot, "devices"))
	if err != nil {
		return nil, fmt.Errorf("failed to get device %s: %w", d.path, err)
	}
	for ; strings.HasPrefix(dir, top+"/"); dir = filepath.Dir(dir) {
		link, err := os.Readlink(filepath.Join(dir, "subsystem"))
		if err != nil {
			continue // a directory between two devices
		}
		subsys := filepath.Base(link)
		// A "/" of the name is a "!" in sysfs.
		name := strings.ReplaceAll(filepath.Base(dir), "!", "/")
		terms = append(terms, "KERNEL_DEVICE=+"+subsys+":"+name)
		if n, err := os.ReadFile(filepath.Join(dir, "dev")); err == nil {
			kind := "c"
			if subsys == "block" {
				kind = "b"
			}
			if t := "KERNEL_DEVICE=" + kind + strings.TrimSpace(string(n)); t != terms[0] {
				terms = append(terms, t)
			}
		}
	}
	terms = append(terms, "_TRANSPORT="+string(journal.TransportKernel))
	if boot := readCurrentBootID(); boot != "" {
		terms = append(terms, "_BOOT_ID="+boot)
	}
	return terms, nil
}

// pathRaceHook runs between resolving a path match and opening it;
// tests swap the file there.
var pathRaceHook = func(string) {}

// readExecutable checks that the resolved path p is an executable
// regular file and returns the interpreter its "#!" line names ("" for
// none). One descriptor serves the check and the read: stat-then-open
// by name let the file change between the two (a FIFO blocked root's
// open; a device opened has side effects). An O_PATH descriptor is
// checked without opening the file; only a regular file is then
// opened, through that same descriptor, non-blocking. A symlink in its
// place is not followed.
func readExecutable(p string) (string, error) {
	fd, err := syscall.Open(p, unix.O_PATH|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("couldn't open path %q: %w", p, err)
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return "", fmt.Errorf("couldn't stat path %q: %w", p, err)
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
		if st.Mode&0o111 == 0 {
			return "", fmt.Errorf("file is neither a device node nor executable: %s", p)
		}
	case syscall.S_IFCHR, syscall.S_IFBLK:
		return "", &deviceNode{path: p, block: st.Mode&syscall.S_IFMT == syscall.S_IFBLK, rdev: uint64(st.Rdev)}
	default:
		return "", fmt.Errorf("file is neither a device node nor executable: %s", p)
	}
	rfd, err := syscall.Open("/proc/self/fd/"+strconv.Itoa(fd), syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("couldn't read %s: %w", p, err)
	}
	f := os.NewFile(uintptr(rfd), p)
	defer f.Close()
	buf := make([]byte, 4096)
	n, _ := io.ReadFull(f, buf)
	line, _, _ := strings.Cut(string(buf[:n]), "\n")
	rest, ok := strings.CutPrefix(line, "#!")
	if !ok {
		return "", nil
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

// splitCSVFields tokenizes a comma-separated field list into a slice
// with whitespace trimmed. Empty tokens are dropped so
// `--output-fields=,A,,B,` behaves the same as `--output-fields=A,B`.
func splitCSVFields(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseBoolArg accepts "yes", "true", "1", "on" as true and their
// negations. Case-insensitive. Matches systemd's parse_boolean.
func parseBoolArg(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "yes", "true", "1", "on":
		return true, nil
	case "no", "false", "0", "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean %q", s)
}

// facilityNames maps syslog facility names (RFC 5424) to numeric
// codes. Kept as a slice so lookup logic can iterate case-insensitively
// without a second map allocation.
var facilityNames = map[string]int{
	"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4,
	"syslog": 5, "lpr": 6, "news": 7, "uucp": 8, "cron": 9,
	"authpriv": 10, "ftp": 11, "ntp": 12, "security": 13, "console": 14,
	"solaris-cron": 15,
	"local0":       16, "local1": 17, "local2": 18, "local3": 19,
	"local4": 20, "local5": 21, "local6": 22, "local7": 23,
}

// errFacilityHelp is parseFacilityList's answer to "help".
var errFacilityHelp = errors.New("help")

// printFacilities is --facility=help: journalctl's list of facility
// names, one per line, with the numbers that have none (12..15) as
// numbers, after a heading unless quiet.
func printFacilities(out io.Writer, quiet bool) {
	if !quiet {
		fmt.Fprintln(out, "Available facilities:")
	}
	names := make([]string, 24)
	for name, n := range facilityNames {
		switch name {
		case "ntp", "security", "console", "solaris-cron":
			continue // not systemd's names
		}
		names[n] = name
	}
	for i, name := range names {
		if name == "" {
			name = strconv.Itoa(i)
		}
		fmt.Fprintln(out, name)
	}
}

// parseFacilityList accepts a comma-separated list of syslog facility
// names or 0..23 numeric codes and returns the resolved numeric set.
// Unknown names return an error identifying the offender. "help" in
// the list is reported as help, which lists the names instead.
func parseFacilityList(s string) ([]int, error) {
	var out []int
	for _, tok := range strings.Split(s, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if tok == "help" {
			return nil, errFacilityHelp
		}
		if n, err := strconv.Atoi(tok); err == nil {
			if n < 0 || n > 23 {
				return nil, fmt.Errorf("facility %d out of range 0..23", n)
			}
			out = append(out, n)
			continue
		}
		n, ok := facilityNames[strings.ToLower(tok)]
		if !ok {
			return nil, fmt.Errorf("unknown facility %q", tok)
		}
		out = append(out, n)
	}
	return out, nil
}

// parseSizeArg accepts systemd-style byte sizes: bare integers are
// bytes, "K"/"M"/"G"/"T" suffixes use base-1024. Case-insensitive
// suffix. Matches sd_parse_size for the common cases (skips the
// "1234M56K" mixed form which admins rarely use in practice).
func parseSizeArg(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty size")
	}
	// Strip optional trailing "B"/"b" first (bytes marker).
	if strings.HasSuffix(s, "B") || strings.HasSuffix(s, "b") {
		s = s[:len(s)-1]
	}
	// Strip optional "i" (KiB/MiB style) that may sit between the
	// unit letter and the "B" we just removed.
	if strings.HasSuffix(s, "i") || strings.HasSuffix(s, "I") {
		s = s[:len(s)-1]
	}
	if s == "" {
		return 0, errors.New("empty size")
	}
	mult := int64(1)
	last := s[len(s)-1]
	switch last {
	case 'K', 'k':
		mult = 1024
		s = s[:len(s)-1]
	case 'M', 'm':
		mult = 1024 * 1024
		s = s[:len(s)-1]
	case 'G', 'g':
		mult = 1024 * 1024 * 1024
		s = s[:len(s)-1]
	case 'T', 't':
		mult = 1024 * 1024 * 1024 * 1024
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad size %q: %w", s, err)
	}
	if n < 0 {
		return 0, fmt.Errorf("size must be non-negative, got %d", n)
	}
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("size %q is too large", s)
	}
	return n * mult, nil
}

// parseDurationArg accepts systemd-style time spans: `5s`, `30m`,
// `2h`, `3d`, `4w`, `6M` (30-day month approx), `1y` (365-day year).
// Also accepts Go-native forms (`1h30m`) via time.ParseDuration
// fallback.
func parseDurationArg(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty duration")
	}
	// Try Go-native first — covers `1h30m`, `250ms`, etc.
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return d, nil
	}
	// Systemd tokens: <number><unit>.
	unit := s[len(s)-1]
	body := s[:len(s)-1]
	n, err := strconv.ParseInt(body, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad duration %q", s)
	}
	if n < 0 {
		return 0, fmt.Errorf("duration must be non-negative, got %d", n)
	}
	var mult time.Duration
	switch unit {
	case 's':
		mult = time.Second
	case 'm':
		mult = time.Minute
	case 'h':
		mult = time.Hour
	case 'd':
		mult = 24 * time.Hour
	case 'w':
		mult = 7 * 24 * time.Hour
	case 'M':
		mult = 30 * 24 * time.Hour
	case 'y':
		mult = 365 * 24 * time.Hour
	default:
		return 0, fmt.Errorf("bad duration unit %q (want s/m/h/d/w/M/y)", string(unit))
	}
	if n > int64(math.MaxInt64/mult) {
		return 0, fmt.Errorf("duration %q is too large", s)
	}
	return time.Duration(n) * mult, nil
}

// parsePriorityArg accepts both numeric (0..7) and symbolic priority
// names (emerg, alert, crit, err, warning, notice, info, debug — plus
// systemd short aliases). Numeric parse is tried first so "3" beats
// having "3" as a symbolic name.
func parsePriorityArg(s string) (journal.Priority, error) {
	if n, err := strconv.Atoi(s); err == nil {
		if n < 0 || n > 7 {
			return 0, fmt.Errorf("priority %d out of range 0..7", n)
		}
		return journal.Priority(n), nil
	}
	return journal.ParsePriorityName(s)
}

// parsePriorityRange reads -p: a priority, which keeps it and every
// more urgent one, or journalctl's range FROM..TO, which keeps the
// priorities between the two, whichever order they are given in.
func parsePriorityRange(s string) (from, to journal.Priority, err error) {
	a, b, isRange := strings.Cut(s, "..")
	if !isRange {
		to, err = parsePriorityArg(s)
		return 0, to, err
	}
	if from, err = parsePriorityArg(a); err != nil {
		return 0, 0, fmt.Errorf("priority range %q: %w", s, err)
	}
	if to, err = parsePriorityArg(b); err != nil {
		return 0, 0, fmt.Errorf("priority range %q: %w", s, err)
	}
	if from > to {
		from, to = to, from
	}
	return from, to, nil
}

// formatCursor encodes an event's position as `s=<ts_nsec>;b=<boot_id>`.
// The ts is the wall-clock nanosecond, boot_id the 32-hex machine boot
// identifier. Cursor tokens are stable across process restarts as long
// as the boot didn't change; when boot_id differs, resume returns an
// error so callers know their position is meaningless in the new boot.
//
// Kept string-based (not opaque bytes) for the same reason as systemd:
// operators paste cursors into shell scripts, config files, and issue
// trackers — text round-trips cleanly, binary doesn't.
func formatCursor(r entryRef) string {
	return fmt.Sprintf("s=%d;b=%s", r.ts, r.boot)
}

// parseCursor decodes a cursor produced by formatCursor. Returns
// (ts_nsec, boot_id, error). Both fields must be present; missing
// `s=` or `b=` is a hard error rather than silently applying defaults
// so a truncated cursor from a broken pipe surfaces loudly rather
// than replaying from t=0.
func parseCursor(s string) (int64, string, error) {
	var ts int64
	var bootID string
	haveTs, haveBoot := false, false
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, "s=") {
			v, err := strconv.ParseInt(part[2:], 10, 64)
			if err != nil {
				return 0, "", fmt.Errorf("cursor: bad seq %q: %w", part[2:], err)
			}
			ts = v
			haveTs = true
		} else if strings.HasPrefix(part, "b=") {
			bootID = part[2:]
			haveBoot = true
		} else {
			return 0, "", fmt.Errorf("cursor: unknown component %q", part)
		}
	}
	if !haveTs || !haveBoot {
		return 0, "", errors.New("cursor: both s= and b= are required")
	}
	return ts, bootID, nil
}

// parseTimeArg reads a --since/--until timestamp, in the forms of
// systemd.time(7) that systemd's parse_timestamp() takes (see
// pkg/sdtime). now is read once per command line, so --since and
// --until relative to it measure from the same instant.
func parseTimeArg(s string, now time.Time) (time.Time, error) {
	return sdtime.Parse(strings.TrimSpace(s), now)
}

// parseFormat validates a -o value against validFormats. Returns the
// canonical outputFormat on match, or an error with the enumeration on
// mismatch so users see exactly what's supported.
func parseFormat(v string) (outputFormat, error) {
	for _, f := range validFormats {
		if string(f) == v {
			return f, nil
		}
	}
	names := make([]string, len(validFormats))
	for i, f := range validFormats {
		names[i] = string(f)
	}
	return "", fmt.Errorf("invalid --output %q (valid: %s)", v, strings.Join(names, ", "))
}

// resolveSocketPath mirrors slinitctl's resolution order: explicit
// --socket-path wins; --system forces the system socket; --user forces
// $XDG_RUNTIME_DIR/slinitctl (or $HOME/.slinitctl); the default falls
// back to system when run as root, user otherwise.
func resolveSocketPath(opts options) string {
	if opts.socketPath != "" {
		return opts.socketPath
	}
	if opts.systemMode {
		return defaultSystemSocket
	}
	if !opts.userMode && os.Getuid() == 0 {
		return defaultSystemSocket
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return xdg + "/slinitctl"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return defaultUserSocket
	}
	return home + "/" + defaultUserSocket
}

// runQuery dispatches to one of three paths based on opts:
//
//	--file=PATH   → runFromFile: parse a JSONL file, filter in-process
//	                (works offline / on rotated journals / in containers
//	                with no control socket)
//	--follow      → runFollow: subscribe to live events via CmdJournalSubscribe
//	default       → runOneShot: single CmdJournalQuery round-trip
//
// The file path never dials a socket, so --file + --follow is rejected
// (inotify-based file follow arrives with Phase 3 / 2h cursor work).
func runQuery(opts options) error {
	if opts.machineTarget != "" {
		// -M CONTAINER routes the query into the container's own
		// journal via pkg/machine's file registry. slinit does not
		// ship a D-Bus machined equivalent — the registry is
		// /run/slinit/machines/<name> files that slinit-nspawn
		// (or `slinit-machinectl register`) writes. Resolution:
		//   registry file → container PID → container rootfs
		//   → /proc/PID/root/run/slinit/events.sock (host-visible)
		// If the container has --file, --directory, --root or
		// --image set, the operator's explicit source wins — -M is
		// silently downgraded to a WARN so the query still runs.
		if opts.sourceFile != "" || opts.directory != "" || opts.root != "" || opts.image != "" {
			if !opts.quiet {
				fmt.Fprintf(os.Stderr,
					"slinit-journalctl: -M %q ignored — explicit source (--file/--directory/--root/--image) takes precedence\n",
					opts.machineTarget)
			}
		} else {
			m, err := lookupMachine(opts.machineTarget)
			if err != nil {
				return err
			}
			if opts.verify {
				return runVerifyMachine(opts, m)
			}
			// Prefer control-socket dial: the container's slinit
			// itself binds /run/slinit.socket during PID-1 setup, so
			// this works even when the optional slinit-journald
			// daemon isn't running inside the container. Fall back
			// to persistent journal directory iteration only when
			// the control socket is unreachable.
			//
			// Always use /proc/PID/root for runtime paths — the
			// container's /run is a private tmpfs mounted inside
			// its namespace and does NOT reflect back to the bind-
			// mount source recorded in m.Root. m.Root is only
			// meaningful for on-disk files (journal dir under
			// /var/log/, which lives in the rootfs proper).
			//
			// Both are resolved inside the container: at their host
			// paths its symlinks resolve on the host, and a
			// /run/slinit.socket -> /run/slinit.socket showed the
			// host's journal as the container's.
			// Neither root is used when it is this host's: the
			// socket and the journal there are the host's own.
			own := *m
			if isThisRoot(own.Root) {
				own.Root = ""
			}
			hostProc := isThisRoot(fmt.Sprintf("/proc/%d/root/", m.PID))
			if hostProc && own.Root == "" {
				return fmt.Errorf("-M %s: its root is this host's", opts.machineTarget)
			}
			sockPath := fmt.Sprintf("/proc/%d/root%s", m.PID, machine.ControlSockPath)
			var p string
			sockErr := errors.New("its process's root is this host's")
			if !hostProc {
				p, sockErr = m.ControlSocketPath()
			}
			if sockErr == nil {
				opts.socketPath = p
			} else {
				// No live socket → walk the persistent journal
				// directory instead. Falls out through --directory
				// path, which already handles rotated JSONL + FSS.
				files, listErr := own.ListJournalFiles()
				if listErr != nil {
					return fmt.Errorf("-M %s: no live socket at %s and journal listing failed: %w", opts.machineTarget, sockPath, listErr)
				}
				if len(files) == 0 {
					return fmt.Errorf("-M %s: no live socket at %s and no persistent journal files under container rootfs", opts.machineTarget, sockPath)
				}
				// Point --directory at the first journal dir we found
				// so runFromDirectory picks up every rotated file. It is
				// a /proc/self/fd link; the trailing slash makes the
				// walk enter it rather than stop at the link.
				opts.directory = filepath.Dir(files[0]) + "/"
				opts.foreignDir = true
			}
			// The socket and directories were reached through
			// /proc/PID/root. Had the container exited and its PID
			// been reused after lookupMachine, they would be another
			// process's; check that it is still the same process,
			// now that the descriptors are held.
			if err := checkMachine(m); err != nil {
				return err
			}
		}
	}
	if opts.latestInvocation {
		// -I resolves at run time: find the latest invocation ID
		// recorded for the requested unit, then continue query with
		// opts.invocation set. Requires -u UNIT (matches systemd).
		if len(opts.units) == 0 && len(opts.userUnitFilters) == 0 {
			return errors.New("-I requires -u UNIT")
		}
		if opts.invocation != "" {
			return errors.New("-I and --invocation are mutually exclusive")
		}
		id, err := resolveLatestInvocation(opts)
		if err != nil {
			return err
		}
		if id == "" {
			if !opts.quiet {
				fmt.Fprintln(os.Stderr, "slinit-journalctl: -I: no recorded invocations for this unit")
			}
			return nil
		}
		opts.invocation = id
	}
	if id, off, ok := parseIDSpec(opts.invocation); ok && (id == "" || off != 0) && !opts.latestInvocation && !opts.listInvocations {
		id, err := resolveInvocation(opts, id, off)
		if err != nil {
			return err
		}
		opts.invocation = id
	}
	if opts.merge && !opts.quiet {
		// Merge is a no-op on a single-source setup; harmless. Only
		// worth mentioning if the operator combined it with something
		// hinting they expected multi-source behavior.
		if opts.directory == "" && opts.root == "" && opts.sourceFile == "" && !opts.quiet {
			// Silent by default — noise only appears when the user
			// might reasonably wonder. Currently that's always.
		}
	}

	// Introspection + maintenance short-circuits. None of them stream
	// events; they operate on the daemon (--sync/--rotate) or directly
	// on the filesystem (--vacuum-*, --disk-usage, --fields).

	if opts.fieldsList {
		return runFieldsList(opts, os.Stdout)
	}
	if opts.diskUsage {
		return runDiskUsage(opts, os.Stdout)
	}
	if opts.sync {
		return runSync(opts)
	}
	if opts.rotate {
		if opts.vacuumSet {
			return runRotateAndVacuum(opts)
		}
		return runRotate(opts)
	}
	if opts.vacuumSet {
		return runVacuum(opts)
	}
	if opts.flush {
		return runFlush(opts)
	}
	if opts.relinquishVar || opts.smartRelinquishVar {
		return runRelinquishVar(opts)
	}
	if opts.listNamespaces {
		return runListNamespaces(os.Stdout)
	}
	if opts.image != "" {
		return runFromImage(opts)
	}

	// Group C — FSS key management. --setup-keys is a one-shot;
	// --verify-key feeds into the --verify path (runVerify).
	if opts.setupKeys {
		return runSetupKeys(opts, os.Stdout)
	}

	// Group D — catalog. --dump/--update/--list are short-circuits;
	// --catalog augments rendered output (handled in the render layer).
	if opts.dumpCatalog {
		return runDumpCatalog(opts, os.Stdout)
	}
	if opts.updateCatalog {
		return runUpdateCatalog(opts, os.Stdout)
	}
	if opts.listCatalog {
		return runListCatalog(opts, os.Stdout)
	}

	// Group E — invocation list is a short-circuit (project + dedupe).
	if opts.listInvocations {
		return runListInvocationsShortCircuit(opts)
	}

	// --verify checks files. Without one it went on to print the whole
	// journal and exit 0, which a script took for a pass.
	if opts.verify && opts.sourceFile == "" {
		if opts.directory == "" {
			if opts.namespace != "" {
				return errors.New("--verify of a namespace requires --file PATH or --directory DIR")
			}
			if opts.userMode && !opts.systemMode {
				return errors.New("--verify: a user's slinit keeps no journal files; name some with --file PATH or --directory DIR")
			}
			return runVerifySystem(opts, listBootsJournalDirs)
		}
		return runVerifyDir(opts)
	}

	if opts.sourceFile != "" {
		if opts.follow {
			return errors.New("--file and --follow are mutually exclusive (file-follow lands with Phase 3)")
		}
		if opts.headerDump {
			return runHeaderDumps(opts.fileList(), opts, os.Stdout)
		}
		if opts.fieldName != "" {
			return runFieldValues(opts, os.Stdout)
		}
		if opts.noLines {
			return nil
		}
		return runFromFile(opts)
	}

	// --directory: iterate every *.jsonl / *.jsonl.gz / binary journal
	// in DIR (recursively). Each file gets rendered in filesystem
	// order — deterministic enough for grep pipelines without a
	// separate sort pass.
	if opts.directory != "" {
		if opts.follow {
			return errors.New("--directory and --follow are mutually exclusive")
		}
		if opts.headerDump {
			files, err := directoryFiles(opts)
			if err != nil {
				return err
			}
			return runHeaderDumps(files, opts, os.Stdout)
		}
		if opts.fieldName != "" {
			return runFieldValues(opts, os.Stdout)
		}
		if opts.noLines {
			return nil
		}
		return runFromDirectory(opts)
	}

	if opts.fieldName != "" {
		return runFieldValues(opts, os.Stdout)
	}

	sockPath := resolveSocketPath(opts)
	conn, err := dialControl(opts, sockPath)
	if err != nil {
		return err
	}
	defer conn.Close()

	if opts.listBoots {
		return runListBoots(conn, opts)
	}
	if opts.headerDump {
		return runHeaderDumpLive(conn, os.Stdout)
	}
	if opts.bootSet {
		if err := resolveLiveBoot(conn, &opts); err != nil {
			return err
		}
		// Cross-boot: delegate to runFromDirectory. The buildRequest
		// filter (via ToFilter) picks up opts.bootID so only the
		// target boot's events surface even if the file has more.
		if opts.directory != "" {
			if opts.follow {
				return errors.New("-b <past-boot> and --follow are mutually exclusive (past boots don't emit new events)")
			}
			if opts.noLines {
				return nil
			}
			return runFromDirectory(opts)
		}
	}
	if opts.follow {
		return runFollow(conn, opts)
	}
	if opts.noLines {
		return nil
	}
	return runOneShot(conn, opts)
}

// knownFields are the field names every entry can have, and the ones
// slinit itself sets; --fields lists them whatever the journal holds.
var knownFields = []string{
	"MESSAGE", "PRIORITY", "SYSLOG_IDENTIFIER", "TRANSPORT",
	"UNIT", "TS_NSEC", "MTS_NSEC",
	"_PID", "_UID", "_GID", "_COMM", "_EXE", "_CMDLINE",
	"_HOSTNAME", "_BOOT_ID", "_MACHINE_ID", "_TRANSPORT", "_SLINIT_UNIT", "_SLINIT_USER_UNIT", "_NAMESPACE",
	// Slinit-native metadata a service can inject via
	// pkg/service/journal_emit.go.
	"SLINIT_EVENT", "SLINIT_SERVICE_STATE", "SLINIT_TARGET_PID",
}

// runFieldsList prints knownFields and then, sorted, the other names the
// selected entries use, as journalctl --fields finds them in the journal.
// A live journal that cannot be read leaves the known ones, which is all
// the option printed before 4.22.0, when it read nothing.
func runFieldsList(opts options, out io.Writer) error {
	known := map[string]bool{}
	for _, f := range knownFields {
		known[f] = true
	}
	found := map[string]bool{}
	err := eachSelected(opts, func(e *journal.Event) {
		e.EachExportField(func(name, value string) {
			if value != "" && !known[name] {
				found[name] = true
			}
		})
	})
	if err != nil {
		if opts.sourceFile != "" || opts.directory != "" {
			return err
		}
		if !opts.quiet {
			fmt.Fprintf(os.Stderr, "slinit-journalctl: --fields: %v; showing only the names every journal can have\n", err)
		}
		found = nil
	}
	for _, f := range knownFields {
		fmt.Fprintln(out, f)
	}
	for _, f := range slices.Sorted(maps.Keys(found)) {
		fmt.Fprintln(out, f)
	}
	return nil
}

// runFieldValues is -F: the distinct values the selected entries have
// for opts.fieldName, sorted, one a line. The names are -o verbose's and
// -o export's, then the entry's own fields.
func runFieldValues(opts options, out io.Writer) error {
	seen := map[string]bool{}
	err := eachSelected(opts, func(e *journal.Event) {
		if v := extractField(e, opts.fieldName); v != "" {
			seen[v] = true
		}
	})
	if err != nil {
		return err
	}
	for _, v := range slices.Sorted(maps.Keys(seen)) {
		fmt.Fprintln(out, v)
	}
	return nil
}

// extractField reads a single named field off an Event using the same
// field names the renderers emit. Underscore-prefixed keys map to
// trusted metadata; upper-case bare names map to core fields; anything
// else falls through to the freeform Fields map so SLINIT_* and
// operator-injected keys work uniformly.
func extractField(e *journal.Event, name string) string {
	switch name {
	case "MESSAGE":
		return e.Msg
	case "PRIORITY":
		return e.Prio.String()
	case "SYSLOG_IDENTIFIER":
		return e.SyslogIdentifier
	case "TRANSPORT", "_TRANSPORT":
		return string(e.Transport)
	case "UNIT", "_SLINIT_UNIT":
		return e.Unit
	case "_SLINIT_USER_UNIT":
		return e.UserUnit
	case "TS_NSEC":
		return strconv.FormatInt(e.Ts, 10)
	case "MTS_NSEC":
		return strconv.FormatInt(e.Mts, 10)
	case "_PID":
		if e.Pid == 0 {
			return ""
		}
		return strconv.Itoa(e.Pid)
	case "_UID":
		if e.UIDNum() < 0 {
			return ""
		}
		return strconv.Itoa(e.Uid)
	case "_GID":
		if e.GIDNum() < 0 {
			return ""
		}
		return strconv.Itoa(e.Gid)
	case "_COMM":
		return e.Comm
	case "_EXE":
		return e.Exe
	case "_CMDLINE":
		return e.Cmdline
	case "_HOSTNAME":
		return e.Hostname
	case "_BOOT_ID":
		return e.BootID
	case "_MACHINE_ID":
		return e.MachineID
	case "_NAMESPACE":
		return e.Namespace
	}
	if e.Fields != nil {
		return e.Fields[name]
	}
	return ""
}

// loadFileEvents is a helper that funnels --file loading through the
// same filter path used by runFromFile/runFromBinaryFile, returning
// the filtered event slice for callers that want to project or count
// rather than render.
func loadFileEvents(opts options) ([]*journal.Event, error) {
	all, err := readJournalFile(opts.sourceFile)
	filter := fileFilter(opts)
	if cerr := filter.CompileGrep(); cerr != nil {
		return nil, fmt.Errorf("--grep: %w", cerr)
	}
	if cerr := filter.CompileMatches(); cerr != nil {
		return nil, cerr
	}
	if cerr := filter.CompileUnits(); cerr != nil {
		return nil, cerr
	}
	if cerr := filter.CompileIdentifiers(); cerr != nil {
		return nil, cerr
	}
	var events []*journal.Event
	for _, e := range all {
		if filter.Match(e) {
			events = append(events, e)
		}
	}
	return events, err
}

// readJournalFile returns every entry of one journal file, binary or
// JSONL (.gz decompressed), in the order it was written.
func readJournalFile(path string) ([]*journal.Event, error) {
	var events []*journal.Event
	err := iterJournalFile(path, func(e *journal.Event) bool {
		events = append(events, e)
		return true
	})
	return events, err
}

// iterJournalFile calls fn with each entry of one journal file, binary
// or JSONL (.gz decompressed), in the order it was written, until fn
// returns false. Nothing is kept: the caller decides what to hold.
func iterJournalFile(path string, fn func(*journal.Event) bool) error {
	jf := &journalFile{path: path}
	jf.open(false)
	defer jf.close()
	return jf.each(nil, nil, true, func(r entryRef) bool { return fn(r.e) })
}

// runHeaderDump prints metadata about a --file source: for a binary
// journal, the SLJRNL01 header fields; for JSONL, first/last event
// stats. Matches systemd's `journalctl --header` which shows one
// header block per journal file it touches.
func runHeaderDump(opts options, out io.Writer) error {
	if isBinaryJournal(opts.sourceFile) {
		r, err := journalbin.OpenReader(opts.sourceFile)
		if err != nil {
			return err
		}
		defer r.Close()
		hdr := r.Header()
		fmt.Fprintf(out, "File: %s\n", opts.sourceFile)
		fmt.Fprintf(out, "  Magic: %s\n", string(hdr.Magic[:]))
		fmt.Fprintf(out, "  Compat flags: 0x%08x  Incompat flags: 0x%08x\n", hdr.CompatFlags, hdr.IncompatFlags)
		fmt.Fprintf(out, "  Boot ID: %x\n", hdr.BootID)
		fmt.Fprintf(out, "  Machine ID: %x\n", hdr.MachineID)
		fmt.Fprintf(out, "  Seqnum range: %d..%d\n", hdr.HeadEntrySeqnum, hdr.TailEntrySeqnum)
		fmt.Fprintf(out, "  Realtime range: %s..%s\n",
			time.Unix(0, int64(hdr.HeadEntryRealtime)*1000).Format(time.RFC3339),
			time.Unix(0, int64(hdr.TailEntryRealtime)*1000).Format(time.RFC3339))
		fmt.Fprintf(out, "  Objects: %d\n", hdr.NObjects)
		fmt.Fprintf(out, "  Entries: %d\n", hdr.NEntries)
		return nil
	}
	// JSONL: stat + count.
	fi, err := os.Stat(opts.sourceFile)
	if err != nil {
		return err
	}
	events, err := loadFileEvents(opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "File: %s (JSONL, %d bytes)\n", opts.sourceFile, fi.Size())
	fmt.Fprintf(out, "  Entries: %d\n", len(events))
	if len(events) > 0 {
		fmt.Fprintf(out, "  Realtime range: %s..%s\n",
			time.Unix(0, events[0].Ts).Format(time.RFC3339),
			time.Unix(0, events[len(events)-1].Ts).Format(time.RFC3339))
		fmt.Fprintf(out, "  Boot IDs seen: %s\n", strings.Join(distinctBootIDs(events), ", "))
	}
	return nil
}

// runHeaderDumps is --header for journal files: one block per file.
func runHeaderDumps(files []string, opts options, out io.Writer) error {
	for i, f := range files {
		if i > 0 {
			fmt.Fprintln(out)
		}
		one := opts
		one.sourceFile = f
		if err := runHeaderDump(one, out); err != nil {
			if len(files) == 1 {
				return fmt.Errorf("%s: %w", f, err)
			}
			fmt.Fprintf(os.Stderr, "slinit-journalctl: %s: %v\n", f, err)
		}
	}
	return nil
}

// runHeaderDumpLive prints a summary of the running daemon's in-process
// ring buffer, since there's no on-disk file to describe. Systemd's
// --header without --file inspects /var/log/journal; slinit's live
// equivalent is the memory buffer.
func runHeaderDumpLive(conn net.Conn, out io.Writer) error {
	payload, _ := json.Marshal(control.JournalQueryRequest{})
	if err := control.WritePacket(conn, control.CmdJournalQuery, payload); err != nil {
		return err
	}
	events, err := collectStream(conn)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Source: in-process ring buffer via control socket")
	fmt.Fprintf(out, "  Entries: %d\n", len(events))
	if len(events) > 0 {
		fmt.Fprintf(out, "  Realtime range: %s..%s\n",
			time.Unix(0, events[0].Ts).Format(time.RFC3339),
			time.Unix(0, events[len(events)-1].Ts).Format(time.RFC3339))
		fmt.Fprintf(out, "  Boot IDs seen: %s\n", strings.Join(distinctBootIDs(events), ", "))
	}
	return nil
}

// distinctBootIDs collects and stably sorts the unique boot IDs seen
// in the event slice.
func distinctBootIDs(events []*journal.Event) []string {
	seen := make(map[string]struct{})
	for _, e := range events {
		if e.BootID != "" {
			seen[e.BootID] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1] > out[j]; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

// runDiskUsage prints total bytes consumed by on-disk journals under
// the configured journal directory. Matches systemd's --disk-usage
// which sums /var/log/journal recursively.
func runDiskUsage(opts options, out io.Writer) error {
	dir := journalDir(opts)
	var total int64
	var count int
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			// Missing dir is fine (fresh install, nothing rotated yet).
			return nil
		}
		if info.IsDir() {
			return nil
		}
		total += info.Size()
		count++
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Journal path %s: %d file(s), %s total\n", dir, count, formatBytes(total))
	return nil
}

// runFromDirectory queries the journal files of opts.directory as one
// journal: see runFromFiles.
func runFromDirectory(opts options) error {
	set, err := directorySet(opts)
	if err != nil || len(set.files) == 0 {
		return err
	}
	defer set.Close()
	return runFromSet(set, opts, os.Stdout)
}

// directorySet opens what directoryFiles lists.
func directorySet(opts options) (*fileSet, error) {
	set, err := openFileSet(func() ([]string, error) { return directoryFiles(opts) }, opts.foreignDir, opts.quiet)
	if err == nil && len(set.files) == 0 && !opts.quiet {
		fmt.Fprintf(os.Stderr, "slinit-journalctl: no journal files under %s\n", directoryOf(opts))
	}
	return set, err
}

func directoryOf(opts options) string {
	if opts.root != "" {
		return filepath.Join(opts.root, opts.directory)
	}
	return opts.directory
}

// directoryFiles walks opts.directory (honoring --root prefix if set)
// collecting every plausible journal file.
func directoryFiles(opts options) ([]string, error) {
	files, err := journalFilesUnder(directoryOf(opts))
	if err != nil {
		return nil, err
	}
	if opts.foreignDir {
		regular := files[:0]
		for _, f := range files {
			if st, err := os.Lstat(f); err == nil && st.Mode().IsRegular() {
				regular = append(regular, f)
			}
		}
		files = regular
	}
	return files, nil
}

// runFromSet queries journal files (--file, --directory, --image) as
// one journal. Entries are ordered the way journalbin.MultiReader
// orders a directory: boots in the order they first appear, files taken
// in name order and each in write order, and within a boot by monotonic
// time. The selections apply once, across all files: -b (any spec,
// counted over the boots these files hold), the filters, the cursor, -n
// and -r; --list-boots lists the files' boots. Each file used to be
// queried on its own, so -n 3 printed three entries per file, -r
// reversed each file, -b -1 printed every boot, --list-boots printed
// entries and a cursor was ignored.
//
// The files are streamed, and only where the matching entries are is
// held: with -n, only the last N of each boot. A first pass, which holds
// nothing, lists the boots when -b, --list-boots or a cursor needs them.
// Reading every entry first took 353 MB of memory for -n 3 over a 190 MB
// journal, and would have taken some 7.5 GB at the default 4 GiB
// journal size.
func runFromSet(set *fileSet, opts options, out io.Writer) error {
	if opts.listBoots {
		byID := map[string]*bootRange{}
		if err := set.boots(byID); err != nil {
			return err
		}
		return printBoots(out, sortedBoots(byID), opts)
	}
	refs, err := selectFromSet(set, opts)
	if err != nil {
		return err
	}
	return renderResult(out, opts, refs)
}

// runFromFiles is runFromSet over the files named.
func runFromFiles(files []string, opts options, out io.Writer) error {
	set, err := openFileSet(func() ([]string, error) { return files, nil }, false, opts.quiet)
	if err != nil {
		return err
	}
	defer set.Close()
	return runFromSet(set, opts, out)
}

// boots folds the files' entries into byID.
func (s *fileSet) boots(byID map[string]*bootRange) error {
	return s.each(nil, func(_ string, r entryRef) bool {
		addToBoot(byID, r.boot, r.mts, r.ts)
		return false
	}, nil, false, nil)
}

// selectFromSet is runFromSet's selection: the entries of the files that
// the options ask for, in journal order, before -r.
func selectFromSet(set *fileSet, opts options) ([]entryRef, error) {
	// skip, when set, names the files a pass can leave unread.
	var skip map[string]bool
	byID := map[string]*bootRange{}
	token, mode, err := resolveCursorInput(opts)
	if err != nil {
		return nil, err
	}
	var cursorTs int64
	var cursorBoot string
	if token != "" {
		if cursorTs, cursorBoot, err = parseCursor(token); err != nil {
			return nil, err
		}
	}
	// skipSeq is the entry a --cursor-file run ended on: the first at
	// the cursor's time in its boot (see cursorMode).
	skipSeq := -1
	// bootFiles is which files hold entries of which boot.
	bootFiles := map[string]map[string]bool{}
	// at is the cursor's entry, when the files still hold it. The
	// entries past it are those later by the monotonic clock: the wall
	// clock can be set back during a boot, and what was logged until it
	// had caught up with the cursor was left out.
	var at *entryRef
	cursorUsec := cursorTs - cursorTs%1000 // what a binary file keeps of it
	// A boot named by its ID alone needs no list of them.
	if (opts.bootSet || opts.bootID != "") && bootIDForFilter(opts.bootID) == "" || token != "" {
		seq := 0
		err := set.each(nil, func(file string, r entryRef) bool {
			addToBoot(byID, r.boot, r.mts, r.ts)
			if bootFiles[r.boot] == nil {
				bootFiles[r.boot] = map[string]bool{}
			}
			bootFiles[r.boot][file] = true
			if token != "" && r.boot == cursorBoot && (r.ts == cursorTs || r.bin != nil && r.ts == cursorUsec) &&
				(at == nil || earlier(r.mts, r.ts, at.mts, at.ts)) {
				at = &r
				if mode == cursorResume {
					skipSeq = seq
				}
			}
			seq++
			return false
		}, nil, false, nil)
		if err != nil {
			return nil, err
		}
	}
	if opts.bootSet || opts.bootID != "" {
		id, err := bootFromSpec(opts.bootID, sortedBoots(byID))
		if err != nil {
			return nil, err
		}
		opts.bootID = id
		// One boot is wanted and the pass above saw which files it is
		// in: the pass below reads only those. Every file used to be
		// read twice whichever boot was asked for, so -b -2 took as
		// long as the whole journal is large. Not with a cursor, whose
		// entry is found by its place among all the entries.
		if token == "" && len(bootFiles) > 0 {
			skip = map[string]bool{}
			for _, f := range set.files {
				skip[f.path] = !bootFiles[id][f.path]
			}
		}
	}
	if token != "" {
		if _, ok := byID[cursorBoot]; !ok {
			return nil, fmt.Errorf("cursor: boot %s is not in the journal files", cursorBoot)
		}
	}

	filter := fileFilter(opts)
	if err := filter.CompileGrep(); err != nil {
		return nil, fmt.Errorf("--grep: %w", err)
	}
	if err := filter.CompileMatches(); err != nil {
		return nil, err
	}
	if err := filter.CompileUnits(); err != nil {
		return nil, err
	}
	if err := filter.CompileIdentifiers(); err != nil {
		return nil, err
	}
	tails := map[string]*entryTail{}
	var kept []seqEntry
	seq := -1
	// pastCursor judges an entry of the cursor's boot.
	pastCursor := func(r entryRef) bool {
		switch {
		case at != nil && at.mts > 0 && r.mts > 0 && at.mts/1000 != r.mts/1000:
			return r.mts > at.mts
		case r.bin != nil && r.ts == cursorUsec && cursorUsec != cursorTs:
			// The cursor is from the ring, which keeps nanoseconds:
			// its entry, or one the ring had before or after it.
			return mode == cursorInclusive
		default:
			return r.ts > cursorTs || r.ts == cursorTs && mode != cursorAfter
		}
	}
	// pick judges an entry by its times and boot, which a binary file
	// gives without reading its fields.
	pick := func(_ string, r entryRef) bool {
		seq++
		addToBoot(byID, r.boot, r.mts, r.ts)
		if token != "" {
			// Past the cursor: a later boot, or later in its boot.
			if r.boot != cursorBoot {
				if bootRank(byID, r.boot) < byID[cursorBoot].rank {
					return false
				}
			} else if seq == skipSeq || !pastCursor(r) {
				return false
			}
		}
		if filter.Since > 0 && r.ts < filter.Since || filter.Until > 0 && r.ts > filter.Until {
			return false
		}
		if filter.BootID != "" && r.boot != filter.BootID {
			return false
		}
		return opts.exceptBoot == "" || r.boot != opts.exceptBoot
	}
	whole := opts.limit <= 0
	visiting := whole && opts.visit != nil
	needEntry := visiting || !filter.TimesAndBootOnly()
	var look *journalbin.Look
	if !filter.TimesAndBootOnly() {
		look = &journalbin.Look{Fields: filter.FieldsUsed(), Match: filter.Match}
	}
	err = set.each(skip, pick, look, needEntry, func(r entryRef) {
		if r.e != nil && !filter.Match(r.e) {
			return
		}
		if visiting {
			opts.visit(r.e)
			return
		}
		if r.bin != nil {
			r.e = nil // read again when it is printed
		}
		if whole {
			kept = append(kept, seqEntry{r, seq})
			return
		}
		// The last N of the whole journal are the last N of its
		// newest boots: N per boot is all that can be needed.
		t := tails[r.boot]
		if t == nil {
			t = &entryTail{}
			tails[r.boot] = t
		}
		t.add(seqEntry{r, seq}, opts.limit)
	})
	if err != nil {
		return nil, err
	}
	for _, t := range tails {
		t.cut(opts.limit)
		kept = append(kept, *t...)
	}
	sort.Slice(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if a.r.boot != b.r.boot {
			return bootRank(byID, a.r.boot) < bootRank(byID, b.r.boot)
		}
		return a.before(b)
	})
	if opts.limit > 0 && len(kept) > opts.limit {
		kept = kept[len(kept)-opts.limit:]
	}
	refs := make([]entryRef, len(kept))
	for i, k := range kept {
		refs[i] = k.r
	}
	return refs, nil
}

// seqEntry is an entry and its place in the order the files were read.
type seqEntry struct {
	r   entryRef
	seq int
}

// before orders two entries of one boot: by monotonic time, then in the
// order they were read.
func (a seqEntry) before(b seqEntry) bool {
	if earlier(a.r.mts, a.r.ts, b.r.mts, b.r.ts) {
		return true
	}
	if earlier(b.r.mts, b.r.ts, a.r.mts, a.r.ts) {
		return false
	}
	return a.seq < b.seq
}

// entryTail holds the latest entries of one boot. The entries come nearly in
// order, so it takes them as they come and sorts and cuts now and then.
type entryTail []seqEntry

// add takes e where the latest n are wanted.
func (t *entryTail) add(e seqEntry, n int) {
	*t = append(*t, e)
	if len(*t) >= 1024 && len(*t)/2 >= n {
		t.cut(n)
	}
}

// cut leaves the latest n.
func (t *entryTail) cut(n int) {
	s := *t
	slices.SortFunc(s, func(a, b seqEntry) int {
		switch {
		case a.before(b):
			return -1
		case b.before(a):
			return 1
		}
		return 0
	})
	if drop := len(s) - n; drop > 0 {
		copy(s, s[drop:])
		clear(s[n:])
		s = s[:n]
	}
	*t = s
}

// bootRank is the rank aggregateBoot gave id; entries without a boot
// ID come first.
func bootRank(byID map[string]*bootRange, id string) int {
	if r, ok := byID[id]; ok {
		return r.rank
	}
	return -1
}

// bootFromSpec resolves a -b spec against boots, oldest first: "" is the
// newest boot, and see specIndex for the rest. An ID alone is itself,
// in boots or not.
func bootFromSpec(spec string, boots []*bootRange) (string, error) {
	if spec == "" {
		spec = "0"
	}
	id, off, ok := parseIDSpec(spec)
	if !ok {
		return "", fmt.Errorf("-b %s: not a recognised spec (expected empty, all, an offset, or a 32-hex ID with an optional offset)", spec)
	}
	if id != "" && off == 0 {
		return id, nil
	}
	if len(boots) == 0 {
		return "", fmt.Errorf("-b %s: no boots recorded", spec)
	}
	ids := make([]string, len(boots))
	for i, b := range boots {
		ids[i] = b.id
	}
	i, ok := specIndex(ids, id, off)
	if !ok {
		if id != "" && !slices.Contains(ids, id) {
			return "", fmt.Errorf("-b %s: that boot is not in the journal", spec)
		}
		return "", fmt.Errorf("-b %s: only %d boots recorded; requested index out of range", spec, len(boots))
	}
	return ids[i], nil
}

// journalFilesUnder walks dir and returns every path with a .jsonl,
// .jsonl.gz, .slj or .journal suffix, in the order sortJournalFiles puts
// them, but no .jsonl.gz whose .jsonl is still there. Symlinks are followed by filepath.Walk
// default (Stat, not Lstat) which is what we want for admins who
// bind-mount rotated journals into place.
func journalFilesUnder(dir string) ([]string, error) {
	var files []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if errors.Is(err, os.ErrNotExist) && path != dir {
			return nil // rotated or vacuumed while the directory was read
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return journalFilesOf(files), nil
}

// journalFilesOf is those of files whose names say that they are journal
// files, in the order they were written.
func journalFilesOf(files []string) []string {
	files = slices.DeleteFunc(files, func(f string) bool {
		return !strings.HasSuffix(f, ".jsonl") && !strings.HasSuffix(f, ".jsonl.gz") &&
			!strings.HasSuffix(f, ".slj") && !strings.HasSuffix(f, ".journal")
	})
	names := make(map[string]bool, len(files))
	for _, f := range files {
		names[f] = true
	}
	files = slices.DeleteFunc(files, func(f string) bool { return decompressedTwin(f, names) })
	sortJournalFiles(files)
	return files
}

// defaultPidFile returns opts.pidFile if the operator set it,
// otherwise the daemon's write-side default. Kept in one place so a
// future move (e.g. XDG runtime dir for user-mode journald) has a
// single edit site.
func defaultPidFile(opts options) string {
	if opts.pidFile != "" {
		return opts.pidFile
	}
	return "/run/slinit-journald.pid"
}

// readDaemonPID reads and validates the PID file. Returns a helpful
// error when missing or malformed so the operator knows whether the
// daemon just isn't running or the file got corrupted.
func readDaemonPID(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("no daemon running (pid file %s not present)", path)
		}
		return 0, fmt.Errorf("read pid file %s: %w", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("pid file %s: bad contents %q", path, string(data))
	}
	// Sanity check that the PID actually exists.
	if err := syscall.Kill(pid, 0); err != nil {
		return 0, fmt.Errorf("pid %d in %s does not exist (stale pid file after crash?)", pid, path)
	}
	return pid, nil
}

// runSync sends SIGUSR1 to slinit-journald which fsyncs its current
// sink. If no daemon is running we walk the journal directory and
// fsync every JSONL/binary file directly — safe operation since
// nothing else writes to them concurrently in that scenario.
func runSync(opts options) error {
	pid, err := readDaemonPID(defaultPidFile(opts))
	if err != nil {
		// No daemon path — fsync files directly.
		return syncJournalDir(opts)
	}
	if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
		return fmt.Errorf("send SIGUSR1 to %d: %w", pid, err)
	}
	if !opts.quiet {
		fmt.Fprintf(os.Stdout, "slinit-journald (pid %d): SIGUSR1 sent for flush\n", pid)
	}
	return nil
}

// syncJournalDir is the daemon-less --sync path: open every journal
// file in the configured dir and fsync each one. Slow on large
// directories but rare — operators typically call --sync during
// pre-shutdown or migration flows, not per-request.
func syncJournalDir(opts options) error {
	dir := journalDir(opts)
	// Missing directory is a benign no-op — a fresh system without
	// persistent journals yet still shouldn't fail its shutdown
	// script when it optimistically calls --sync.
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if !opts.quiet {
			fmt.Fprintf(os.Stdout, "no journal files under %s (nothing to sync)\n", dir)
		}
		return nil
	}
	files, err := journalFilesUnder(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			return fmt.Errorf("open %s: %w", f, err)
		}
		if err := fh.Sync(); err != nil {
			fh.Close()
			return fmt.Errorf("fsync %s: %w", f, err)
		}
		fh.Close()
	}
	if !opts.quiet {
		fmt.Fprintf(os.Stdout, "fsynced %d file(s) under %s (no daemon running)\n", len(files), dir)
	}
	return nil
}

// runRotate sends SIGUSR2 to slinit-journald which closes the active
// file, renames it with a nanosecond suffix, and opens a fresh one.
// Requires a running daemon — file-level rotation would race with
// journald's own writes, so we refuse rather than corrupt state.
func runRotate(opts options) error {
	pid, err := readDaemonPID(defaultPidFile(opts))
	if err != nil {
		return fmt.Errorf("--rotate requires slinit-journald running: %w", err)
	}
	if err := syscall.Kill(pid, syscall.SIGUSR2); err != nil {
		return fmt.Errorf("send SIGUSR2 to %d: %w", pid, err)
	}
	if !opts.quiet {
		fmt.Fprintf(os.Stdout, "slinit-journald (pid %d): SIGUSR2 sent for rotate\n", pid)
	}
	return nil
}

// rotateWait bounds how long --rotate with a vacuum option waits for
// slinit-journald to let go of the files it was writing.
var rotateWait = 10 * time.Second

// vacuumJournal is journald.Vacuum, a variable so that tests can let the
// daemon act while a vacuum runs.
var vacuumJournal = journald.Vacuum

// runRotateAndVacuum is --rotate with --vacuum-size, --vacuum-files or
// --vacuum-time: the active files are rotated first, so that the vacuum,
// which never takes a file being written, can take them too. The daemon
// rotates when it gets the signal, not before the signal returns, so the
// files it held are watched until it has moved on to new ones.
//
// It then compresses the rotated .jsonl, and nothing tells from outside
// that it is about to: the file is closed, under its new name, until the
// daemon opens it once more. A vacuum at that moment either passes over a
// file that was just opened, or removes it and leaves the .gz that is made
// from it. So the vacuum is repeated until one that started with no
// rotated file open in the daemon finds nothing more to remove.
func runRotateAndVacuum(opts options) error {
	dir := journalDir(opts)
	held := map[string]os.FileInfo{}
	for _, p := range openJournalFiles("/proc", dir, "slinit-journald") {
		if isRotatedJournalFile(p) {
			continue // from an earlier rotation; waited for below
		}
		if st, err := os.Stat(p); err == nil {
			held[p] = st
		}
	}
	if err := runRotate(opts); err != nil {
		return err
	}
	deadline := time.Now().Add(rotateWait)
	for !rotatedAway(held) {
		if time.Now().After(deadline) {
			return fmt.Errorf("--rotate: slinit-journald still writes to the same files in %s after %v; nothing was vacuumed", dir, rotateWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
	total := 0
	for {
		exclude := currentJournalFiles(dir)
		if !slices.ContainsFunc(exclude, isRotatedJournalFile) {
			removed, err := vacuumDir(opts, dir, exclude)
			total += removed
			// A file that went away under the vacuum was compressed
			// meanwhile: look again.
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err == nil && removed == 0 {
				reportVacuum(opts, dir, total)
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("--rotate: slinit-journald is not done with the rotated files in %s after %v; the vacuum is not complete (removed %d file(s))", dir, rotateWait, total)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// rotatedAway reports whether none of the files in held is any more at
// its path.
func rotatedAway(held map[string]os.FileInfo) bool {
	for p, old := range held {
		if st, err := os.Stat(p); err == nil && os.SameFile(st, old) {
			return false
		}
	}
	return true
}

// isRotatedJournalFile reports whether path, as openJournalFiles returns
// it, is a rotated journal file or one being made from it: not the plain
// date name the sinks write to. A file removed while open counts too; /proc
// shows it with " (deleted)" after the name.
func isRotatedJournalFile(path string) bool {
	name := strings.TrimSuffix(filepath.Base(path), " (deleted)")
	name = strings.TrimSuffix(strings.TrimSuffix(name, ".gz"), ".idx")
	for _, sfx := range []string{".jsonl", ".journal"} {
		if strings.HasSuffix(name, sfx) {
			return !isUnrotatedJournalName(name, sfx)
		}
	}
	return false
}

// runVacuum runs journald.Vacuum in-process, excluding the current
// (active) journal file so we never race a live daemon into corrupting
// its own writes. Reports the count of pruned files so scripts can
// gate on non-zero cleanup.
func runVacuum(opts options) error {
	dir := journalDir(opts)
	// Missing dir treated as "no files to vacuum" — same shutdown-
	// script rationale as --sync above.
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if !opts.quiet {
			fmt.Fprintf(os.Stdout, "no journal directory at %s (nothing to vacuum)\n", dir)
		}
		return nil
	}
	removed, err := vacuumDir(opts, dir, currentJournalFiles(dir))
	if err != nil {
		return err
	}
	reportVacuum(opts, dir, removed)
	return nil
}

// vacuumDir vacuums dir once, sparing exclude and the names a daemon that
// is rotating right now gives its new files: one can appear after exclude
// was made.
func vacuumDir(opts options, dir string, exclude []string) (int, error) {
	today := filepath.Join(dir, time.Now().UTC().Format("2006-01-02"))
	exclude = append(exclude, today+".jsonl", today+".journal")
	removed, err := vacuumJournal(dir, journald.VacuumOptions{
		MaxFiles:     opts.vacuumFiles,
		MaxTotalSize: opts.vacuumSize,
		MaxAge:       opts.vacuumTime,
		Suffixes:     []string{".jsonl", ".jsonl.gz", ".journal"},
	}, exclude...)
	if err != nil {
		return removed, fmt.Errorf("vacuum %s: %w", dir, err)
	}
	return removed, nil
}

// reportVacuum prints how many files a vacuum of dir removed.
func reportVacuum(opts options, dir string, removed int) {
	if !opts.quiet {
		fmt.Fprintf(os.Stdout, "vacuum %s: removed %d file(s)\n", dir, removed)
	}
}

// journalDir picks the journal directory the maintenance ops act on.
// --directory wins; otherwise the daemon's default, optionally
// prefixed by --root.
func journalDir(opts options) string {
	dir := opts.directory
	if dir == "" {
		dir = "/var/log/slinit-journal"
	}
	if opts.root != "" {
		dir = filepath.Join(opts.root, dir)
	}
	return dir
}

// currentJournalFiles names the files under dir that vacuum must NOT
// delete because slinit-journald may be writing them. The daemon names
// its active file after the date it OPENED it, <YYYY-MM-DD>.jsonl or
// .journal, and rotates by age or size, not at midnight, so today's
// date says nothing: from the first UTC midnight after the file was
// opened until it rotates, today's name does not exist and the active
// file looked rotated. Vacuum then deleted it, and the daemon wrote on
// into an unlinked inode until its next rotation failed.
//
// Two signs mark a file as active. The newest file of each format still
// carrying its plain date name (a rotated file is renamed to
// <date>.<ns>), and every file in dir that a running slinit-journald
// holds open — read from /proc, and skipped when /proc cannot be read.
// Returned paths are joined to dir as given, which is how Vacuum
// compares them.
func currentJournalFiles(dir string) []string {
	var out []string
	if entries, err := os.ReadDir(dir); err == nil {
		for _, sfx := range []string{".jsonl", ".journal"} {
			newest := ""
			for _, e := range entries {
				if name := e.Name(); isUnrotatedJournalName(name, sfx) && name > newest {
					newest = name
				}
			}
			if newest != "" {
				out = append(out, filepath.Join(dir, newest))
			}
		}
	}
	return append(out, openJournalFiles("/proc", dir, "slinit-journald")...)
}

// isUnrotatedJournalName reports whether name is <YYYY-MM-DD><sfx>, the
// name the sinks give the file they write to.
func isUnrotatedJournalName(name, sfx string) bool {
	date, ok := strings.CutSuffix(name, sfx)
	if !ok {
		return false
	}
	_, err := time.Parse("2006-01-02", date)
	return err == nil
}

// openJournalFiles returns the files directly under dir that a process
// whose comm is comm holds open, joined to dir as given. procRoot is
// /proc outside tests. Unreadable entries — another user's process, one
// that exited mid-scan, no /proc at all — are skipped.
func openJournalFiles(procRoot, dir, comm string) []string {
	want := dir
	if abs, err := filepath.Abs(dir); err == nil {
		want = abs
	}
	if real, err := filepath.EvalSymlinks(want); err == nil {
		want = real
	}
	procs, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range procs {
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		c, err := os.ReadFile(filepath.Join(procRoot, p.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(c)) != comm {
			continue
		}
		fdDir := filepath.Join(procRoot, p.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil || filepath.Dir(target) != want {
				continue
			}
			out = append(out, filepath.Join(dir, filepath.Base(target)))
		}
	}
	return out
}

// --- Sprint 4: disk image dissection ---

// runFromImage attaches a disk image via pkg/dissect, then reruns
// the query as a --directory scan over the mounted journal path.
// Detach always runs — even on error paths — so a broken image
// doesn't leak a loop device.
func runFromImage(opts options) error {
	policy, err := dissect.ParsePolicy(opts.imagePolicy)
	if err != nil {
		return fmt.Errorf("--image-policy: %w", err)
	}
	if policy.NotEnforced() {
		fmt.Fprintln(os.Stderr, "slinit-journalctl: WARN --image-policy: the per-partition form is not enforced; "+
			"strict refuses LUKS, LVM and verity partitions")
	}
	_, journalDir, detach, err := dissect.Attach(opts.image, policy)
	if err != nil {
		return err
	}
	defer func() {
		if err := detach(); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-journalctl: WARN detach %s: %v\n", opts.image, err)
		}
	}()
	if !opts.quiet {
		fmt.Fprintf(os.Stderr, "slinit-journalctl: --image %s → mounted, journal at %s\n", opts.image, journalDir)
	}
	// Rewrite opts as a --directory query pointing at the mounted
	// journal, then re-enter the standard runFromDirectory path.
	imgOpts := opts
	imgOpts.image = ""
	imgOpts.directory = journalDir
	imgOpts.foreignDir = true
	return runImageJournal(imgOpts)
}

// runImageJournal is the query of an image whose journal is mounted at
// opts.directory. --verify used to print the journal and exit 0.
func runImageJournal(opts options) error {
	if opts.verify {
		return runVerifyDir(opts)
	}
	return runFromDirectory(opts)
}

// --- Sprint 3: journal namespaces ---

// runListNamespaces enumerates namespaces by scanning the standard
// slinit-journald directory-naming convention (`<base>.NS` for both
// persistent /var/log and volatile /run). Prints one namespace per
// line, sorted, deduped across primary + volatile paths. The default
// namespace (unnamed) is implied by any bare `<base>` dir but not
// listed since it's always present.
func runListNamespaces(out io.Writer) error {
	seen := map[string]struct{}{}
	scan := func(parent, prefix string) {
		entries, err := os.ReadDir(parent)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			name := ent.Name()
			if !strings.HasPrefix(name, prefix+".") {
				continue
			}
			ns := strings.TrimPrefix(name, prefix+".")
			if ns == "" {
				continue
			}
			seen[ns] = struct{}{}
		}
	}
	scan("/var/log", "slinit-journal")
	scan("/run", "slinit-journal")
	if len(seen) == 0 {
		fmt.Fprintln(out, "(no namespaces present — only the default namespace is active)")
		return nil
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	// Stable sort with the tiny bubble the rest of this file uses.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j-1] > names[j]; j-- {
			names[j-1], names[j] = names[j], names[j-1]
		}
	}
	for _, n := range names {
		fmt.Fprintln(out, n)
	}
	return nil
}

// --- Sprint 2: volatile ⇄ persistent switching ---

// defaultAdminSocket matches slinit-journald's DefaultAdminSocket
// constant. Kept in sync manually — both are Linux-only.
const defaultAdminSocket = "/run/slinit-journald.ctl"

// sendAdminCommand writes cmd as a single datagram to the daemon's
// admin socket. Fire-and-forget: the daemon logs errors to its own
// stderr but doesn't ack per command (matches SIGUSR1/2 fire-and-
// forget semantics).
func sendAdminCommand(cmd string) error {
	addr, err := net.ResolveUnixAddr("unixgram", defaultAdminSocket)
	if err != nil {
		return err
	}
	conn, err := net.DialUnix("unixgram", nil, addr)
	if err != nil {
		return fmt.Errorf("dial %s: %w (is slinit-journald running with --admin-socket?)", defaultAdminSocket, err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(cmd)); err != nil {
		return fmt.Errorf("write %q: %w", cmd, err)
	}
	return nil
}

// runFlush asks slinit-journald to migrate volatile journal files
// to the persistent primary and switch the active sink over. No-op
// when the daemon is already writing to the primary. Requires a
// running daemon — the sink-swap step is the whole point.
func runFlush(opts options) error {
	if err := sendAdminCommand("flush"); err != nil {
		return fmt.Errorf("--flush: %w", err)
	}
	if !opts.quiet {
		fmt.Fprintln(os.Stdout, "slinit-journald: flush command sent")
	}
	return nil
}

// runRelinquishVar asks the daemon to close the persistent sink and
// reopen at the volatile fallback. Under --smart-relinquish-var the
// /var mount check runs first: no-op when /var isn't a separate
// mountpoint (in which case there's nothing to un-pin before umount).
func runRelinquishVar(opts options) error {
	cmd := "relinquish-var"
	if opts.smartRelinquishVar && !opts.relinquishVar {
		sep, err := isSeparateVarMount()
		if err != nil {
			return fmt.Errorf("--smart-relinquish-var: probe /var: %w", err)
		}
		if !sep {
			if !opts.quiet {
				fmt.Fprintln(os.Stdout, "smart-relinquish-var: /var is not a separate mountpoint, nothing to relinquish")
			}
			return nil
		}
		cmd = "smart-relinquish"
	}
	if err := sendAdminCommand(cmd); err != nil {
		return fmt.Errorf("--relinquish-var: %w", err)
	}
	if !opts.quiet {
		fmt.Fprintf(os.Stdout, "slinit-journald: %s command sent\n", cmd)
	}
	return nil
}

// isSeparateVarMount parses /proc/self/mountinfo looking for a
// mount point whose target is exactly "/var". Returns true if such
// a line exists — meaning /var lives on a filesystem distinct from
// the root fs and the daemon needs to release it before umount.
func isSeparateVarMount() (bool, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		// mountinfo format: id parentID major:minor root mount-point ...
		// We want field 5 (0-indexed 4).
		fields := strings.Split(line, " ")
		if len(fields) >= 5 && fields[4] == "/var" {
			return true, nil
		}
	}
	return false, nil
}

// --- Group C: FSS key management ---

// runSetupKeys mints a fresh FSS sealing key and saves it to the
// configured path (--fss-key or default /etc/slinit/journal-key),
// then prints the base64-encoded seed as the verification token the
// operator will paste into `--verify-key=...` on remote hosts.
// Matches systemd's `journalctl --setup-keys` UX: separate
// sealing-key file kept private, verification token printed for
// out-of-band distribution.
func runSetupKeys(opts options, out io.Writer) error {
	path := opts.fssKeyPath
	if path == "" {
		path = "/etc/slinit/journal-key"
	}
	// Safety gate: refuse to clobber an existing key file (which would
	// invalidate every TAG chain that already used it) unless the
	// operator opts in with --force. Matches systemd's `journalctl
	// --setup-keys` behaviour of erroring on re-run without --force.
	if !opts.force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists — pass --force to overwrite (previously-sealed journals become unverifiable)", path)
		}
	}
	interval := opts.fssInterval
	intervalUsec := int64(interval / time.Microsecond)
	if intervalUsec <= 0 {
		intervalUsec = journalbin.DefaultFSSEpochUsec
	}
	startUsec := time.Now().UnixMicro()
	key, err := journalbin.NewFSSKey(startUsec, intervalUsec)
	if err != nil {
		return fmt.Errorf("mint FSS key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(path), err)
	}
	if err := journalbin.SaveFSSKey(path, key); err != nil {
		return err
	}
	if !opts.quiet {
		fmt.Fprintf(out, "FSS key saved to %s (interval %s)\n", path, time.Duration(intervalUsec)*time.Microsecond)
		fmt.Fprintf(out, "Verification key (share this out-of-band; keep %s private):\n\n  %s\n\n",
			path, key.Seed)
		fmt.Fprintf(out, "Use on the verifier host as:\n  slinit-journalctl --verify --verify-key=%s --file=<journal>\n",
			key.Seed)
	}
	return nil
}

// loadFSSKeyForVerify resolves the FSS key for a --verify run,
// preferring an inline --verify-key over a --fss-key file. Returns an
// in-memory FSSKey either way so the callers stay uniform.
func loadFSSKeyForVerify(opts options) (*journalbin.FSSKey, error) {
	if opts.verifyKey != "" {
		// The seed is enough: Verify reads the epoch of each seal from
		// the seal itself. A seed that is cut short would derive keys
		// too, and call every file changed.
		seed, err := base64.StdEncoding.DecodeString(opts.verifyKey)
		if err != nil || len(seed) != journalbin.FSSSeedSize {
			return nil, errors.New("--verify-key: not a key that --setup-keys printed")
		}
		return &journalbin.FSSKey{
			Seed:         opts.verifyKey,
			IntervalUsec: journalbin.DefaultFSSEpochUsec,
		}, nil
	}
	path := opts.fssKeyPath
	if path == "" {
		path = "/etc/slinit/journal-key"
	}
	return journalbin.LoadFSSKey(path)
}

// --- Group D: catalog ---

// runDumpCatalog prints every entry in the compiled catalog cache in
// a systemd-compatible text layout so operators can diff / grep. Uses
// the pkg/catalog default paths (compiled cache under /var/lib/slinit).
func runDumpCatalog(opts options, out io.Writer) error {
	c, err := loadCatalog(opts)
	if err != nil {
		return err
	}
	c.Dump(out)
	return nil
}

// runUpdateCatalog re-scans catalog source directories and rebuilds
// the compiled cache. Idempotent — safe to run on every boot or after
// package install / removal.
func runUpdateCatalog(opts options, out io.Writer) error {
	c, err := catalog.LoadDirs(catalogSourceDirs(opts)...)
	if err != nil {
		return err
	}
	cachePath := catalogCachePath(opts)
	if opts.root != "" {
		// The image's symlinks resolve inside it, never on the host.
		err = c.SaveCompiledInRoot(opts.root, catalogCachePath(options{}))
	} else if err = os.MkdirAll(filepath.Dir(cachePath), 0o755); err == nil {
		err = c.SaveCompiled(cachePath)
	}
	if err != nil {
		return err
	}
	if !opts.quiet {
		fmt.Fprintf(out, "catalog updated: %d entries -> %s\n", c.Len(), cachePath)
	}
	return nil
}

// runListCatalog prints one MESSAGE_ID per line, sorted.
func runListCatalog(opts options, out io.Writer) error {
	c, err := loadCatalog(opts)
	if err != nil {
		return err
	}
	for _, id := range c.SortedIDs() {
		fmt.Fprintln(out, id)
	}
	return nil
}

// loadCatalog tries the compiled cache first; falls back to fresh
// scan of source dirs if the cache is missing (fresh install) so
// --dump/--list work even before a --update-catalog run.
func loadCatalog(opts options) (*catalog.Catalog, error) {
	if c, err := catalog.LoadCompiled(catalogCachePath(opts)); err == nil {
		return c, nil
	}
	return catalog.LoadDirs(catalogSourceDirs(opts)...)
}

// catalogSourceDirs enumerates the directories scanned by
// --update-catalog. Matches systemd's convention plus a slinit-native
// dir. Order-sensitive: later entries win on MESSAGE_ID collision.
func catalogSourceDirs(opts options) []string {
	dirs := []string{
		"/usr/share/slinit-catalog",
		"/usr/lib/slinit/catalog",
		"/usr/lib/systemd/catalog", // reuse existing systemd catalogs
	}
	if opts.root != "" {
		for i, d := range dirs {
			dirs[i] = filepath.Join(opts.root, d)
		}
	}
	return dirs
}

// catalogCachePath is the compiled binary catalog location. --root
// prefix applied so image-installer flows write into the target
// filesystem, not the host.
func catalogCachePath(opts options) string {
	path := "/var/lib/slinit/catalog/catalog.compiled"
	if opts.root != "" {
		path = filepath.Join(opts.root, path)
	}
	return path
}

// --- Group E: invocation ---

// runListInvocationsShortCircuit queries the buffer restricted to
// opts.units, projects to (SLINIT_INVOCATION_ID, first-seen ts),
// dedupes, sorts by timestamp, and prints one row per invocation.
// Matches systemd's `journalctl --list-invocations -u UNIT` output
// shape (ID + newest/oldest timestamp).
func runListInvocationsShortCircuit(opts options) error {
	if len(opts.units) == 0 && len(opts.userUnitFilters) == 0 {
		return errors.New("--list-invocations requires -u UNIT")
	}
	invocations, err := unitInvocations(opts)
	if err != nil {
		return err
	}
	if len(invocations) == 0 {
		if opts.format.isJSON() {
			return printIDsJSON(os.Stdout, opts.format, "invocation_id", nil)
		}
		fmt.Fprintln(os.Stdout, "(no invocations recorded for this unit — is the daemon emitting SLINIT_INVOCATION_ID?)")
		return nil
	}
	from, to := opts.listWindow(len(invocations))
	newest := len(invocations) - 1
	invocations = invocations[from:to]
	if opts.format.isJSON() {
		rows := make([]listedID, len(invocations))
		for i, rec := range invocations {
			rows[i] = listedID{from + i - newest, rec.id, rec.first, rec.last}
		}
		if opts.reverse {
			slices.Reverse(rows)
		}
		return printIDsJSON(os.Stdout, opts.format, "invocation_id", rows)
	}
	if opts.reverse {
		slices.Reverse(invocations)
	}
	for _, rec := range invocations {
		fmt.Fprintf(os.Stdout, "%s  %s..%s\n",
			rec.id,
			time.Unix(0, rec.first).Format(time.RFC3339),
			time.Unix(0, rec.last).Format(time.RFC3339),
		)
	}
	return nil
}

func (f outputFormat) isJSON() bool {
	return f == fmtJSON || f == fmtJSONPretty || f == fmtJSONSSE || f == fmtJSONSeq
}

// listedID is a row of --list-boots or --list-invocations: how far back
// from the newest it is, its ID and the times of its first and last entry.
type listedID struct {
	index       int
	id          string
	first, last int64 // Unix nanoseconds
}

// printIDsJSON prints rows as journalctl does with a JSON output mode: one
// array of objects, the times in microseconds, and the array framed as an
// entry is with json-seq and json-sse. key is the ID's name.
func printIDsJSON(out io.Writer, f outputFormat, key string, rows []listedID) error {
	list := make([]map[string]any, len(rows))
	for i, r := range rows {
		list[i] = map[string]any{"index": r.index, key: r.id, "first_entry": r.first / 1000, "last_entry": r.last / 1000}
	}
	before, after := "", ""
	switch f {
	case fmtJSONSeq:
		before = "\x1e"
	case fmtJSONSSE:
		before, after = "data: ", "\n"
	}
	var buf bytes.Buffer
	buf.WriteString(before)
	enc := json.NewEncoder(&buf)
	if f == fmtJSONPretty {
		enc.SetIndent("", "\t")
	}
	if err := enc.Encode(list); err != nil { // ends with a newline
		return err
	}
	buf.WriteString(after)
	_, err := out.Write(buf.Bytes())
	return err
}

// invocation is one start of a unit: its ID and the times of its first
// and last entries.
type invocation struct {
	id          string
	first, last int64
}

// unitInvocations lists the invocations of the unit in opts, in the
// order they first appear in the journal: of the current boot, of the
// one -b names, or of the files read.
func unitInvocations(opts options) ([]*invocation, error) {
	seen := map[string]*invocation{}
	var order []*invocation
	err := eachSelected(invocationScope(opts), func(e *journal.Event) {
		id := extractField(e, "SLINIT_INVOCATION_ID")
		if id == "" {
			return
		}
		rec, ok := seen[id]
		if !ok {
			rec = &invocation{id: id, first: e.Ts, last: e.Ts}
			seen[id] = rec
			order = append(order, rec)
			return
		}
		rec.first = min(rec.first, e.Ts)
		rec.last = max(rec.last, e.Ts)
	})
	return order, err
}

// invocationScope is opts without the filters that select lines
// rather than the unit: journalctl finds an invocation (-I,
// --list-invocations) from the unit and the boot alone, before the
// matches, -p and -g are added (journal_acquire_invocation,
// action_list_invocations). With them, -I _PID=1 picked the last
// invocation that had a pid-1 line, not the last invocation.
func invocationScope(opts options) options {
	opts.matches = nil
	opts.prioritySet = false
	opts.priorityFrom = 0
	opts.grep = ""
	opts.limit, opts.oldest, opts.oldestSet = 0, 0, false
	opts.cursor, opts.afterCursor, opts.cursorFile = "", "", ""
	return opts
}

// resolveInvocation is --invocation with an offset: the ID of the
// invocation off places after id, or counted among all of the unit's
// (specIndex).
func resolveInvocation(opts options, id string, off int) (string, error) {
	switch len(opts.units) + len(opts.userUnitFilters) {
	case 0:
		return "", fmt.Errorf("--invocation=%s requires -u UNIT", opts.invocation)
	case 1:
	default:
		return "", fmt.Errorf("--invocation=%s: an offset counts the invocations of one unit, not of several", opts.invocation)
	}
	spec := opts.invocation
	opts.invocation = ""
	invocations, err := unitInvocations(opts)
	if err != nil {
		return "", err
	}
	ids := make([]string, len(invocations))
	for i, inv := range invocations {
		ids[i] = inv.id
	}
	i, ok := specIndex(ids, id, off)
	if !ok {
		return "", fmt.Errorf("--invocation=%s: no such invocation; %d found for the unit", spec, len(ids))
	}
	return ids[i], nil
}

// resolveLatestInvocation returns the SLINIT_INVOCATION_ID with the
// highest observed timestamp for the units in opts. Used by -I to
// pin the query to the latest invocation. Returns "" when no
// invocations are recorded (caller decides whether that's a soft
// no-op or an error).
func resolveLatestInvocation(opts options) (string, error) {
	invocations, err := unitInvocations(opts)
	if err != nil {
		return "", err
	}
	var best *invocation
	for _, inv := range invocations {
		if best == nil || inv.last > best.last {
			best = inv
		}
	}
	if best == nil {
		return "", nil
	}
	return best.id, nil
}

// eachSelected calls fn with every entry a query with these options
// would print, from wherever it would read them: the files of --file or
// --directory, an older boot's on disk, or the live journal. For the
// options that print something made of the entries (-F, --fields, -I,
// --list-invocations). Without -n the entries of files are not held, and
// come in the files' order.
func eachSelected(opts options, fn func(*journal.Event)) error {
	opts.visit = fn
	refs, err := selectEvents(opts)
	if err != nil {
		return err
	}
	var cache journalbin.ReadCache
	for _, r := range refs {
		e, err := r.event(&cache)
		if err != nil {
			return err
		}
		fn(e)
	}
	return nil
}

// selectEvents is eachSelected's source of entries: the ones opts.visit
// was not given.
func selectEvents(opts options) ([]entryRef, error) {
	if opts.sourceFile != "" {
		set, err := openFileSet(func() ([]string, error) { return opts.fileList(), nil }, false, opts.quiet)
		if err != nil {
			return nil, err
		}
		return selectFromSet(set, opts)
	}
	if opts.directory == "" {
		sockPath := resolveSocketPath(opts)
		conn, err := dialControl(opts, sockPath)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		if opts.bootSet {
			if err := resolveLiveBoot(conn, &opts); err != nil {
				return nil, err
			}
		}
		if opts.directory == "" {
			return selectLive(conn, opts)
		}
	}
	set, err := directorySet(opts)
	if err != nil || len(set.files) == 0 {
		return nil, err
	}
	return selectFromSet(set, opts)
}

// formatBytes turns byte counts into human-readable K/M/G with one
// decimal — enough resolution to spot a runaway journal without a
// second decimal that just adds noise.
func formatBytes(n int64) string {
	const (
		K = 1024
		M = K * 1024
		G = M * 1024
	)
	switch {
	case n >= G:
		return fmt.Sprintf("%.1fG", float64(n)/float64(G))
	case n >= M:
		return fmt.Sprintf("%.1fM", float64(n)/float64(M))
	case n >= K:
		return fmt.Sprintf("%.1fK", float64(n)/float64(K))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

// bootRange is the min/max ts window per BootID surfaced by
// --list-boots. Shared across sources so aggregate can merge the
// ring buffer's view with the on-disk journals'.
type bootRange struct {
	id    string
	first int64 // wall-clock time of the boot's earliest entry
	last  int64 // wall-clock time of its latest entry
	// The same two entries' monotonic times, which pick them.
	firstMts, lastMts int64
	// rank is the order the boot first appeared in: sources are read
	// on-disk first, in write order, then the live buffer, so it is the
	// order the boots happened in whatever the clock said.
	rank int
}

// aggregateBoot updates byID with e's contribution — extends an
// existing window or creates a fresh one. Empty BootID entries are
// dropped (nothing useful to plot on the timeline).
//
// "Earliest" and "latest" are by monotonic time, which never goes back
// within a boot. They used to be the smallest and largest wall-clock
// times, and a boot whose clock was stepped back — chronyd correcting
// an RTC that ran ahead, or the time set by hand — then started before
// the boots that came before it: --list-boots listed it out of place
// and -b -1 picked another boot. An entry without a monotonic time
// falls back to its wall-clock time.
func aggregateBoot(byID map[string]*bootRange, e *journal.Event) {
	addToBoot(byID, e.BootID, e.Mts, e.Ts)
}

// addToBoot is aggregateBoot for an entry known by its boot and times.
func addToBoot(byID map[string]*bootRange, boot string, mts, ts int64) {
	if boot == "" {
		return
	}
	r, ok := byID[boot]
	if !ok {
		byID[boot] = &bootRange{id: boot, first: ts, last: ts, firstMts: mts, lastMts: mts, rank: len(byID)}
		return
	}
	if earlier(mts, ts, r.firstMts, r.first) {
		r.first, r.firstMts = ts, mts
	}
	if earlier(r.lastMts, r.last, mts, ts) {
		r.last, r.lastMts = ts, mts
	}
}

// sortedBoots orders boots oldest first, the order --list-boots prints
// and -b -N counts back through: the order they were written in, not
// their wall-clock times, which a boot that started with the clock
// ahead or stepped back would put out of place.
func sortedBoots(byID map[string]*bootRange) []*bootRange {
	sorted := make([]*bootRange, 0, len(byID))
	for _, r := range byID {
		sorted = append(sorted, r)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].rank < sorted[j].rank })
	return sorted
}

// earlier reports whether an entry at (mts, ts) came before one at
// (otherMts, otherTs) in the same boot: by monotonic time when both
// have one, by wall-clock time otherwise.
func earlier(mts, ts, otherMts, otherTs int64) bool {
	if mts > 0 && otherMts > 0 {
		return mts < otherMts
	}
	return ts < otherTs
}

// listBootsJournalDirs lists the standard on-disk paths --list-boots
// scans in addition to the live control-socket ring buffer.
// Persistent dir first (survives hard reboot on a real host), then
// the volatile /run fallback (dinit-philosophy: journald is optional,
// on a container without persistent journal /run is the only place
// events land).
var listBootsJournalDirs = []string{
	"/var/log/slinit-journal",
	"/run/slinit-journal",
}

// runListBoots aggregates BootID→timespan from every source
// slinit-journalctl can see: the live ring buffer via the control
// socket, then every .journal (binary Phase B) and .jsonl / .jsonl.gz
// (Phase C) file under the standard journal directories. Newest boot
// prints as index 0, older ones as -1 / -2 / ... matching systemd's
// UX. A cross-source event that shares a BootID is deduplicated by
// the aggregator — the same boot showing up in both the buffer and
// on disk collapses into one row, with the timespan spanning the
// widest bounds seen.
func runListBoots(conn net.Conn, opts options) error {
	byID := map[string]*bootRange{}

	// 1. Ring buffer — always available (control socket dial
	// already succeeded to reach this point).
	payload, err := json.Marshal(control.JournalQueryRequest{})
	if err != nil {
		return err
	}
	if err := control.WritePacket(conn, control.CmdJournalQuery, payload); err != nil {
		return err
	}
	events, err := collectStream(conn)
	if err != nil {
		return err
	}

	// 2. On-disk journals. Missing dirs are not an error (a container
	// without journald has none); a damaged file is reported and the
	// rest still listed.
	aggregateBootsOnDisk(opts, byID)

	// The live buffer last, so a boot only it knows — journald not
	// running — ranks as the newest.
	for _, e := range events {
		aggregateBoot(byID, e)
	}

	if len(byID) == 0 {
		// No events seen yet — still emit the current boot so the
		// operator sees SOMETHING (matches `journalctl --list-boots`
		// behaviour on a freshly-booted system before any logging).
		// The ID PID 1 persisted: journal.BootID() reads a cache
		// only PID 1 initialises, and panicked here.
		id := "unknown"
		if b, err := os.ReadFile(journal.BootIDPath); err == nil {
			if v := strings.TrimSpace(string(b)); v != "" {
				id = v
			}
		}
		if opts.format.isJSON() {
			return printIDsJSON(os.Stdout, opts.format, "boot_id", nil)
		}
		fmt.Printf(" 0 %s (no events yet)\n", id)
		return nil
	}

	// 3. Sort by first_ts ascending so newest boot prints last —
	// but with a NEGATIVE index so `journalctl --list-boots`
	// convention holds (0 = current, -1 = previous, ...).
	return printBoots(os.Stdout, sortedBoots(byID), opts)
}

// printBoots prints boots, oldest first or with -r last, numbered back
// from 0 for the newest; -n prints a part of them, numbered as in the
// whole list.
func printBoots(out io.Writer, sorted []*bootRange, opts options) error {
	from, to := opts.listWindow(len(sorted))
	var rows []listedID
	for n := from; n < to; n++ {
		i := n
		if opts.reverse {
			i = to - 1 - (n - from)
		}
		rows = append(rows, listedID{i - (len(sorted) - 1), sorted[i].id, sorted[i].first, sorted[i].last})
	}
	if opts.format.isJSON() {
		return printIDsJSON(out, opts.format, "boot_id", rows)
	}
	for _, r := range rows {
		fmt.Fprintf(out, "%3d %s %s—%s\n",
			r.index, r.id,
			time.Unix(0, r.first).Format(time.RFC3339),
			time.Unix(0, r.last).Format(time.RFC3339),
		)
	}
	return nil
}

// aggregateBootsOnDisk folds the boots of the journal files under the
// standard directories into byID.
func aggregateBootsOnDisk(opts options, byID map[string]*bootRange) {
	opts.root = "" // the live journal's, as the socket is
	set, err := readableJournalSet(opts, listBootsJournalDirs)
	if err == nil {
		defer set.Close()
		err = set.boots(byID)
	}
	if err != nil && !opts.quiet {
		fmt.Fprintf(os.Stderr, "slinit-journalctl: %v; listing the other boots\n", err)
	}
}

// resolveLiveBoot is -b for a query of the live journal: it turns the
// spec into a boot ID (resolveBootSpec), and checks that what is left to
// the socket is the current boot. opts.directory is set when the boot is
// to be read from disk.
func resolveLiveBoot(conn net.Conn, opts *options) error {
	if err := resolveBootSpec(conn, opts); err != nil {
		return err
	}
	if opts.directory != "" {
		return nil
	}
	return verifyBootID(conn, opts.bootID)
}

// resolveBootSpec rewrites opts.bootID from any of journalctl's specs
// (parseIDSpec) into a concrete 32-hex boot ID, and sets opts.directory
// to the on-disk journal directory when that boot is not the current
// one. "" and "0" stay: they are the current boot, which the socket
// answers for.
//
// An offset is looked up in the same list --list-boots prints, so the
// boot it numbers -1 is the one -b -1 shows.
func resolveBootSpec(conn net.Conn, opts *options) error {
	spec := opts.bootID
	if spec == "" || spec == "0" {
		return nil
	}
	id, off, ok := parseIDSpec(spec)
	var boots []*bootRange
	if ok && (id == "" || off != 0) {
		boots = sortedBoots(aggregateAllBoots(conn, *opts))
	}
	id, err := bootFromSpec(spec, boots)
	if err != nil {
		return err
	}
	opts.bootID = id
	if id != readCurrentBootID() {
		opts.directory = firstExistingJournalDir()
	}
	return nil
}

// aggregateAllBoots is the aggregator used by both --list-boots and
// -b -N resolution — pulls from ring buffer + on-disk journals into
// a single BootID→bootRange map.
func aggregateAllBoots(conn net.Conn, opts options) map[string]*bootRange {
	byID := map[string]*bootRange{}
	// Ring buffer via control socket, read now, counted last (see
	// runListBoots).
	var live []*journal.Event
	payload, err := json.Marshal(control.JournalQueryRequest{})
	if err == nil {
		if werr := control.WritePacket(conn, control.CmdJournalQuery, payload); werr == nil {
			if events, cerr := collectStream(conn); cerr == nil {
				live = events
			}
		}
	}
	aggregateBootsOnDisk(opts, byID)
	for _, e := range live {
		aggregateBoot(byID, e)
	}
	return byID
}

// firstExistingJournalDir returns the first on-disk journal directory
// that exists among listBootsJournalDirs, or "" when none exist.
// Used to auto-set opts.directory when -b <spec> targets a boot
// other than the current one.
func firstExistingJournalDir() string {
	for _, dir := range listBootsJournalDirs {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
	}
	return ""
}

// bootIDForFilter returns s only when it's a valid 32-hex boot-id.
// Empty string / "0" / "-N" forms map to "" (no filter) — those are
// current-boot / relative-index shorthands and must not reach the
// wire as literal filters. resolveBootSpec has already converted any
// relative form to a concrete hex ID before this is called.
func bootIDForFilter(s string) string {
	if len(s) == 32 && isAllHex(s) {
		return s
	}
	return ""
}

// isAllHex reports whether s is all lowercase-hex chars — a
// pre-resolved boot-id from journalctl --list-boots output has this
// shape.
func isAllHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// verifyBootID checks whether the requested boot spec matches the
// current boot. Accepts:
//
//	""       → current boot (--boot / -b without arg)
//	"0"      → current boot (systemd shorthand)
//	<32 hex> → specific boot ID; must match current OR fall through
//	           to on-disk read via opts.directory when set by
//	           resolveBootSpec
func verifyBootID(conn net.Conn, want string) error {
	if want == "" || want == "0" {
		return nil
	}
	// Query one event to fish out the server's BootID cheaply.
	payload, _ := json.Marshal(control.JournalQueryRequest{Limit: 1})
	if err := control.WritePacket(conn, control.CmdJournalQuery, payload); err != nil {
		return err
	}
	events, err := collectStream(conn)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return fmt.Errorf("--boot %s: no events on this boot yet to compare against", want)
	}
	if events[0].BootID != want {
		return fmt.Errorf("--boot %s: cross-boot journal queries not yet wired via the control socket; current boot is %s",
			want, events[0].BootID)
	}
	return nil
}

// looksLikeBootSpec reports whether a token peek'd during flag
// parsing looks like a boot spec argument to --boot / -b rather
// than a separate flag. Accepts:
//   - anything that doesn't start with '-' (positive index or hex ID)
//   - "-N" where N is all digits (relative boot index)
//
// Rejects other "-…" tokens which are always flags, and a match
// argument (startsMatches), which journalctl's parse_id_descriptor
// never accepts: -b _PID=1 is the current boot and a match.
func looksLikeBootSpec(s string) bool {
	if s == "" || startsMatches(s) {
		return false
	}
	if !strings.HasPrefix(s, "-") {
		return true
	}
	// "-<digits>" is a relative-boot spec, not a flag.
	if len(s) < 2 {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// runFromFile reads a journal file — either the binary Phase B format
// (detected by the 8-byte SLJRNL01 magic) or the Phase C JSONL text
// format (default when magic mismatches). Applies the CLI filter
// in-process; results bit-identical to control-socket queries.
//
// --verify: only valid against a binary file. Walks the FSS TAG chain
// using the key at --fss-key (or default /etc/slinit/journal-key) and
// reports "OK" or the first bad TAG's offset.
//
// .jsonl.gz files decompress transparently. Binary files are not
// compressed in v1 (see pkg/journalbin/compress design note).
func runFromFile(opts options) error {
	if opts.verify {
		if len(opts.files) > 1 {
			return runVerifyFiles(opts.files, opts)
		}
		return runVerify(opts)
	}
	return runFromFiles(opts.fileList(), opts, os.Stdout)
}

// isBinaryJournal peeks the first 8 bytes of path and reports whether
// they match the pkg/journalbin SLJRNL01 magic. Silently returns
// false on read error (caller then treats path as JSONL and either
// parses it or surfaces the read error there).
func isBinaryJournal(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [8]byte
	if _, err := f.Read(buf[:]); err != nil {
		return false
	}
	return buf == journalbin.Magic
}

// runVerifyDir is runVerifyFiles for the binary journal files under
// opts.directory.
func runVerifyDir(opts options) error {
	files, err := directoryFiles(opts)
	if err != nil {
		return err
	}
	files = slices.DeleteFunc(files, func(f string) bool { return !strings.HasSuffix(f, ".journal") })
	if len(files) == 0 {
		return fmt.Errorf("no binary journal files under %s", directoryOf(opts))
	}
	return runVerifyFiles(files, opts)
}

// runVerifySystem is runVerifyFiles for the system's journal, in dirs: the
// persistent directory and the volatile one. A directory that is not there
// is none; one that cannot be read is an error, as its files are not
// verified.
func runVerifySystem(opts options, dirs []string) error {
	var files []string
	for _, dir := range dirs {
		if opts.root != "" {
			dir = filepath.Join(opts.root, dir)
		}
		f, err := journalFilesUnder(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		files = append(files, f...)
	}
	files = slices.DeleteFunc(files, func(f string) bool { return !strings.HasSuffix(f, ".journal") })
	if len(files) == 0 {
		return fmt.Errorf("no binary journal files under %s", strings.Join(dirs, " or "))
	}
	return runVerifyFiles(files, opts)
}

// runVerifyMachine is runVerifyFiles for the journal of the container m.
// The key has to be given: the default one is this host's, and with it an
// intact journal of a container that has its own would look changed.
func runVerifyMachine(opts options, m *machine.Machine) error {
	if opts.namespace != "" {
		return errors.New("--verify of a namespace requires --file PATH or --directory DIR")
	}
	if opts.fssKeyPath == "" && opts.verifyKey == "" {
		return fmt.Errorf("-M %s: --verify needs the container's key: --fss-key PATH or --verify-key KEY", m.Name)
	}
	files, err := machineJournalFiles(m)
	if err != nil {
		return fmt.Errorf("-M %s: %w", m.Name, err)
	}
	// As for a query: the PID may have been reused since lookupMachine.
	if err := checkMachine(m); err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("-M %s: no binary journal files in the container", m.Name)
	}
	opts.foreignDir = true
	return runVerifyFiles(files, opts)
}

// isThisRoot says whether path is this system's root directory. One that
// cannot be looked at is not taken for it.
func isThisRoot(path string) bool {
	host, err := os.Stat("/")
	if err != nil {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && os.SameFile(host, st)
}

// machineJournalFiles lists the binary journal files of m. The root
// recorded for it does not have what is mounted in the container, such as
// its /run, so the root of its process is looked in too. Neither is when
// it is this host's.
func machineJournalFiles(m *machine.Machine) ([]string, error) {
	host, err := os.Stat("/")
	if err != nil {
		return nil, err
	}
	var views []*machine.Machine
	if m.Root != "" {
		if st, err := os.Stat(m.Root); err != nil || !os.SameFile(host, st) {
			views = append(views, m)
		}
	}
	root, err := os.Stat(fmt.Sprintf("/proc/%d/root/", m.PID))
	if err != nil {
		return nil, err
	}
	if !os.SameFile(host, root) {
		inside := *m
		inside.Root = ""
		views = append(views, &inside)
	}
	if len(views) == 0 {
		return nil, errors.New("its root is this host's")
	}
	var files []string
	var seen []os.FileInfo
	for _, v := range views {
		found, err := v.ListJournalFiles()
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			if !strings.HasSuffix(f, ".journal") {
				continue
			}
			st, err := os.Lstat(f)
			if errors.Is(err, os.ErrNotExist) {
				continue // rotated or vacuumed meanwhile
			}
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(seen, func(o os.FileInfo) bool { return os.SameFile(o, st) }) {
				seen = append(seen, st)
				files = append(files, f)
			}
		}
	}
	return files, nil
}

// verifyName is what --verify calls a file. One of a container is reached
// through a descriptor, whose number says nothing, and was named there.
func verifyName(opts options) string {
	name := opts.sourceFile
	if opts.machineTarget == "" || !opts.foreignDir {
		return name
	}
	dir, base := filepath.Split(name)
	if d, err := os.Readlink(filepath.Clean(dir)); err == nil {
		base = filepath.Join(d, base)
	}
	name = opts.machineTarget + ":" + base
	if q := strconv.Quote(name); q != `"`+name+`"` {
		return q
	}
	return name
}

// openForVerify opens the file to verify. In another system's directory it
// may have been replaced since it was listed: a link there is not followed,
// and a pipe not waited for.
func openForVerify(opts options) (*os.File, error) {
	if !opts.foreignDir {
		return os.Open(opts.sourceFile)
	}
	f, err := os.OpenFile(opts.sourceFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s: not a regular file", opts.sourceFile)
	}
	return f, nil
}

// runVerifyFiles is runVerify for each of files. Every file is checked and
// reported; the result is an error when any failed.
func runVerifyFiles(files []string, opts options) error {
	failed := 0
	for _, f := range files {
		o := opts
		o.sourceFile = f
		if err := runVerify(o); err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "slinit-journalctl: %s: %v\n", verifyName(o), err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("verify: %d of %d files failed", failed, len(files))
	}
	return nil
}

// runVerify walks the FSS TAG chain of the binary journal at
// opts.sourceFile with the key of loadFSSKeyForVerify.
func runVerify(opts options) error {
	if opts.sourceFile == "" {
		return errors.New("--verify requires --file PATH")
	}
	key, err := loadFSSKeyForVerify(opts)
	if err != nil {
		return err
	}
	f, err := openForVerify(opts)
	if err != nil {
		return err
	}
	defer f.Close()
	res, err := journalbin.VerifyFile(f, key)
	if err != nil {
		return err
	}
	name := verifyName(opts)
	// A key was supplied, so the file is meant to be sealed. The flag
	// saying it is lives in the unsealed header; clearing it made this a
	// pass with nothing checked. systemd's journalctl still checks an
	// unsealed file's structure and passes it; here --verify checks
	// seals only, so a file without them fails.
	if !res.SealingEnabled {
		fmt.Printf("%s: FAIL: FSS not enabled on this file, nothing could be verified\n", name)
		return errors.New("verify: file is not sealed")
	}
	if res.OK() {
		fmt.Printf("%s: OK (%d tags verified, %d entries sealed)\n",
			name, res.TagsChecked, res.EntriesSealed)
		// Say what was NOT checked. A tail after the last tag is sealed
		// by nothing — normal for a journal whose daemon was killed —
		// and an unqualified "OK" would imply otherwise.
		if res.UnsealedTailBytes > 0 {
			fmt.Printf("%s: note: %d bytes after the last tag are unsealed and "+
				"cannot be verified\n", name, res.UnsealedTailBytes)
		}
		if res.NotClosed {
			fmt.Printf("%s: note: the file was not closed (it is being written, or its "+
				"daemon was killed)", name)
			switch {
			case res.DamagedAt != 0:
				fmt.Printf("; it is damaged from byte %d on, after its last seal, as a "+
					"power cut can leave it", res.DamagedAt)
				if res.EntriesPastDamage > 0 {
					fmt.Printf("; %d entries past that can still be shown and are not verified",
						res.EntriesPastDamage)
				}
			case res.EntriesAfterTail > 1:
				fmt.Printf("; %d entries after its end, not sealed, are not in its header "+
					"and are not shown, as a power cut can leave them", res.EntriesAfterTail)
			case res.UnfinishedBytes > 0:
				fmt.Printf("; the %d bytes after its end are not part of it",
					res.UnfinishedBytes)
			}
			fmt.Println()
		}
		return nil
	}
	// Hidden entries are not a bad HMAC: every tag can verify while an
	// edit to the (unsealed) ENTRY_ARRAY removes entries from the
	// array-based query path. Report that as its own finding, because
	// "tamper at offset N" would send an operator looking at the wrong
	// thing.
	if res.HiddenEntries > 0 {
		fmt.Printf("%s: TAMPER DETECTED: %d sealed entries are unreachable via the "+
			"entry-array chain (%d tags verified) — entries were hidden without "+
			"altering sealed bytes\n",
			name, res.HiddenEntries, res.TagsChecked)
		return fmt.Errorf("verify: %d sealed entries hidden from the entry-array chain",
			res.HiddenEntries)
	}
	if res.ForeignEntries > 0 {
		fmt.Printf("%s: TAMPER DETECTED: the entry-array chain names %d offsets that "+
			"are not ENTRY objects of the file (%d tags verified)\n",
			name, res.ForeignEntries, res.TagsChecked)
		return fmt.Errorf("verify: %d foreign entries in the entry-array chain",
			res.ForeignEntries)
	}
	fmt.Printf("%s: TAMPER DETECTED at tag offset %d (seqnum %d, %d prior tags OK)\n",
		name, res.FirstBadTagOffset, res.FirstBadTagSeqnum, res.TagsChecked)
	return fmt.Errorf("verify: tamper at offset %d", res.FirstBadTagOffset)
}

// readJSONLFile streams a JSONL reader, decoding each line into an
// Event and keeping only those the filter accepts. When limit > 0 we
// keep a rolling tail of the last N matches so a huge file doesn't
// blow up memory. Blank lines and lines that fail to parse are skipped
// (corruption tolerance — a rotated file with a trailing partial write
// still returns everything up to the break).
func readJSONLFile(r io.Reader, filter journal.QueryFilter, limit int) ([]*journal.Event, error) {
	var kept []*journal.Event
	err := iterJSONL(r, func(evt *journal.Event) bool {
		if !filter.Match(evt) {
			return true
		}
		kept = append(kept, evt)
		if limit > 0 && len(kept) > limit {
			// Drop from the head to keep only the most-recent limit
			// matches, matching the server-side tail semantics.
			kept = kept[1:]
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return kept, nil
}

// runOneShot prints what a query of the live journal selects.
func runOneShot(conn net.Conn, opts options) error {
	events, err := selectLive(conn, opts)
	if err != nil {
		return err
	}
	return renderResult(os.Stdout, opts, events)
}

// selectLive sends CmdJournalQuery, reads the full reply and adds what
// the disk holds of the boot's older entries: what the options select,
// in journal order, before -r.
func selectLive(conn net.Conn, opts options) ([]entryRef, error) {
	req := buildRequest(opts)

	// Cursor resolution order (only one of these should be set at a
	// time; the parser doesn't enforce mutual exclusion but the last
	// non-empty value wins so the semantics stay predictable):
	//   1. --after-cursor  → strictly after (Since = ts + 1)
	//   2. --cursor        → at or after   (Since = ts)   [systemd -c semantics]
	//   3. --cursor-file   → after the entry it names, read from FILE
	pos, err := applyCursor(&req, opts)
	if err != nil {
		return nil, err
	}
	wantBoot := pos.boot
	if pos.skip {
		// The cursor's entry is dropped below; a daemon-side -n
		// could have cut it off and kept one the operator has not
		// seen in its place.
		req.Limit = 0
	} else if req.Limit == 0 && opts.limit > 0 {
		// The client re-filters (wireLimitFor) and tails below; a
		// 4.15 server can still cut to -n after its own filtering,
		// which is the same set, and send N entries instead of every
		// match. An older one ignores the key.
		req.MatchLimit = opts.limit
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}
	if err := control.WritePacket(conn, control.CmdJournalQuery, payload); err != nil {
		return nil, fmt.Errorf("send query: %w", err)
	}
	ring, err := collectStream(conn)
	if err != nil {
		return nil, err
	}
	// Client-side re-filter: older daemons ignore Identifiers/Grep
	// and return everything. Running the filter locally guarantees
	// correctness regardless of daemon vintage. Same code path also
	// makes --file / --directory results consistent with socket ones.
	ring = clientSideFilter(ring, req)
	if pos.skip {
		ring = dropCursorEntry(ring, pos)
	}
	// Apply -n client-side when the daemon was told Limit=0 (see
	// wireLimitFor). Trims the most recent N matches, matching the
	// tail semantics the daemon would have applied itself.
	if req.Limit == 0 && opts.limit > 0 && len(ring) > opts.limit {
		ring = ring[len(ring)-opts.limit:]
	}
	events := refsOf(ring)
	// The older boots are read before the rest of this one, the order
	// opts.visit is to see them in; with -n only when this boot turns
	// out to have fewer entries than that.
	var older []entryRef
	if opts.allBoots && opts.limit <= 0 {
		if older, err = olderBoots(opts, currentBootDiskDirs(opts), events, wantBoot); err != nil {
			return nil, err
		}
	}
	// The ring alone answers -n when it holds N matches; otherwise
	// the older part of the boot is on disk.
	ringEnough := opts.limit > 0 && len(events) >= opts.limit
	if !ringEnough && (opts.bootID == "" || opts.bootID == "0" || opts.bootID == readCurrentBootID()) {
		disk, err := currentBootFromDisk(opts, currentBootDiskDirs(opts))
		if err != nil && !opts.quiet {
			fmt.Fprintf(os.Stderr, "slinit-journalctl: %v; showing the entries PID 1 still holds\n", err)
		}
		events = mergeBefore(disk, ring)
		if opts.limit > 0 && len(events) > opts.limit {
			events = events[len(events)-opts.limit:]
		}
	}
	if opts.allBoots {
		if opts.limit > 0 && len(events) < opts.limit {
			if older, err = olderBoots(opts, currentBootDiskDirs(opts), events, wantBoot); err != nil {
				return nil, err
			}
		}
		events = append(older, events...)
		if opts.limit > 0 && len(events) > opts.limit {
			events = events[len(events)-opts.limit:]
		}
		wantBoot = "" // the cursor's boot may be one of these
	}
	if wantBoot != "" && len(events) > 0 && events[0].boot != wantBoot {
		return nil, fmt.Errorf("cursor: boot changed (was %s, now %s); position is meaningless in the new boot",
			wantBoot, events[0].boot)
	}
	return events, nil
}

// currentBootDiskDirs names the journal directories whose entries of
// the current boot a query of the system journal adds to PID 1's ring:
// the ring holds the last 4096 events, and on a desktop the start of
// the boot is gone from it within minutes, while slinit-journald has
// written all of it to disk. A query of another socket (a user
// manager, --socket-path) or a namespace reads the ring alone.
func currentBootDiskDirs(opts options) []string {
	if opts.namespace != "" || resolveSocketPath(opts) != defaultSystemSocket {
		return nil
	}
	return listBootsJournalDirs
}

// currentBootIDPath is where PID 1 keeps the boot ID; a variable for
// the tests.
var currentBootIDPath = journal.BootIDPath

// readCurrentBootID is the boot ID PID 1 stamps on this boot's
// entries, or "" when it cannot be read.
func readCurrentBootID() string {
	b, err := os.ReadFile(currentBootIDPath)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(b))
	if len(id) != 32 || !isAllHex(id) {
		return ""
	}
	return id
}

// currentBootFromDisk selects, from the journal files under dirs, the
// current boot's entries that opts asks for. A directory that is
// missing or cannot be read (a user without access to the system
// journal) adds nothing.
func currentBootFromDisk(opts options, dirs []string) ([]entryRef, error) {
	id := readCurrentBootID()
	if id == "" || len(dirs) == 0 {
		return nil, nil
	}
	set, err := readableJournalSet(opts, dirs)
	if err != nil || len(set.files) == 0 {
		return nil, err
	}
	opts.bootSet, opts.bootID = true, id
	return selectFromSet(set, opts)
}

// olderBoots is -b all's addition to the current boot's entries in cur:
// what the journal files under dirs hold of every other boot. cursorBoot
// is the boot of the cursor, if there is one: from a cursor in the
// current boot on there are no others.
func olderBoots(opts options, dirs []string, cur []entryRef, cursorBoot string) ([]entryRef, error) {
	opts.exceptBoot = readCurrentBootID()
	if opts.exceptBoot == "" && len(cur) > 0 {
		opts.exceptBoot = cur[len(cur)-1].boot
	}
	if cursorBoot != "" && cursorBoot == opts.exceptBoot {
		return nil, nil
	}
	set, err := readableJournalSet(opts, dirs)
	if err != nil || len(set.files) == 0 {
		return nil, err
	}
	return selectFromSet(set, opts)
}

// readableJournalSet opens the journal files under dirs the caller may
// read. A directory that is missing or closed to them adds none.
func readableJournalSet(opts options, dirs []string) (*fileSet, error) {
	set, err := openFileSet(func() ([]string, error) {
		var files []string
		for _, dir := range dirs {
			if opts.root != "" {
				dir = filepath.Join(opts.root, dir)
			}
			if f, err := journalFilesUnder(dir); err == nil {
				files = append(files, f...)
			}
		}
		return files, nil
	}, false, opts.quiet)
	if err != nil {
		return nil, err
	}
	set.files = slices.DeleteFunc(set.files, func(jf *journalFile) bool {
		return errors.Is(jf.err, os.ErrPermission) || errors.Is(jf.err, os.ErrNotExist)
	})
	return set, nil
}

// mergeBefore puts the entries of disk that ring does not hold in front
// of ring, in journal order. The ring holds the newest entries of the
// boot, and slinit-journald wrote what it saw of them to disk too: an
// entry in both is the same entry, kept once.
func mergeBefore(disk []entryRef, ring []*journal.Event) []entryRef {
	if len(disk) == 0 {
		return refsOf(ring)
	}
	// The binary journal keeps times to the microsecond, the ring to
	// the nanosecond: entries are compared at the microsecond, as
	// slinit-journald compares its backlog with the disk.
	type when struct{ ts, mts int64 }
	type key struct {
		when
		pid       int
		unit, msg string
	}
	keyOf := func(e *journal.Event) key {
		return key{when{e.Ts / 1000, e.Mts / 1000}, e.Pid, e.Unit, e.Msg}
	}
	inRing := make(map[key]bool, len(ring))
	times := make(map[when]bool, len(ring))
	for _, e := range ring {
		inRing[keyOf(e)] = true
		times[when{e.Ts / 1000, e.Mts / 1000}] = true
	}
	var cache journalbin.ReadCache
	defer cache.Drop()
	out := make([]entryRef, 0, len(disk)+len(ring))
	i := 0
	for _, r := range disk {
		// Only an entry with the times of one in the ring can be it,
		// and has to be read.
		if times[when{r.ts / 1000, r.mts / 1000}] {
			if e, err := r.event(&cache); err != nil || inRing[keyOf(e)] {
				continue
			}
		}
		for i < len(ring) && earlier(ring[i].Mts, ring[i].Ts, r.mts, r.ts) {
			out = append(out, refOf(ring[i]))
			i++
		}
		out = append(out, r)
	}
	return append(out, refsOf(ring[i:])...)
}

// renderResult prints the selected events, reversed for -r, then the
// --show-cursor line and the --cursor-file update.
func renderResult(w io.Writer, opts options, events []entryRef) error {
	out := bufio.NewWriterSize(w, 64*1024)
	if err := renderRefs(out, opts, events); err != nil {
		return errors.Join(err, out.Flush())
	}
	return out.Flush()
}

func renderRefs(out io.Writer, opts options, events []entryRef) error {
	if opts.oldestSet && len(events) > opts.oldest {
		events = events[:opts.oldest] // -n +N
	}
	if opts.reverse {
		for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
			events[i], events[j] = events[j], events[i]
		}
	}
	ro := buildRenderOpts(opts)
	var cache journalbin.ReadCache
	for _, r := range events {
		evt, err := r.event(&cache)
		if err != nil {
			// Damaged: the others are still shown.
			if !opts.quiet {
				fmt.Fprintf(os.Stderr, "slinit-journalctl: an entry cannot be read: %v\n", err)
			}
			continue
		}
		if err := render(out, opts.format, evt, ro); err != nil {
			return fmt.Errorf("render: %w", err)
		}
	}
	if opts.showCursor && len(events) > 0 {
		last := events[len(events)-1]
		if opts.reverse {
			// After a reverse we want the newest event's cursor (which
			// is now events[0]), not the tail. That way a next run
			// with `-c LAST` picks up from where the newest visible
			// event was, not the oldest.
			last = events[0]
		}
		fmt.Fprintf(out, "-- cursor: %s\n", formatCursor(last))
	}
	// --cursor-file persists the trailing cursor so a subsequent run
	// with the same flag resumes precisely where this one left off
	// (mimicking systemd's atomic cursor-file update). We write even
	// on empty results so an operator scripting a scan sees a stable
	// path (older cursor stays valid if nothing new arrived).
	if opts.cursorFile != "" && len(events) > 0 {
		last := events[len(events)-1]
		if opts.reverse {
			last = events[0]
		}
		if err := writeCursorFile(opts.cursorFile, formatCursor(last)); err != nil {
			return fmt.Errorf("cursor-file: %w", err)
		}
	}
	return nil
}

// cursorPos is the position a cursor option names: its time and boot,
// and whether the entry at it is to be dropped (--cursor-file).
type cursorPos struct {
	ts   int64
	boot string
	skip bool
}

// applyCursor positions req at the cursor opts carry, if any, and
// returns the position.
func applyCursor(req *control.JournalQueryRequest, opts options) (cursorPos, error) {
	token, mode, err := resolveCursorInput(opts)
	if err != nil || token == "" {
		return cursorPos{}, err
	}
	ts, boot, err := parseCursor(token)
	if err != nil {
		return cursorPos{}, err
	}
	if mode == cursorAfter {
		req.Since = ts + 1
		if ts%1000 == 0 {
			// Read from a binary journal, which keeps microseconds:
			// the ring has the entry itself somewhere in that one.
			req.Since = ts + 1000
		}
	} else {
		req.Since = ts
	}
	return cursorPos{ts: ts, boot: boot, skip: mode == cursorResume}, nil
}

// dropCursorEntry removes the first event at the cursor's time and boot:
// the entry the previous --cursor-file run printed last.
func dropCursorEntry(events []*journal.Event, pos cursorPos) []*journal.Event {
	i := slices.IndexFunc(events, func(e *journal.Event) bool { return e.Ts == pos.ts && e.BootID == pos.boot })
	if i < 0 && pos.ts%1000 == 0 {
		// The cursor may have been read from a binary journal, which
		// keeps microseconds; the ring has the entry's nanoseconds.
		i = slices.IndexFunc(events, func(e *journal.Event) bool { return e.Ts-e.Ts%1000 == pos.ts && e.BootID == pos.boot })
	}
	if i < 0 {
		return events
	}
	return append(events[:i:i], events[i+1:]...)
}

// cursorMode discriminates inclusive (--cursor) vs exclusive
// (--after-cursor) positioning, and --cursor-file's resume.
//
// The file holds the cursor of the last entry already shown, so the
// next run starts after it, as journalctl(1) does; it used to start at
// it, and every run printed that entry again. "After" cannot be "later
// than its time": entries share a time (a binary journal keeps
// microseconds), and an entry written in the same microsecond after the
// run was never shown. A cursor names only a time and a boot, so the
// query takes the time inclusively and drops the first entry at it.
// When a run printed several entries of one time, the next prints those
// after the first again: a repeat, where starting past the time lost
// entries.
type cursorMode int

const (
	cursorInclusive cursorMode = iota
	cursorAfter
	cursorResume
)

// resolveCursorInput picks the effective cursor token + mode from
// opts, respecting the priority chain declared in runOneShot. Returns
// ("", cursorInclusive, nil) when no cursor input was provided.
func resolveCursorInput(opts options) (string, cursorMode, error) {
	if opts.afterCursor != "" {
		return opts.afterCursor, cursorAfter, nil
	}
	if opts.cursor != "" {
		return opts.cursor, cursorInclusive, nil
	}
	if opts.cursorFile != "" {
		data, err := os.ReadFile(opts.cursorFile)
		if err != nil {
			// Missing file is treated as "no prior cursor" rather
			// than a hard error — first-time invocation of a
			// script using --cursor-file must be allowed to
			// bootstrap from scratch.
			if errors.Is(err, os.ErrNotExist) {
				return "", cursorInclusive, nil
			}
			return "", cursorInclusive, fmt.Errorf("read cursor-file %s: %w", opts.cursorFile, err)
		}
		return strings.TrimSpace(string(data)), cursorResume, nil
	}
	return "", cursorInclusive, nil
}

// writeCursorFile replaces the file at path with token in one step: a torn
// write must never leave a cursor that cannot be resumed from. By way of a
// file of its own, as path may be in a directory others can write, where a
// link could be waiting at a name known beforehand.
func writeCursorFile(path, token string) error {
	data := []byte(token + "\n")
	err := atomicfile.Write(path, data, 0o644, true)
	if errors.Is(err, atomicfile.ErrSymlink) { // replaced, as by the rename alone
		if err = os.Remove(path); err == nil {
			err = atomicfile.Write(path, data, 0o644, true)
		}
	}
	return err
}

// serverError is the error for a RplyJournalErr. With -M its text is the
// container's.
func serverError(text []byte) error {
	return fmt.Errorf("server: %s", util.EscapeLine(string(text)))
}

// runFollow sends CmdJournalSubscribe and renders each RplyJournalEntry
// as it arrives. Never terminates unless the server closes the
// connection or the user sends SIGINT (which surfaces as a read error
// on Ctrl-C via the closed stdin/socket path). -r is ignored under -f
// because reversing an infinite stream would require buffering
// forever.
//
// The daemon sends the matching buffered entries first, at most Limit
// of them, then new ones. Limit is always the operator's -n here: the
// daemon applies every filter before its limit, and the client cannot
// trim the backlog itself, since nothing marks where it ends.
// wireLimitFor's 0 for client-side filters made -f -n 3 -t sshd print
// every buffered sshd entry. The cursor options position the backlog
// as they do a one-shot query; they used to be ignored. With
// --cursor-file the first entry is dropped when it is the cursor's own
// (see cursorMode).
//
// The cursor of the last entry printed is stored, and printed with
// --show-cursor, when the follow ends: the server is gone, or SIGINT,
// SIGTERM or SIGHUP came. A follow that is killed otherwise leaves the
// file as it was, so the next one repeats entries but misses none.
// followStopGrace is how long a signalled follow waits for a write that
// is under way: a reader that takes nothing must not hold up its end.
const followStopGrace = time.Second

var errOutputHeld = errors.New("the output was not read")

// stoppableWriter gives up on a write that is still blocked grace after
// stop is closed. Every write after that fails as well.
type stoppableWriter struct {
	w     io.Writer
	stop  <-chan struct{}
	grace time.Duration
	held  bool
}

func (s *stoppableWriter) Write(p []byte) (int, error) {
	if s.held {
		return 0, errOutputHeld
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := s.w.Write(p)
		done <- result{n, err}
	}()
	select {
	case r := <-done:
		return r.n, r.err
	case <-s.stop:
	}
	select {
	case r := <-done:
		return r.n, r.err
	case <-time.After(s.grace):
		s.held = true
		return 0, errOutputHeld
	}
}

func runFollow(conn net.Conn, opts options) error {
	if opts.cursorFile == "" && !opts.showCursor {
		_, err := follow(conn, opts, os.Stdout)
		return err
	}
	// One that is ignored, as nohup and a script's "&" have it, stays so.
	sigs := slices.DeleteFunc([]os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}, signal.Ignored)
	sig := make(chan os.Signal, 1)
	if len(sigs) > 0 { // none would be all of them
		signal.Notify(sig, sigs...)
	}
	if opts.cursorFile != "" {
		// A reader that left, as in "| head", is an error of the write
		// and not the end of the program: the cursor is still to store.
		pipe := make(chan os.Signal, 1)
		signal.Notify(pipe, syscall.SIGPIPE)
		defer signal.Stop(pipe)
	}
	ended, stop := make(chan struct{}), make(chan struct{})
	defer close(ended)
	go func() {
		select {
		case <-sig:
			// A second one ends the program.
			signal.Reset(sigs...)
			close(stop)
			_ = conn.SetReadDeadline(time.Unix(1, 0))
		case <-ended:
			signal.Stop(sig)
		}
	}()
	out := &stoppableWriter{w: os.Stdout, stop: stop, grace: followStopGrace}
	last, err := follow(conn, opts, out)
	// The end of the follow, as for journalctl, and not its failure.
	if errors.Is(err, errOutputHeld) || opts.cursorFile != "" && errors.Is(err, syscall.EPIPE) {
		err = nil
	}
	if last == nil {
		return err
	}
	cur := formatCursor(*last)
	if opts.showCursor && err == nil {
		_, err = fmt.Fprintf(out, "-- cursor: %s\n", cur)
		if errors.Is(err, errOutputHeld) || opts.cursorFile != "" && errors.Is(err, syscall.EPIPE) {
			err = nil
		}
	}
	if opts.cursorFile != "" {
		if werr := writeCursorFile(opts.cursorFile, cur); werr != nil && err == nil {
			err = fmt.Errorf("cursor-file: %w", werr)
		}
	}
	return err
}

// follow is runFollow's work. It returns the last entry printed, nil when
// there was none.
func follow(conn net.Conn, opts options, out io.Writer) (last *entryRef, err error) {
	req := buildRequest(opts)
	req.Limit = opts.limit
	pos, err := applyCursor(&req, opts)
	if err != nil {
		return nil, err
	}
	if opts.noLines && pos == (cursorPos{}) {
		// journalctl -f -n 0: nothing of the backlog, only what is logged
		// from now on. A cursor wins over -n there, as in journalctl, and
		// shows what follows it. The wall clock is not used: it can step
		// back, and Since holds back the entries that follow as well. An
		// older server ignores the key and sends one entry, its Limit.
		req.NoBacklog, req.Limit = true, 1
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return last, fmt.Errorf("marshal request: %w", err)
	}
	if err := control.WritePacket(conn, control.CmdJournalSubscribe, payload); err != nil {
		return last, fmt.Errorf("send subscribe: %w", err)
	}
	ro := buildRenderOpts(opts)
	// A daemon older than 4.15.0 ignores the matches and sends every
	// entry; they are applied here as well. Its backlog was cut to -n
	// before them, so it can be shorter than -n.
	matches := journal.QueryFilter{MinPriority: -1, Matches: req.Matches,
		PriorityFrom: journal.Priority(req.PriorityFrom)}
	_ = matches.CompileMatches() // checked by parseArgs
	var line bytes.Buffer
	for {
		typ, body, err := control.ReadPacket(conn)
		if err != nil {
			// EOF / read error typically means the server or the user
			// terminated the session. Return nil so the CLI exits 0
			// on a clean Ctrl-C rather than complaining loudly.
			return last, nil
		}
		switch typ {
		case control.RplyJournalEntry:
			evt, decodeErr := journal.UnmarshalEvent(body)
			if decodeErr != nil {
				return last, fmt.Errorf("decode entry: %w", decodeErr)
			}
			if pos.skip {
				pos.skip = false
				if evt.Ts == pos.ts && evt.BootID == pos.boot {
					continue
				}
			}
			if !matches.Match(evt) {
				continue
			}
			// In one write, and its error looked at: only an entry that
			// was written whole may be the cursor's.
			line.Reset()
			if err := render(&line, opts.format, evt, ro); err != nil {
				return last, fmt.Errorf("render: %w", err)
			}
			if _, err := out.Write(line.Bytes()); err != nil {
				return last, fmt.Errorf("write: %w", err)
			}
			last = &entryRef{ts: evt.Ts, mts: evt.Mts, boot: evt.BootID}
		case control.RplyJournalErr:
			return last, serverError(body)
		case control.RplyBadReq:
			return last, errors.New("server rejected CmdJournalSubscribe (older slinit without follow support?)")
		default:
			return last, fmt.Errorf("unexpected reply type %d", typ)
		}
	}
}

// buildRequest converts parsed CLI options into the on-wire journal
// query. Keeps the wire encoding in one place so 2d (subscribe) can
// share it and slinit-journald's replay tool (Phase 3) has a single
// authoritative reference.
func buildRequest(opts options) control.JournalQueryRequest {
	// --user-unit is treated as an additional -u source when the
	// operator is in user mode. Merging into Units keeps the wire
	// filter simple; the client-side scope check already ensures we
	// dialled the right socket.
	units := wireUnits(opts)
	// Limit handling: when the request carries client-side filters
	// (Identifiers/ExcludeIdentifiers/GrepPattern) we deliberately
	// send the server Limit=0 so it returns the full match set. The
	// client then filters + applies the operator's -n. Sending Limit
	// to a daemon that doesn't understand the new filter fields
	// would trim BEFORE the filter runs, and -n 5 on `-t sshd` would
	// silently return zero events. See wireLimitFor.
	req := control.JournalQueryRequest{
		Units:              units,
		Since:              opts.since,
		Until:              opts.until,
		Limit:              wireLimitFor(opts),
		Identifiers:        opts.identifiers,
		ExcludeIdentifiers: opts.excludeIdentifiers,
		GrepPattern:        opts.grep,
		// Systemd's `-g` default is case-insensitive when the pattern
		// is all-lowercase, case-sensitive otherwise; we mirror that
		// unless the operator overrode with --case-sensitive[=BOOL].
		GrepInsensitive: shouldGrepInsensitive(opts),
		InvocationID:    opts.invocation,
		Namespace:       opts.namespace,
		// Only a resolved 32-hex boot-id becomes a filter. "" and
		// "0" are current-boot shorthands — passing them as a
		// filter would drop every event because no Event.BootID
		// equals them. resolveBootSpec has already rewritten -N
		// forms to concrete hex before this call.
		BootID: bootIDForFilter(opts.bootID),
		// FIELD=VALUE matches. A daemon older than 4.15.0 ignores
		// them: wireLimitFor and clientSideFilter cover that.
		Matches: opts.matches,
	}
	if opts.prioritySet {
		req.MinPriority = int(opts.priority)
		req.PrioritySet = true
		req.PriorityFrom = int(opts.priorityFrom)
	}
	if opts.kernelOnly {
		// -k is shorthand for --transport=kernel; keeping it in the
		// wire request means the server-side filter pushdown drops
		// non-kernel entries before they cross the socket. Note this
		// overrides any manual --transport if we ever add one later.
		req.Transports = []string{string(journal.TransportKernel)}
	}
	return req
}

// wireLimitFor returns the Limit value to send to the daemon. When
// the client is going to re-filter locally (any Group A filter is
// set) we send 0 (== "no cap") so the daemon returns the complete
// match set before we trim. Otherwise the daemon's -n trimming is
// authoritative.
func wireLimitFor(opts options) int {
	if len(opts.identifiers) > 0 || len(opts.excludeIdentifiers) > 0 ||
		opts.grep != "" || opts.invocation != "" || opts.namespace != "" ||
		len(opts.matches) > 0 || (opts.prioritySet && opts.priorityFrom > 0) {
		return 0
	}
	return opts.limit
}

// shouldGrepInsensitive implements systemd's --case-sensitive heuristic:
// explicit user override wins; otherwise pattern with any uppercase
// letter is case-sensitive, all-lowercase is case-insensitive.
func shouldGrepInsensitive(opts options) bool {
	if opts.grep == "" {
		return false
	}
	if opts.grepCaseSet {
		return !opts.grepCaseSensitive
	}
	for _, r := range opts.grep {
		if r >= 'A' && r <= 'Z' {
			return false
		}
	}
	return true
}

// clientSideFilter re-applies the wire-request's filter locally so
// filter dimensions the daemon doesn't understand (introduced in
// v2.1.6 — Identifiers, ExcludeIdentifiers, GrepPattern) still work
// against older daemons that ignore the unknown JSON keys. Cheap
// enough to run unconditionally: buffer + filter is O(N) either way
// and the pkg/journal Match function is trivial.
func clientSideFilter(events []*journal.Event, req control.JournalQueryRequest) []*journal.Event {
	if len(req.Identifiers) == 0 && len(req.ExcludeIdentifiers) == 0 &&
		req.GrepPattern == "" && req.InvocationID == "" && req.Namespace == "" &&
		len(req.Matches) == 0 && req.PriorityFrom == 0 {
		return events
	}
	filter := req.ToFilter()
	_ = filter.CompileGrep()    // validated by the daemon; on error Match compiles per event and matches nothing
	_ = filter.CompileMatches() // checked by parseArgs
	_ = filter.CompileUnits()   // checked by parseArgs
	_ = filter.CompileIdentifiers()
	kept := events[:0]
	for _, e := range events {
		if filter.Match(e) {
			kept = append(kept, e)
		}
	}
	return kept
}

// collectStream reads RplyJournalEntry packets from conn into a slice
// until it sees the terminator (RplyJournalDone or RplyJournalErr).
// Returns the events in the order the server sent them (chronological).
func collectStream(conn net.Conn) ([]*journal.Event, error) {
	var events []*journal.Event
	for {
		typ, body, err := control.ReadPacket(conn)
		if err != nil {
			return nil, fmt.Errorf("read reply: %w", err)
		}
		switch typ {
		case control.RplyJournalEntry:
			evt, err := journal.UnmarshalEvent(body)
			if err != nil {
				return nil, fmt.Errorf("decode entry: %w", err)
			}
			events = append(events, evt)
		case control.RplyJournalDone:
			return events, nil
		case control.RplyJournalErr:
			return nil, serverError(body)
		case control.RplyBadReq:
			return nil, errors.New("server rejected CmdJournalQuery (older slinit without journal support?)")
		default:
			return nil, fmt.Errorf("unexpected reply type %d", typ)
		}
	}
}

// renderOpts collects the display-side toggles from CLI options that
// each renderer needs to honor (--utc, --no-hostname, --truncate-newline,
// --no-full, --output-fields). Passed as a small value so we don't leak
// the full options struct into the render layer.
type renderOpts struct {
	utc             bool
	noHostname      bool
	truncateNewline bool
	noFull          bool
	all             bool             // -a/--all: print messages with control characters as logged
	outputFields    map[string]bool  // nil = all fields; non-empty = keep only these
	catalog         *catalog.Catalog // non-nil when -x/--catalog is on; augments short output
	// delta is the previous entry short-delta compared with; shared by
	// every copy of the options of one run.
	delta *deltaState
	// stamp, when set, replaces the timestamp renderShort formats.
	stamp string
	// color paints a message by its priority; grepRE is what is lit in it.
	color  bool
	grepRE *regexp.Regexp
}

// deltaState is what short-delta remembers of the entry before.
type deltaState struct {
	have bool
	mts  int64
	ts   int64
	boot string
}

// buildRenderOpts extracts the render-relevant subset of options. The
// outputFields slice is turned into a set for O(1) membership tests.
func buildRenderOpts(opts options) renderOpts {
	ro := renderOpts{
		delta:           &deltaState{},
		utc:             opts.utc,
		noHostname:      opts.noHostname,
		truncateNewline: opts.truncateNewline,
		noFull:          opts.noFull,
		all:             opts.allFields,
		color:           opts.color,
	}
	if opts.color && opts.grep != "" {
		pattern := opts.grep
		if shouldGrepInsensitive(opts) {
			pattern = "(?i)" + pattern
		}
		ro.grepRE, _ = regexp.Compile(pattern) // the query has refused a bad one
	}
	if len(opts.outputFields) > 0 {
		ro.outputFields = make(map[string]bool, len(opts.outputFields))
		for _, f := range opts.outputFields {
			ro.outputFields[f] = true
		}
	}
	if opts.catalog {
		if c, err := loadCatalog(opts); err == nil {
			ro.catalog = c
		}
		// Silent on load failure — --catalog augmentation is a
		// convenience; a missing/broken catalog file shouldn't sink
		// the whole query.
	}
	return ro
}

// catalogAugment returns the catalog body for e's MESSAGE_ID, or
// "" if -x is off or the ID isn't found. Called from short renderers
// to append the human-readable explanation on a second line.
func (ro renderOpts) catalogAugment(e *journal.Event) string {
	if ro.catalog == nil || e.Fields == nil {
		return ""
	}
	id := e.Fields["MESSAGE_ID"]
	if id == "" {
		return ""
	}
	entry := ro.catalog.Lookup(id)
	if entry == nil {
		return ""
	}
	return entry.Body
}

// keepField reports whether field name should be included given the
// active --output-fields filter. Empty filter means "keep all".
func (ro renderOpts) keepField(name string) bool {
	if ro.outputFields == nil {
		return true
	}
	return ro.outputFields[name]
}

// truncateMsg applies --truncate-newline (cut at first LF) and
// --no-full (ellipsize at ~256 chars, matching systemd's default
// column limit for short outputs). Order matters: newline first so
// we don't ellipsize a boring first line just because the tail was
// long.
func (ro renderOpts) truncateMsg(msg string) string {
	if ro.truncateNewline {
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
	}
	if ro.noFull {
		const cap = 256
		if len(msg) > cap {
			n := cap - 3
			for i := 0; i < utf8.UTFMax-1 && !utf8.RuneStart(msg[n]); i++ {
				n-- // not inside a character
			}
			msg = msg[:beforeMarks(msg, n)] + "..."
		}
	}
	return msg
}

// beforeMarks is where to cut msg so that a cut at n, the start of a
// character, takes no combining mark from the character it is on: before
// that one. A message of marks alone is cut at n.
func beforeMarks(msg string, n int) int {
	for i := n; i > 0; {
		if r, _ := utf8.DecodeRuneInString(msg[i:]); !unicode.In(r, unicode.Mn, unicode.Me) {
			return i
		}
		_, size := utf8.DecodeLastRuneInString(msg[:i])
		i -= size
	}
	return n
}

// displayMsg makes a message safe to print after a prefix `indent`
// columns wide. Whoever logged it chose its bytes: continuation lines
// are indented to the message column, as systemd does, so a newline
// cannot start what reads as another entry, and unless --all control
// characters (other than tab and newline), DEL, C1 controls and
// invalid UTF-8 are shown as \xNN escapes so they cannot drive the
// terminal. A negative indent leaves newlines as they are (cat).
func (ro renderOpts) displayMsg(msg string, indent int) string {
	if !ro.all {
		msg = util.EscapeControls(msg)
	}
	if indent >= 0 && strings.Contains(msg, "\n") {
		msg = strings.ReplaceAll(msg, "\n", "\n"+strings.Repeat(" ", indent))
	}
	return msg
}

// displayField is displayMsg for a field printed in a line's prefix
// (identifier, hostname, unit), which the sender may choose as freely
// as the message. A prefix has no continuation column, so a newline is
// escaped too.
func (ro renderOpts) displayField(s string) string {
	if ro.all {
		return s
	}
	return strings.ReplaceAll(util.EscapeControls(s), "\n", `\x0a`)
}

// render dispatches to the format-specific writer. Chosen over a
// map[format]func table because Go's method values allocate; a switch
// stays cheap and reads naturally.
func render(out io.Writer, f outputFormat, e *journal.Event, ro renderOpts) error {
	switch f {
	case fmtShort, fmtShortPrecise, fmtShortISO, fmtShortISOPrecise, fmtShortFull,
		fmtShortMonotonic, fmtShortBoottime, fmtShortDelta, fmtShortUnix, fmtWithUnit:
		e = displayEvent(e)
	}
	switch f {
	case fmtShort:
		return renderShort(out, e, timeShort, ro)
	case fmtShortPrecise:
		return renderShort(out, e, timeShortPrecise, ro)
	case fmtShortISO:
		return renderShort(out, e, timeISO, ro)
	case fmtShortISOPrecise:
		return renderShort(out, e, timeISOPrecise, ro)
	case fmtShortFull:
		return renderShort(out, e, timeFull, ro)
	case fmtShortMonotonic:
		// Monotonic clock reads e.Mts, not e.Ts. Route through a
		// dedicated path that swaps the timestamp source.
		return renderShortMonotonic(out, e, ro)
	case fmtShortBoottime:
		return renderShortBoottime(out, e, ro)
	case fmtShortDelta:
		return renderShortDelta(out, e, ro)
	case fmtShortUnix:
		return renderShort(out, e, timeUnix, ro)
	case fmtCat:
		return renderCat(out, e, ro)
	case fmtWithUnit:
		return renderWithUnit(out, e, ro)
	case fmtJSON:
		return renderJSON(out, ro.jsonView(e))
	case fmtJSONPretty:
		return renderJSONPretty(out, ro.jsonView(e))
	case fmtJSONSSE:
		return renderJSONSSE(out, ro.jsonView(e))
	case fmtJSONSeq:
		return renderJSONSeq(out, ro.jsonView(e))
	case fmtVerbose:
		return renderVerbose(out, e, ro)
	case fmtExport:
		return renderExport(out, e, ro)
	default:
		return fmt.Errorf("no renderer for format %q", f)
	}
}

// timeFormat picks the timestamp representation. systemd's "short"
// format is a fixed 15-char localtime "Jan 02 15:04:05"; short-iso is
// RFC3339 with numeric offset. The -precise / -full / -monotonic /
// -unix variants tune the same slot for higher precision, weekday
// visibility, or a different clock reference altogether.
type timeFormat int

const (
	timeShort        timeFormat = iota // "Jan 02 15:04:05"
	timeShortPrecise                   // "Jan 02 15:04:05.uuuuuu"
	timeISO                            // RFC3339: "2026-09-03T22:53:17+02:00"
	timeISOPrecise                     // RFC3339 + microseconds
	timeFull                           // "Wed 2026-09-03 22:53:17 CEST"
	timeMonotonic                      // "[    5.123456]" seconds since boot
	timeUnix                           // "1234567890.123456"
)

// formatTime turns a nanosecond Unix timestamp into the display string
// for the selected timeFormat, honoring --utc. mts is used only by
// timeMonotonic (which reads e.Mts, not e.Ts).
func formatTime(nsec int64, tf timeFormat, utc bool) string {
	t := time.Unix(0, nsec)
	if utc {
		t = t.UTC()
	}
	switch tf {
	case timeShortPrecise:
		return t.Format("Jan 02 15:04:05.000000")
	case timeISO:
		return t.Format(time.RFC3339)
	case timeISOPrecise:
		return t.Format("2006-01-02T15:04:05.000000Z07:00")
	case timeFull:
		// systemd's short-full: "Wed 2026-09-03 22:53:17 CEST"
		return t.Format("Mon 2006-01-02 15:04:05 MST")
	case timeUnix:
		// Unix seconds with 6-digit microsecond precision.
		return fmt.Sprintf("%d.%06d", nsec/int64(time.Second), (nsec%int64(time.Second))/int64(time.Microsecond))
	case timeMonotonic:
		// Same shape as dmesg / kernel log: "[    S.uuuuuu]".
		secs := nsec / int64(time.Second)
		micros := (nsec % int64(time.Second)) / int64(time.Microsecond)
		return fmt.Sprintf("[%5d.%06d]", secs, micros)
	default:
		return t.Format("Jan 02 15:04:05")
	}
}

// identOf resolves the display name shown in short/short-iso before
// the message: SyslogIdentifier wins, then Unit, then Comm, then a
// literal "unknown" — matches systemd's short-format identifier
// resolution.
func identOf(e *journal.Event) string {
	switch {
	case e.SyslogIdentifier != "":
		return e.SyslogIdentifier
	case e.Unit != "":
		return e.Unit
	case e.Comm != "":
		return e.Comm
	default:
		return "unknown"
	}
}

// renderShort produces "Mmm DD HH:MM:SS HOSTNAME UNIT[PID]: MSG" (or
// short-iso variant with RFC3339 timestamp). The [PID] block is
// omitted when Pid==0 so slinit-driver events don't carry a noisy
// "[1]" suffix on every line.
func renderShort(out io.Writer, e *journal.Event, tf timeFormat, ro renderOpts) error {
	stamp := func(e *journal.Event) string {
		if ro.stamp != "" {
			return ro.stamp
		}
		return formatTime(e.Ts, tf, ro.utc)
	}
	// Bracket display priority:
	//   1. SLINIT_TARGET_PID (subject service's live PID) — the
	//      operator wants "hello[478]:" not "hello[1]:".
	//   2. No bracket when the event is slinit-internal
	//      (Transport=driver/stdout) and no target PID exists —
	//      internal services and scripted services that already
	//      exited have PID <=0, and printing the emitter's PID=1
	//      instead would be misleading ("system-init[1]:" reads as
	//      if system-init ran as PID 1 which it did not).
	//   3. Fall back to _PID for external emitters (native, syslog,
	//      kernel-with-pid) where _PID IS the real source.
	pidPart := ""
	switch {
	case targetPIDOf(e) > 0:
		pidPart = fmt.Sprintf("[%d]", targetPIDOf(e))
	case e.Transport == journal.TransportDriver || e.Transport == journal.TransportStdout:
		// Slinit-internal event without a target PID → no bracket.
	case e.Pid > 0:
		pidPart = fmt.Sprintf("[%d]", e.Pid)
	case e.Fields[journal.SyslogPIDField] != "":
		// What was written to /dev/kmsg: the writer's word, as in
		// journalctl.
		pidPart = "[" + ro.displayField(e.Fields[journal.SyslogPIDField]) + "]"
	}
	var prefix string
	if ro.noHostname {
		prefix = fmt.Sprintf("%s %s%s: ", stamp(e), ro.displayField(identOf(e)), pidPart)
	} else {
		host := e.Hostname
		if host == "" {
			host = "-"
		}
		prefix = fmt.Sprintf("%s %s %s%s: ", stamp(e), ro.displayField(host), ro.displayField(identOf(e)), pidPart)
	}
	msg := ro.displayMsg(ro.truncateMsg(e.Msg), utf8.RuneCountInString(prefix))
	msg = ro.paintMsg(e.Prio, msg, utf8.RuneCountInString(prefix))
	if _, err := fmt.Fprintf(out, "%s%s\n", prefix, msg); err != nil {
		return err
	}
	writeCatalogAugment(out, ro, e)
	return nil
}

// writeCatalogAugment prints the catalog body under the event line
// when -x is set and a matching entry exists. Indent each body line
// so it visually parents to the event above. Matches systemd's
// two-space indent + `-- Subject:` header block.
func writeCatalogAugment(out io.Writer, ro renderOpts, e *journal.Event) {
	body := ro.catalogAugment(e)
	if body == "" {
		return
	}
	for _, line := range strings.Split(body, "\n") {
		fmt.Fprintf(out, "  %s\n", line)
	}
}

// targetPIDOf returns the SLINIT_TARGET_PID hint from an event's
// freeform Fields, or 0 when absent / malformed. Used by short-
// format renderers to display the subject service's PID instead of
// the emitter's.
func targetPIDOf(e *journal.Event) int {
	v, ok := e.Fields["SLINIT_TARGET_PID"]
	if !ok || v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0
	}
	return n
}

// renderCat prints just the message with a trailing newline, matching
// systemd's cat mode: the terminal-friendly form for feeding a pager
// or grep pipeline that shouldn't see timestamps. With --output-fields
// the values of those fields, one a line, in its place.
func renderCat(out io.Writer, e *journal.Event, ro renderOpts) error {
	if ro.outputFields != nil {
		var err error
		e.EachExportField(func(name, value string) {
			if value == "" || !ro.keepField(name) || err != nil {
				return
			}
			if name == "MESSAGE" {
				value = ro.truncateMsg(value)
			}
			_, err = fmt.Fprintln(out, ro.paintMsg(e.Prio, ro.displayMsg(value, -1), 0))
		})
		return err
	}
	_, err := fmt.Fprintln(out, ro.paintMsg(e.Prio, ro.displayMsg(ro.truncateMsg(e.Msg), -1), 0))
	return err
}

// renderJSON emits one JSON object per line, with the keys of the journal
// itself.
func renderJSON(out io.Writer, e *jsonEvent) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = out.Write(append(data, '\n'))
	return err
}

// jsonEvent is journal.Event as the JSON modes print it. The encoding in
// the journal leaves out a zero, which is a value in three fields: the
// emergency priority, and the user and the group ID of root. Here nil is
// the absent one.
type jsonEvent struct {
	Cursor           string            `json:"__CURSOR"`
	Ts               int64             `json:"ts"`
	Mts              int64             `json:"mts"`
	Bts              int64             `json:"bts,omitempty"`
	Msg              string            `json:"msg,omitempty"`
	Prio             *journal.Priority `json:"prio,omitempty"`
	Unit             string            `json:"unit,omitempty"`
	Namespace        string            `json:"namespace,omitempty"`
	SyslogIdentifier string            `json:"syslog_identifier,omitempty"`
	Fields           map[string]string `json:"fields,omitempty"`
	Transport        journal.Transport `json:"_transport,omitempty"`
	Pid              int               `json:"_pid,omitempty"`
	Uid              *int              `json:"_uid,omitempty"`
	Gid              *int              `json:"_gid,omitempty"`
	Comm             string            `json:"_comm,omitempty"`
	Exe              string            `json:"_exe,omitempty"`
	Cmdline          string            `json:"_cmdline,omitempty"`
	BootID           string            `json:"_boot_id,omitempty"`
	MachineID        string            `json:"_machine_id,omitempty"`
	Hostname         string            `json:"_hostname,omitempty"`
	UserUnit         string            `json:"_user_unit,omitempty"`
}

// jsonView is e as the JSON modes print it. Under --output-fields it has
// only the fields named, by the names -o export and -o verbose print
// them, besides the timestamps and the boot ID, which journalctl's JSON
// keeps whatever the list (__CURSOR, __REALTIME_TIMESTAMP, __MONOTONIC_TIMESTAMP,
// __BOOTTIME_TIMESTAMP if known, _BOOT_ID).
func (ro renderOpts) jsonView(e *journal.Event) *jsonEvent {
	v := &jsonEvent{
		Ts: e.Ts, Mts: e.Mts, Bts: e.Bts, Msg: e.Msg, Prio: &e.Prio, Unit: e.Unit,
		Namespace: e.Namespace, SyslogIdentifier: e.SyslogIdentifier,
		Fields: e.Fields, Transport: e.Transport, Pid: e.Pid,
		Comm: e.Comm, Exe: e.Exe, Cmdline: e.Cmdline,
		BootID: e.BootID, MachineID: e.MachineID, Hostname: e.Hostname, UserUnit: e.UserUnit,
	}
	v.Cursor = formatCursor(refOf(e))
	if n := e.UIDNum(); n >= 0 {
		v.Uid = &n
	}
	if n := e.GIDNum(); n >= 0 {
		v.Gid = &n
	}
	if ro.outputFields == nil {
		return v
	}
	drop := func(names ...string) bool {
		for _, n := range names {
			if ro.outputFields[n] {
				return false
			}
		}
		return true
	}
	if drop("_NAMESPACE") {
		v.Namespace = ""
	}
	if drop("MESSAGE") {
		v.Msg = ""
	}
	if drop("PRIORITY") {
		v.Prio = nil
	}
	if drop("SYSLOG_IDENTIFIER") {
		v.SyslogIdentifier = ""
	}
	if drop("_TRANSPORT", "TRANSPORT") {
		v.Transport = ""
	}
	if drop("_SLINIT_UNIT", "UNIT") {
		v.Unit = ""
	}
	if drop("_SLINIT_USER_UNIT") {
		v.UserUnit = ""
	}
	if drop("_PID") {
		v.Pid = 0
	}
	if drop("_UID") {
		v.Uid = nil
	}
	if drop("_GID") {
		v.Gid = nil
	}
	if drop("_COMM") {
		v.Comm = ""
	}
	if drop("_EXE") {
		v.Exe = ""
	}
	if drop("_CMDLINE") {
		v.Cmdline = ""
	}
	if drop("_HOSTNAME") {
		v.Hostname = ""
	}
	if drop("_MACHINE_ID") {
		v.MachineID = ""
	}
	v.Fields = nil
	for k, val := range e.Fields {
		if ro.outputFields[k] {
			if v.Fields == nil {
				v.Fields = make(map[string]string)
			}
			v.Fields[k] = val
		}
	}
	return v
}

// renderVerbose prints one field per line, prefixed with its name,
// mirroring systemd's verbose format. Field order is stable so diffs
// between two verbose dumps are meaningful. Empty fields are skipped
// so the output stays scannable on narrow terminals.
func renderVerbose(out io.Writer, e *journal.Event, ro renderOpts) error {
	// Timestamp header line — human-readable + machine-readable.
	fmt.Fprintf(out, "%s [%d.%09d]\n",
		formatTime(e.Ts, timeISO, ro.utc), e.Ts/1_000_000_000, e.Ts%1_000_000_000)
	// Whatever --output-fields says, as journalctl's verbose header has
	// the cursor. Escaped: the boot ID in it is the sender's.
	writeField(out, "__CURSOR", ro.displayMsg(formatCursor(refOf(e)), 4+len("__CURSOR")+1))
	writeFieldFiltered(out, ro, "TS_NSEC", strconv.FormatInt(e.Ts, 10))
	writeFieldFiltered(out, ro, "MTS_NSEC", strconv.FormatInt(e.Mts, 10))
	if e.Bts > 0 {
		writeFieldFiltered(out, ro, "BTS_NSEC", strconv.FormatInt(e.Bts, 10))
	}
	writeFieldFiltered(out, ro, "PRIORITY", e.Prio.String())
	writeFieldFiltered(out, ro, "TRANSPORT", string(e.Transport))
	writeFieldFiltered(out, ro, "UNIT", e.Unit)
	writeFieldFiltered(out, ro, "_SLINIT_USER_UNIT", e.UserUnit)
	writeFieldFiltered(out, ro, "SYSLOG_IDENTIFIER", e.SyslogIdentifier)
	if e.Pid > 0 {
		writeFieldFiltered(out, ro, "_PID", strconv.Itoa(e.Pid))
	}
	if uid := e.UIDNum(); uid >= 0 {
		writeFieldFiltered(out, ro, "_UID", strconv.Itoa(uid))
	}
	if gid := e.GIDNum(); gid >= 0 {
		writeFieldFiltered(out, ro, "_GID", strconv.Itoa(gid))
	}
	writeFieldFiltered(out, ro, "_COMM", e.Comm)
	writeFieldFiltered(out, ro, "_EXE", e.Exe)
	writeFieldFiltered(out, ro, "_CMDLINE", e.Cmdline)
	if !ro.noHostname {
		writeFieldFiltered(out, ro, "_HOSTNAME", e.Hostname)
	}
	writeFieldFiltered(out, ro, "_BOOT_ID", e.BootID)
	writeFieldFiltered(out, ro, "_MACHINE_ID", e.MachineID)
	writeFieldFiltered(out, ro, "_NAMESPACE", e.Namespace)
	writeFieldFiltered(out, ro, "MESSAGE", ro.truncateMsg(e.Msg))
	// Freeform fields last, sorted for deterministic output.
	for _, k := range sortedKeys(e.Fields) {
		writeFieldFiltered(out, ro, k, e.Fields[k])
	}
	fmt.Fprintln(out) // blank line between records
	return nil
}

// renderExport produces systemd's "export" format: one KEY=value per
// line, blank line separates events. Piped to systemd-journal-remote
// and equivalents for cross-host log forwarding, or fed into custom
// parsers that want a stable line-oriented text protocol without
// JSON overhead.
//
// Binary payloads (values containing a NUL or newline) are NOT
// supported in v1 — export format has a workaround (length-prefixed
// binary section) but slinit's Event schema doesn't emit binary
// values anywhere, so we skip the escape until it's actually needed.
func renderExport(out io.Writer, e *journal.Event, ro renderOpts) error {
	// Timestamps + core. The cursor is first, as in journalctl's.
	fmt.Fprintf(out, "__CURSOR=%s\n", formatCursor(refOf(e)))
	fmt.Fprintf(out, "__REALTIME_TIMESTAMP=%d\n", e.Ts/1000) // us
	fmt.Fprintf(out, "__MONOTONIC_TIMESTAMP=%d\n", e.Mts/1000)
	if e.Bts > 0 { // optional: not known for an entry written before it was recorded
		fmt.Fprintf(out, "__BOOTTIME_TIMESTAMP=%d\n", e.Bts/1000)
	}
	// The fields come from the accessor FIELD=VALUE matches use, so
	// what export prints is what a match finds. Freeform fields last,
	// sorted, as renderVerbose prints them.
	e.EachExportField(func(name, value string) {
		switch name {
		case "MESSAGE":
			value = ro.truncateMsg(value)
		case "_HOSTNAME":
			if ro.noHostname {
				return
			}
		case "_BOOT_ID":
			// Kept whatever --output-fields says, as by journalctl.
			writeExportField(out, name, value)
			return
		}
		writeExportFieldFiltered(out, ro, name, value)
	})
	_, err := fmt.Fprintln(out) // blank line between events
	return err
}

// renderShortDelta is short-monotonic with the time since the previous
// entry after the stamp, as journalctl's short-delta: "<    0.000123 >".
// The difference of the monotonic stamps is exact within one boot; across
// boots the wall clock's is shown, marked with a *. The first entry has
// no delta, so its column is blank.
func renderShortDelta(out io.Writer, e *journal.Event, ro renderOpts) error {
	stamp := fmt.Sprintf("[%5d.%06d", e.Mts/int64(time.Second), e.Mts%int64(time.Second)/int64(time.Microsecond))
	if d := ro.delta; d != nil {
		switch {
		case !d.have:
			stamp += fmt.Sprintf("%16s", "")
		default:
			delta, mark := e.Mts-d.mts, " "
			if e.BootID != d.boot {
				delta, mark = e.Ts-d.ts, "*"
			}
			if delta < 0 {
				delta = 0
			}
			stamp += fmt.Sprintf(" <%5d.%06d%s>", delta/int64(time.Second), delta%int64(time.Second)/int64(time.Microsecond), mark)
		}
		d.have, d.mts, d.ts, d.boot = true, e.Mts, e.Ts, e.BootID
	} else {
		stamp += fmt.Sprintf("%16s", "")
	}
	ro.stamp = stamp + "]"
	return renderShort(out, e, timeMonotonic, ro)
}

// renderShortMonotonic prints "[    S.uuuuuu] IDENT[PID]: MSG" — the
// short format with a monotonic-clock timestamp instead of wall-clock.
// Reads e.Mts (monotonic ns since boot), not e.Ts. Useful when the
// wall clock is unreliable (VMs without RTC, containers with fake
// time) but boot-relative ordering is meaningful.
func renderShortMonotonic(out io.Writer, e *journal.Event, ro renderOpts) error {
	// Reuse renderShort's identifier + bracket logic by constructing
	// a fake event with e.Ts replaced by e.Mts. Cheaper than
	// duplicating the whole renderShort body just to swap one field.
	shadow := *e
	shadow.Ts = e.Mts
	return renderShort(out, &shadow, timeMonotonic, ro)
}

// displayEvent is e with the times a person reads. A kernel record is
// stored with the time journald read it, which keeps the journal in
// the order it was written, and carries the kernel's own timestamp in
// SOURCE_MONOTONIC_TIMESTAMP / SOURCE_BOOTTIME_TIMESTAMP (the one of
// the clock it appears to be in, after a suspend): the boot's backlog,
// read at start-up, is shown with the time it was logged. The
// timestamp of the other clocks is the entry's own, moved by the
// difference between the source and the entry in the clock that is
// known, CLOCK_BOOTTIME first. An entry without a boottime was written
// before the field was recorded, when kernel timestamps were not
// recorded at all, and is shown as stored.
func displayEvent(e *journal.Event) *journal.Event {
	if e.Transport != journal.TransportKernel || e.Bts <= 0 || len(e.Fields) == 0 {
		return e
	}
	usec := func(name string) (int64, bool) {
		v, err := strconv.ParseInt(e.Fields[name], 10, 64)
		return v * 1000, err == nil && v >= 0 && v < math.MaxInt64/1000
	}
	srcMono, hasMono := usec(journal.SourceMonotonicField)
	srcBoot, hasBoot := usec(journal.SourceBoottimeField)
	if !hasMono && !hasBoot {
		return e
	}
	d := *e
	// A mapped time that is out of range (before the clock started, or
	// later than the record was read) is not used.
	mapped := func(clockNow, header int64, have bool, src int64) (int64, bool) {
		v := clockNow + (src - header)
		return v, have && v > 0 && v <= clockNow
	}
	switch {
	case hasMono:
		d.Mts = srcMono
	case hasBoot:
		if v, ok := mapped(e.Mts, e.Bts, true, srcBoot); ok {
			d.Mts = v
		}
	}
	switch {
	case hasBoot:
		d.Bts = srcBoot
	case hasMono:
		if v, ok := mapped(e.Bts, e.Mts, true, srcMono); ok {
			d.Bts = v
		}
	}
	switch {
	case hasBoot:
		if v, ok := mapped(e.Ts, e.Bts, true, srcBoot); ok {
			d.Ts = v
		}
	case hasMono:
		if v, ok := mapped(e.Ts, e.Mts, true, srcMono); ok {
			d.Ts = v
		}
	}
	return &d
}

// renderShortBoottime is short-monotonic with CLOCK_BOOTTIME, which
// counts the time the machine was suspended. An entry that does not
// carry one (written before it was recorded) is not shown, as
// journalctl -o short-boottime does not show it: 0 would put it at the
// start of the boot, and the monotonic time would be a wrong answer.
func renderShortBoottime(out io.Writer, e *journal.Event, ro renderOpts) error {
	if e.Bts <= 0 {
		return nil
	}
	shadow := *e
	shadow.Ts = e.Bts
	return renderShort(out, &shadow, timeMonotonic, ro)
}

// renderWithUnit produces short-format output with an explicit "unit:"
// prefix so multi-unit dumps stay unambiguous when a single log line
// could belong to any of several services. Mirrors systemd's
// with-unit format.
func renderWithUnit(out io.Writer, e *journal.Event, ro renderOpts) error {
	unit := e.Unit
	if unit == "" {
		unit = identOf(e)
	}
	// Emit the same identifying prefix short would produce, then
	// suffix it with "unit=NAME:" for disambiguation.
	prefix := fmt.Sprintf("%s unit=%s ", formatTime(e.Ts, timeShort, ro.utc), ro.displayField(unit))
	// Now delegate the message + identifier/pid rendering to a
	// pared-down inline path (can't call renderShort without
	// double-timestamping).
	ident := ro.displayField(identOf(e))
	pid := shortDisplayPID(e)
	if pid > 0 {
		prefix += fmt.Sprintf("%s[%d]: ", ident, pid)
	} else if said := e.Fields[journal.SyslogPIDField]; said != "" {
		prefix += fmt.Sprintf("%s[%s]: ", ident, ro.displayField(said)) // as renderShort
	} else {
		prefix += fmt.Sprintf("%s: ", ident)
	}
	msg := ro.displayMsg(ro.truncateMsg(e.Msg), utf8.RuneCountInString(prefix))
	msg = ro.paintMsg(e.Prio, msg, utf8.RuneCountInString(prefix))
	if _, err := fmt.Fprintf(out, "%s%s\n", prefix, msg); err != nil {
		return err
	}
	return nil
}

// renderJSONPretty is renderJSON with json.MarshalIndent — two-space
// indent, one field per line. Matches systemd's json-pretty layout
// closely enough that jq / diffing tools produce identical results.
func renderJSONPretty(out io.Writer, e *jsonEvent) error {
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	_, err = out.Write(append(data, '\n'))
	return err
}

// renderJSONSSE emits Server-Sent Events framing: each event becomes
// one "data: <json>\n\n" record. HTTP/SSE consumers (browser
// EventSource, kubernetes-style watch endpoints) parse this directly.
// The exact framing is defined by the W3C SSE spec — a single data:
// line per JSON, followed by a blank line as the record delimiter.
func renderJSONSSE(out io.Writer, e *jsonEvent) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "data: %s\n\n", data)
	return err
}

// renderJSONSeq emits RFC 7464 JSON Text Sequences: each record is
// framed by a leading RS (0x1E) byte and a trailing LF. This is the
// wire format `curl --output-format=json-seq` and jq --seq speak, so
// operators piping slinit-journalctl output into those tools get a
// non-ambiguous stream even when a JSON value contains embedded
// newlines.
func renderJSONSeq(out io.Writer, e *jsonEvent) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := out.Write([]byte{0x1e}); err != nil {
		return err
	}
	_, err = out.Write(append(data, '\n'))
	return err
}

// shortDisplayPID replicates renderShort's PID selection so
// renderWithUnit stays byte-identical in the [PID] slot.
func shortDisplayPID(e *journal.Event) int {
	if v, ok := e.Fields["SLINIT_TARGET_PID"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return e.Pid
}

// writeExportField writes "KEY=value\n" only when value is non-empty.
// systemd's export format allows empty-value lines (KEY=) but slinit's
// convention (matching renderVerbose) is to skip them for readability.
//
// A value holding a newline or another control character, or invalid
// UTF-8, is written in the export format's binary form: the key, a
// newline, the value's length as a little-endian 64-bit integer, the
// value, a newline. Written as KEY=value, a multi-line MESSAGE split
// the entry, and its later lines were read as fields of their own.
func writeExportField(out io.Writer, key, value string) {
	if value == "" {
		return
	}
	if !exportPrintable(value) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(len(value)))
		fmt.Fprintf(out, "%s\n%s%s\n", key, n[:], value)
		return
	}
	fmt.Fprintf(out, "%s=%s\n", key, value)
}

// exportPrintable reports whether value can be written as KEY=value in
// the export format: valid UTF-8 with no C0 or C1 control character or
// DEL, as systemd decides.
func exportPrintable(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

// writeExportFieldFiltered is the --output-fields-aware sibling of
// writeExportField. Field is emitted only when both non-empty AND
// present in the active fields set (or set is nil = keep all).
func writeExportFieldFiltered(out io.Writer, ro renderOpts, key, value string) {
	if !ro.keepField(key) {
		return
	}
	writeExportField(out, key, value)
}

// writeField prints "    KEY=value" only when the value is non-empty
// — keeps the verbose renderer scannable by dropping unset fields.
func writeField(out io.Writer, name, value string) {
	if value == "" {
		return
	}
	fmt.Fprintf(out, "    %s=%s\n", name, value)
}

// writeFieldFiltered is the --output-fields-aware sibling of
// writeField. Same emit-only-if-nonempty semantics, plus the extra
// membership gate.
func writeFieldFiltered(out io.Writer, ro renderOpts, name, value string) {
	if !ro.keepField(name) {
		return
	}
	// Values are the sender's, as the message is: escaped, and a
	// continuation indented past "    NAME=" so it cannot pass for
	// another field.
	writeField(out, name, ro.displayMsg(value, 4+len(name)+1))
}

// sortedKeys returns the keys of a string map in stable ascending
// order. Used by renderVerbose so field iteration is deterministic
// across runs — makes diffing two dumps meaningful.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Simple insertion sort — the map is bounded by MaxFields (64)
	// so quadratic behaviour is fine and we avoid the sort package
	// import.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j-1] > keys[j]; j-- {
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
	return keys
}

// printHelp writes the flag reference. Kept in one place so `-h`,
// `--help`, and any generated man page share the same source.
func printHelp(out io.Writer) {
	fmt.Fprint(out, `Usage: slinit-journalctl [flags] [MATCHES...]

Query the slinit journal ring buffer via the control socket.

Short options bundle (-xeu UNIT) and take an attached argument (-ocat).

Matches:
  FIELD=VALUE                 Keep entries whose FIELD is VALUE, as -o export
                              prints it (_PID=1234, _UID=1000, _COMM=sshd,
                              PRIORITY=3, _TRANSPORT=kernel). Different
                              fields AND, the same field ORs
  +                           Between matches: either side (OR)
  /PATH                       An executable: _EXE=PATH; a script: _COMM=NAME

Flags:
  -n, --lines=N|all|+N        Show only the last N matching events (0 and all = all; +N = the first N)
      --no-legend             Accepted for parity with --list-boots
      --no-tail               Show all matches (inverse of default -n heuristic)
  -o, --output=FMT            Output format:
                              short (default), short-precise, short-iso,
                              short-iso-precise, short-full, short-monotonic, short-boottime, short-delta,
                              short-unix, cat, with-unit,
                              json, json-pretty, json-sse, json-seq,
                              verbose, export
      --output-fields=A,B,C   Restrict verbose/export/JSON to these field keys
  -u, --unit=NAME             Filter by service unit (repeatable — OR-set)
  -U, --user-unit=NAME        Filter by user-scope unit (also forces --user)
  -t, --identifier=IDENT      Include events with matching SYSLOG_IDENTIFIER (shell pattern, repeatable)
  -T, --exclude-identifier=I  Drop events with matching SYSLOG_IDENTIFIER (shell pattern, repeatable)
      --facility=NAME|N       Keep entries of these syslog facilities (comma-separated;
                              "help" lists the names)
  -g, --grep=PATTERN          RE2 regex on MESSAGE; default case-insensitive if pattern is all-lowercase
      --case-sensitive[=BOOL] Override the case heuristic used by -g
  -p, --priority=LVL          Keep only events at LVL or more urgent (0..7 or emerg..debug)
                              or, as FROM..TO, the levels between the two
  -S, --since=TIME            Keep only events at or after TIME
      --until=TIME            Keep only events at or before TIME (no short form:
                              -U is --user-unit here)
  -r, --reverse               Print newest first (ignored under -f)
  -f, --follow                Stream new events as they arrive (Ctrl-C to stop)
  -k, --dmesg                 Show only kernel (kmsg) events
  -m, --merge                 Accept for parity; no-op on single-source setups
      --list-boots            List boot IDs the journal buffer covers and exit (-n, -r apply)
  -b, --boot [ID]             Restrict to a boot (empty or "0" = current, -N = N-th before it, N = N-th
                              from the oldest, a full hex ID, also with +N or -N after it);
                              "all" = every boot on disk
      --this-boot             Alias for --boot=0
  -c, --cursor=TOKEN          Resume at cursor (inclusive)
      --after-cursor=TOKEN    Resume strictly after cursor (exclusive)
      --cursor-file=FILE      Load cursor from FILE at start, persist updated cursor at end
      --show-cursor           Print "-- cursor: s=..;b=.." line after output
  -i, --file=PATH             Read a journal file (binary or JSONL; magic-detected; .gz auto-decompress)
                              Several, or a shell pattern, are read as one journal
  -D, --directory=DIR         Iterate every *.jsonl / *.jsonl.gz / *.slj under DIR
      --root=PATH             Prefix applied to filesystem paths (--directory, --disk-usage default)
      --verify                Walk FSS TAG chain on --file (binary only); needs --fss-key
      --fss-key=PATH          FSS key file for --verify (default /etc/slinit/journal-key)

  Display modifiers:
  -W, --no-hostname           Drop hostname column from short outputs
      --utc                   Render timestamps in UTC instead of local
      --truncate-newline      Cut MESSAGE at the first newline
      --no-full               Ellipsize long fields (~256 chars)
  -l, --full                  Show full fields (default)
  -a, --all                   Show all field values without ellipsizing
  -e, --pager-end             Accepted for parity; no pager currently invoked
      --no-pager              Accepted for parity; slinit never invokes a pager
  -q, --quiet                 Suppress info messages (empty file etc.)

  Introspection (short-circuit — no event stream):
  -F, --field=NAME            Print distinct values seen for NAME across events
  -N, --fields                Print the field names: the known ones, then the others in use
      --header                Print journal file / buffer header metadata
      --disk-usage            Print total bytes across on-disk journals
  -I                          Query only the latest invocation of -u UNIT
                              (mutually exclusive with --invocation=ID)

  Machine target (systemd-nspawn integration):
  -M, --machine=CONTAINER     Query a registered container's journal (see
                              slinit-machinectl)

  Maintenance (short-circuit — talks to slinit-journald via signals):
      --sync                  Force fsync via SIGUSR1 to daemon
                              (falls back to walking journal dir if no daemon)
      --rotate                Force rotation via SIGUSR2 (daemon required);
                              with --vacuum-*, vacuum after it
      --vacuum-size=SIZE      Prune rotated files until total on-disk ≤ SIZE
                              (bytes; K/M/G/T suffix accepted)
      --vacuum-files=N        Keep only the most recent N archived files
      --vacuum-time=TIME      Drop files older than TIME (s/m/h/d/w/M/y)
      --pid-file=PATH         Override /run/slinit-journald.pid lookup path
      --flush                 Migrate volatile /run journal → persistent
                              /var (via admin socket). Daemon required.
      --relinquish-var        Close persistent sink, reopen at volatile —
                              call before umount /var.
      --smart-relinquish-var  --relinquish-var only when /var is a separate
                              mountpoint.

  Journal namespaces:
      --namespace=NS          Filter events by their Namespace tag; when
                              set, wireLimit switches to client-side -n so
                              small limits still surface matching events
      --list-namespaces       List namespaces detected via
                              /var/log/slinit-journal.* and
                              /run/slinit-journal.* dirs

  Disk image dissection (requires root):
      --image=PATH            Attach the image via losetup(8), mount ro,
                              locate the journal dir (var/log/slinit-
                              journal or run/slinit-journal), query it,
                              detach on exit
      --image-policy=POLICY   loose (default) | strict | full colon-
                              separated systemd form (read, not
                              enforced). strict refuses an image with a
                              LUKS/LVM/verity partition

  FSS (Forward-Secure Sealing):
      --setup-keys            Mint a fresh sealing key; save to --fss-key
                              (default /etc/slinit/journal-key); print the
                              verification token for out-of-band sharing
      --force                 Allow --setup-keys to overwrite an existing
                              key file (invalidates prior TAG chains)
      --verify-key=TOKEN      Inline verification token (alternative to
                              --fss-key file)
      --interval=DUR          Epoch duration for --setup-keys (default 15m)
      --synchronize-on-exit[=BOOL]
                              Accepted for parity with systemd; slinit
                              always fsyncs on Close so this is a no-op

  Catalog:
  -x, --catalog               Augment MESSAGE with catalog entry text
                              (matches on the event's MESSAGE_ID field)
      --dump-catalog          Dump all catalog entries as text
      --list-catalog          List every catalog MESSAGE_ID, sorted
      --update-catalog        Rescan /usr/share/slinit-catalog + friends,
                              rebuild the compiled cache

  Invocation tracking:
      --invocation=UUID       Filter events by SLINIT_INVOCATION_ID; with -u UNIT also
                              0 = its latest, -N = N-th before it, N = N-th from the
                              oldest, or UUID+N / UUID-N
      --list-invocations      With -u UNIT: list every invocation seen (-n, -r apply),
                              one row per (id + first..last timestamp)

  Connection:
      --socket-path=P         Override the control socket path
      --system                Force system-mode socket (/run/slinit.socket)
      --user                  Force user-mode socket ($XDG_RUNTIME_DIR/slinitctl)
      --version               Print version and exit
  -h, --help                  Show this help

Time formats for --since/--until (systemd.time(7)):
  now | today | yesterday | tomorrow
  YYYY-MM-DD[ HH:MM[:SS]]      local time (also with T; a weekday before; after,
                               a zone: Z, +02:00, UTC, EET, Europe/Bucharest)
  HH:MM[:SS]                   that time today
  RFC3339                      2026-07-31T12:00:00Z or with numeric offset
  @SECONDS                     since the epoch
  -SPAN | "SPAN ago"           before now ("-1h30min", "1 hour ago", "10 min ago")
  +SPAN | "SPAN left"          after now

Output formats:
  short       "Jan 02 15:04:05 host unit[pid]: msg" (syslog-style, default)
  short-iso   Same as short but with RFC3339 timestamp
  cat         Just the message text (feed to grep / less)
  json        One raw JSON object per event (feed to jq)
  verbose     Multi-line dump of every field (systemd-style)
  export      systemd export format (KEY=value lines, blank between events)

Wire path: slinit-journalctl → CmdJournalQuery over /run/slinit.socket
  → RplyJournalEntry* + RplyJournalDone.
`)
}

// lookupMachine resolves -M's registry entry and refuses one whose PID
// no longer names the registered container: /proc/PID/root of whatever
// has the PID now would be read as the container's root, and a reused
// PID of a host process showed the host's journal as the container's.
func lookupMachine(name string) (*machine.Machine, error) {
	m, err := machine.Lookup(name)
	if err != nil {
		return nil, fmt.Errorf("-M %s: %w", name, err)
	}
	if m == nil {
		return nil, fmt.Errorf("-M %s: no such machine registered under %s", name, machine.Dir())
	}
	if err := checkMachine(m); err != nil {
		return nil, err
	}
	return m, nil
}

// machineAnswerTimeout is how long a container's init may take to answer
// the first request. Tests shorten it.
var machineAnswerTimeout = 10 * time.Second

// dialControl connects to the control socket at sockPath. With -M it also
// waits for a first answer: the kernel accepts a connection to an init that
// is stopped or frozen, and the query then waited for ever. Only that answer
// has a time limit, as a --follow may rightly be silent for long.
func dialControl(opts options, sockPath string) (net.Conn, error) {
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", sockPath, err)
	}
	if opts.machineTarget == "" {
		return conn, nil
	}
	_ = conn.SetDeadline(time.Now().Add(machineAnswerTimeout))
	if err = control.WritePacket(conn, control.CmdQueryVersion, nil); err == nil {
		_, _, err = control.ReadPacket(conn)
	}
	if err == nil {
		err = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		conn.Close()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, fmt.Errorf("-M %s: the container's init did not answer within %v (is it stopped or frozen?)",
				opts.machineTarget, machineAnswerTimeout)
		}
		return nil, fmt.Errorf("-M %s: control socket: %w", opts.machineTarget, err)
	}
	return conn, nil
}

// checkMachine succeeds only when m's PID is still the registered
// process, or is the live PID of an entry an older slinit wrote, which
// records no start time to check it by.
func checkMachine(m *machine.Machine) error {
	switch m.State() {
	case machine.StateAlive, machine.StateLegacy:
		return nil
	case machine.StateReused:
		return fmt.Errorf("-M %s: registered PID %d now belongs to another process (stale registration)", m.Name, m.PID)
	case machine.StateUnknown:
		return fmt.Errorf("-M %s: cannot verify that PID %d is still the registered container", m.Name, m.PID)
	}
	return fmt.Errorf("-M %s: registered PID %d is not alive (stale registration?)", m.Name, m.PID)
}
