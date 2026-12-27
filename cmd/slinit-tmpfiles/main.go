// slinit-tmpfiles applies systemd-tmpfiles.d(5) directives at boot.
// Reads /usr/lib/tmpfiles.d/*.conf, /usr/local/lib/tmpfiles.d/*.conf,
// /run/tmpfiles.d/*.conf, and /etc/tmpfiles.d/*.conf; for the same file
// name /etc overrides /run overrides /usr/local/lib overrides /usr/lib
// (systemd precedence). Only a subset of the systemd directive set is
// implemented — the ones actually used to bootstrap /run and /var
// on real distros:
//
//	f  create a file if missing (chmod, chown), writing Argument
//	F  create/truncate a file, writing Argument
//	d  create a directory
//	D  create a directory, wipe contents
//	L  create a symlink (respects Argument as target)
//	w  write a value to a file (sysctl-style; overwrites)
//	r  remove a file if it exists
//	R  remove a directory tree if it exists
//	z  chown/chmod existing path (non-recursive)
//	Z  chown/chmod existing tree (recursive)
//	e  chown/chmod an existing directory
//	v/q/Q  create a directory (no subvolumes)
//	C  copy a file or tree (from /usr/share/factory by default)
//	x/X  leave a path out of --remove's and --clean's walk
//	p/c/b  make a FIFO, character or block device node
//	h/H  set file attributes (chattr)
//	a/A  set POSIX ACLs (setfacl)
//	t/T  set extended attributes
//	k/K  set file capabilities
//
// with the type modifiers (- + ~ ! = $; ^ skips), the ~ and : column
// prefixes, the specifiers (extra.go) and globs (glob.go; r and R keep
// their path literal). Not implemented: btrfs subvolumes.
//
// The bare slinit-tmpfiles applies every line in order. systemd's
// --create and --remove split it: --remove removes r and R paths and
// empties D directories, --create does the rest (D as d), and with both
// every removal runs before any creation. --clean (clean.go) removes
// what is older than a line's Age, between the two.
package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/internal/confdir"
	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
	"golang.org/x/sys/unix"
)

// defaultDirs is in ascending precedence: for the same file name a
// later directory overrides an earlier one (/etc > /run > /usr/lib).
var defaultDirs = []string{
	"/usr/lib/tmpfiles.d",
	"/usr/local/lib/tmpfiles.d",
	"/run/tmpfiles.d",
	"/etc/tmpfiles.d",
}

type entry struct {
	kind string // one-char type
	path string
	mode uint32
	uid  int
	gid  int
	arg  string
	// Type modifiers (tmpfiles.d(5)). boot is '!', applied always, as
	// this tool runs at boot. allowFail is '-': a failure is reported but
	// not counted. plus is '+' (f+ truncates, w+ appends, L+ replaces).
	// cred is '^': the argument names a credential, read from
	// $CREDENTIALS_DIRECTORY; credMissing: it was not passed, and the
	// line is skipped. ignoreMissing is '?' (L only):
	// skip the line when the link's target does not exist.
	boot, allowFail, plus, cred, ignoreMissing bool
	credMissing                                bool

	// purge is '$': --purge removes the path. purgePass marks a line in
	// that pass. emptySpec: a specifier in the path expanded to nothing,
	// so a line that removes is refused (refusesRemoval).
	purge, purgePass, emptySpec bool

	// modeReduced: --graceful left an unknown owner out, and with it the
	// setuid, setgid and sticky bits.
	modeReduced bool

	// emptyColumn: a column was an empty quoted word, which parseFile
	// warns about.
	emptyColumn bool

	// keepMode: z/Z/e with no Mode — leave the mode as it is. uid and gid
	// say the same with -1.
	keepMode bool
	modeSet  bool // a Mode was given (C applies it after copying)
	// modeDefault, uidDefault and gidDefault: the line left that column
	// out ("-" or missing), and the default applies only to an inode the
	// line creates; one already there keeps its own.
	modeDefault, uidDefault, gidDefault bool
	// xargs are t/T's NAME=VALUE arguments, one per field of the line
	// (quotes keep spaces in a value), unescaped and specifier-expanded.
	xargs []string
	// Column prefixes: a Mode of ~MODE is masked by the existing inode's
	// bits (maskMode); :MODE, :USER and :GROUP apply only to an inode
	// this run creates.
	maskMode, modeOnCreate, uidOnCreate, gidOnCreate bool
	// removePass: a D or R line in --remove's pass, which removes what
	// is in the directory as systemd's dir_cleanup does (remove.go); D
	// neither creates nor adjusts it then.
	removePass bool
	// age is the Age column as written ("" for none); cleanPass marks a
	// line in --clean's pass (clean.go).
	age       string
	cleanPass bool
	// keep, with removePass: a path inside the directory another line
	// names, which the removal leaves alone.
	keep func(path string) bool
}

// forExisting is e as it applies to an inode that was already there: the
// :-prefixed columns drop out and a ~MODE is masked by the old mode.
//
// A column the line left out ("-" or missing) is not applied to an
// existing inode either, as systemd-tmpfiles sets only mode_set/uid_set
// values: d /var/lib/foo used to chmod an existing directory to 0755 and
// chown it to root:root on every run, taking a service's own directory
// back from it at each boot.
func (e entry) forExisting(old uint32) entry {
	if e.modeOnCreate || e.modeDefault {
		e.keepMode = true
	}
	if e.uidOnCreate || e.uidDefault {
		e.uid = -1
	}
	if e.gidOnCreate || e.gidDefault {
		e.gid = -1
	}
	if e.maskMode && !e.keepMode {
		e.mode = maskedMode(e.mode, old)
	}
	return e
}

// maskedMode is tmpfiles.d(5)'s ~MODE: a class of bits (read, write,
// execute) the old mode has nowhere is removed from the new one, and the
// sticky, setuid and setgid bits are kept only on a directory.
func maskedMode(m, old uint32) uint32 {
	for _, class := range []uint32{0o444, 0o222, 0o111} {
		if old&class == 0 {
			m &^= class
		}
	}
	if old&unix.S_IFMT != unix.S_IFDIR {
		m &^= 0o7000
	}
	return m
}

// errSkipped is a line this tool does not act on, reported as skipped
// rather than as a failure.
type errSkipped struct{ why string }

func (e errSkipped) Error() string { return e.why }

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-tmpfiles version %s\n", version)
		return
	}
	// As systemd-tmpfiles: the missing parents of a line are made 0755
	// whatever umask the caller has (each line's own inode gets its mode
	// set explicitly).
	syscall.Umask(0o022)
	var dirsFlag string
	flag.StringVar(&dirsFlag, "dirs", "",
		"comma-separated tmpfiles.d directories, lowest precedence first (defaults to /usr/lib+/usr/local/lib+/run+/etc/tmpfiles.d)")
	dryRun := flag.Bool("dry-run", false, "print actions without applying them")
	flag.BoolVar(dryRun, "n", false, "the same as --dry-run")
	catConfig := flag.Bool("cat-config", false, "print the configuration files in effect and exit")
	tldr := flag.Bool("tldr", false, "as --cat-config, without comments and empty lines")
	// systemd-tmpfiles' own form, for package scripts: --create [--boot]
	// [CONFIG...]. In it, as there, a line marked ! applies only with
	// --boot; the bare slinit form applies every line, as before.
	create := flag.Bool("create", false, "systemd-tmpfiles form: create and adjust (lines marked ! only with --boot)")
	boot := flag.Bool("boot", false, "with --create, also apply the lines marked !")
	remove := flag.Bool("remove", false, "systemd-tmpfiles form: remove (r, R) and empty D directories (lines marked ! only with --boot)")
	purge := flag.Bool("purge", false, "systemd-tmpfiles form: remove what the lines marked $ create; needs a configuration file named")
	clean := flag.Bool("clean", false, "systemd-tmpfiles form: remove what is older than a line's Age below its directory")
	inline := flag.Bool("inline", false, "the arguments are configuration lines")
	replace := flag.String("replace", "", "read all configuration, what is given standing in for this file")
	flag.BoolVar(&graceful, "graceful", false, "leave out an owner that does not exist instead of failing the line")
	noAPI := flag.Bool("E", false, "skip paths under /dev, /proc, /run and /sys")
	var prefixes, excludes multiFlag
	flag.Var(&prefixes, "prefix", "only paths under this prefix (repeatable)")
	flag.Var(&excludes, "exclude-prefix", "skip paths under this prefix (repeatable)")
	flag.Parse()
	dryWalk = *dryRun
	skipBoot := (*create || *remove || *clean || *purge) && !*boot
	if *boot && !*create && !*remove && !*clean && !*purge {
		fmt.Fprintln(os.Stderr, "slinit-tmpfiles: --boot goes with --create, --remove, --clean or --purge")
		os.Exit(2)
	}
	// Refused as systemd does, for safety: with the default directories
	// the lines of every installed package would be purged.
	if *purge && flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "slinit-tmpfiles: --purge needs a configuration file named, not the default directories")
		os.Exit(2)
	}
	if (*inline || *replace != "") && flag.NArg() == 0 && !*catConfig && !*tldr {
		fmt.Fprintln(os.Stderr, "slinit-tmpfiles: --inline and --replace need configuration after them")
		os.Exit(2)
	}
	if *replace != "" && (!filepath.IsAbs(*replace) || !strings.HasSuffix(*replace, ".conf")) {
		fmt.Fprintf(os.Stderr, "slinit-tmpfiles: --replace=%s: want an absolute path that ends in .conf\n", *replace)
		os.Exit(2)
	}
	// --replace reads the configuration of every package, which is what
	// --purge is refused for without a file named. systemd takes both.
	if *purge && *replace != "" {
		fmt.Fprintln(os.Stderr, "slinit-tmpfiles: --purge does not go with --replace, which reads all configuration")
		os.Exit(2)
	}
	if *noAPI {
		excludes = append(excludes, "/dev", "/proc", "/run", "/sys")
	}
	// Go's flag parsing stops at the first argument that is not an
	// option; one after a configuration file would be taken for another
	// file, after the first had been applied without it.
	for _, a := range flag.Args() {
		if strings.HasPrefix(a, "-") && a != "-" {
			fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s: options go before the configuration files\n", a)
			os.Exit(2)
		}
	}

	dirs := defaultDirs
	if dirsFlag != "" {
		dirs = strings.Split(dirsFlag, ",")
	}

	if *catConfig || *tldr {
		if *inline || *replace != "" || flag.NArg() > 0 {
			fmt.Fprintln(os.Stderr, "slinit-tmpfiles: --cat-config and --tldr take no --inline, --replace or configuration files")
			os.Exit(2)
		}
		if err := printConfig(os.Stdout, dirs, *tldr); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Collect files by basename so later dirs (/run, then /etc) override
	// earlier ones (/usr/lib). Matches systemd-tmpfiles precedence.
	confs := collect(dirs)
	if flag.NArg() > 0 {
		// Named configuration files, as systemd-tmpfiles takes them: a
		// path, or a basename looked up in the directories.
		// Keyed by position, so two paths with one basename both count
		// and the files are read in command-line order, as systemd reads
		// them (its first line for a path wins).
		named := map[string]string{}
		for i, a := range flag.Args() {
			if *inline {
				named["0000"] = inlineConf
				break
			}
			key := fmt.Sprintf("%04d", i)
			if a == "-" {
				// Standard input, as rpm's %tmpfiles_create_package pipes
				// a package's snippet to systemd-tmpfiles --create -.
				named[key] = "/dev/stdin"
				continue
			}
			if strings.Contains(a, "/") {
				named[key] = a
				continue
			}
			p, ok := confs[a]
			if !ok {
				fmt.Fprintf(os.Stderr, "slinit-tmpfiles: no configuration file %s\n", a)
				os.Exit(1)
			}
			named[key] = p
		}
		if *replace != "" {
			confs = confdir.Replace(confs, dirs, *replace, named)
		} else {
			confs = named
		}
	}
	names := make([]string, 0, len(confs))
	for n := range confs {
		names = append(names, n)
	}
	sort.Strings(names)

	var applied, failed int
	// The credential tmpfiles.extra is one more file, read after the
	// others whatever their names, as systemd's read_credential_lines.
	switch p, err := credentialPath("tmpfiles.extra"); {
	case errors.Is(err, errNoCredential):
	case err != nil:
		fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %v\n", err)
		failed++
	default:
		const key = "\x00credential" // not a file name, so no clash
		confs[key] = p
		names = append(names, key)
	}
	var all, unused []entry
	unread := failed > 0
	for _, name := range names {
		file := confs[name]
		var entries, rest []entry
		var bad int
		var err error
		if file == inlineConf {
			entries, rest, bad, err = parseConf(file, strings.NewReader(strings.Join(flag.Args(), "\n")), os.Stderr)
		} else {
			entries, rest, bad, err = parseFile(file, os.Stderr)
		}
		failed += bad
		unused = append(unused, rest...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-tmpfiles: parse %s: %v\n", file, err)
			failed++
			unread = true
			continue
		}
		for _, e := range entries {
			if (skipBoot && e.boot) || !underPrefixes(e.path, prefixes, excludes) {
				continue
			}
			all = append(all, e)
		}
	}
	// Refused whole: the line that cannot be used may be the x that keeps
	// something below a path another line purges. systemd purges without
	// it. --remove and --clean go on, as they run at every boot over the
	// files of every package, and one bad line must not stop them all;
	// they leave the path of such a line, where it can be told.
	if *purge && (unread || len(unused) > 0) {
		fmt.Fprintln(os.Stderr, "slinit-tmpfiles: not purging, and nothing else done: a line or file could not be used, and it may name what is to stay")
		os.Exit(1)
	}
	keep := otherLines(append(unused, all...))
	dup := duplicateLines(all)
	for _, p := range passes(*create, *remove, *clean, *purge) {
		for _, i := range passOrder(all, p) {
			e, ok := forPass(all[i], p)
			if !ok {
				continue
			}
			walks := e.removePass || e.cleanPass || e.purgePass
			if walks {
				e.keep = keep
			}
			// systemd ignores a line that conflicts with an earlier one
			// for the same path ("Duplicate line"): a D after a d does
			// not empty what the d keeps, and a second d or e with a
			// shorter Age does not clean what the first keeps, and a d$
			// after a d does not purge it.
			if walks && dup[i] >= 0 {
				fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s %s: conflicts with an earlier %s line for this path; ignored here\n", e.kind, e.path, all[dup[i]].kind)
				continue
			}
			// A walk's dry run is the walk itself, printing what it would
			// remove (remove.go's dryWalk) and removing nothing.
			if *dryRun && !walks && !refusesRemoval(e) {
				// What a glob would act on, as apply expands it.
				if isGlob(e.path) && globTypes[e.kind] {
					pat := strings.TrimRight(e.path, "/")
					for _, m := range expandGlob(pat) {
						fmt.Printf("would %s %s\n", e.kind, m)
					}
					continue
				}
				fmt.Printf("would %s %s\n", e.kind, e.path)
				continue
			}
			if err := apply(e); err != nil {
				var skip errSkipped
				switch {
				case errors.As(err, &skip):
					fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s %s: skipped: %v\n", e.kind, e.path, err)
				case e.allowFail && p != passRemove && p != passClean && p != passPurge && e.kind != "r" && e.kind != "R":
					// '-': reported, not counted — in the create pass
					// only, as systemd-tmpfiles tolerates it.
					fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s %s: %v (ignored: '-')\n", e.kind, e.path, err)
				default:
					fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s %s: %v\n", e.kind, e.path, err)
					failed++
				}
				continue
			}
			applied++
		}
	}
	if !*dryRun {
		fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %d applied, %d failed\n", applied, failed)
	}
	if failed > 0 {
		os.Exit(1)
	}
}

// printConfig is --cat-config, and with tldr --tldr: the files a run
// without arguments reads, in the order it reads them.
func printConfig(out io.Writer, dirs []string, tldr bool) error {
	confs := collect(dirs)
	var files []string
	for _, name := range slices.Sorted(maps.Keys(confs)) {
		files = append(files, confs[name])
	}
	return confdir.Cat(out, files, tldr)
}

// pass is one of systemd-tmpfiles' phases: everything (the bare
// slinit-tmpfiles), --remove's, or --create's.
type pass int

const (
	passAll pass = iota
	passRemove
	passClean
	passCreate
	passPurge
)

// passes is the order the phases run in. With --create and --remove
// together every line's removal comes before any line's creation, as
// systemd-tmpfiles runs PHASE_REMOVE_AND_CLEAN over all items before
// PHASE_CREATE: a D emptied after another line created something in it
// would lose it.
//
// --clean runs with --remove, in systemd's PHASE_REMOVE_AND_CLEAN: after
// the removals, before any creation. --purge is first of all, as
// systemd's PHASE_PURGE: with --create, what is purged is made anew.
func passes(create, remove, clean, purge bool) []pass {
	var ps []pass
	if purge {
		ps = append(ps, passPurge)
	}
	if remove {
		ps = append(ps, passRemove)
	}
	if clean {
		ps = append(ps, passClean)
	}
	if create {
		ps = append(ps, passCreate)
	}
	if len(ps) == 0 {
		return []pass{passAll}
	}
	return ps
}

// passOrder is the order pass p takes the lines of all in: as they were
// read, but for --purge, where the deepest paths come first. The walk of
// a directory leaves what another line names, so a nested line has to
// have removed its own path before its parent can go (systemd links the
// lines up and cleans children first).
func passOrder(all []entry, p pass) []int {
	order := make([]int, len(all))
	for i := range order {
		order[i] = i
	}
	if p == passPurge {
		depth := func(i int) int { return strings.Count(linePath(all[order[i]].path), "/") }
		sort.SliceStable(order, func(i, j int) bool { return depth(i) > depth(j) })
	}
	return order
}

// linePath is the path lines are compared by: without empty, "." and ".."
// components, and with the legacy /var/run/ as /run/, which is the same
// directory (systemd's patch_var_run).
func linePath(p string) string {
	p = filepath.Clean(p)
	if rest, ok := strings.CutPrefix(p, "/var/run/"); ok {
		return "/run/" + rest
	}
	return p
}

// forPass is what a line does in pass p, and whether it does anything.
// --remove removes r and R paths and empties D directories, without
// creating or re-moding them; --create does the rest, D as d. The
// removal a package script running --create must not get is --remove's.
func forPass(e entry, p pass) (entry, bool) {
	removing := e.kind == "r" || e.kind == "R"
	switch p {
	case passPurge:
		// systemd's needs_purge types: those that create something.
		if !e.purge || !strings.Contains("fFdDvqQpLcbCwe", e.kind) {
			return e, false
		}
		e.purgePass = true
		return e, true
	case passRemove:
		if e.kind == "D" || e.kind == "R" {
			e.removePass = true
			return e, true
		}
		return e, removing
	case passClean:
		// The types systemd's clean_item cleans, when the line has an
		// Age. r and R with an Age (systemd 258's age-based removal of
		// the path itself) are not taken: their paths are left.
		if e.age == "" || !strings.Contains("dDvqQCexX", e.kind) {
			return e, false
		}
		e.cleanPass = true
		return e, true
	case passCreate:
		if removing {
			return e, false
		}
		if e.kind == "D" {
			e.kind = "d"
		}
	}
	return e, true
}

// ownKinds are systemd's takes_ownership types. Two lines of them for
// one path conflict unless they are the same line in all but the type
// (item_compatible); systemd-tmpfiles keeps the first and ignores the
// other. Lines are only compared within one of systemd's two tables:
// globKinds (needs_glob) in one, the rest in the other, so an r beside
// a D, or an x beside a d, is no conflict.
const (
	ownKinds  = "fFwdDvqQpLcbCexXrR"
	globKinds = "wetTaAkKhHxXrRzZm"
)

// duplicateLines reports, for each line, the index of an earlier line it
// conflicts with (the line is then ignored), or -1.
func duplicateLines(all []entry) []int {
	type key struct {
		glob bool
		path string
	}
	kept := map[key][]int{}
	dup := make([]int, len(all))
	for i, e := range all {
		dup[i] = -1
		if !strings.Contains(ownKinds, e.kind) {
			continue
		}
		k := key{strings.Contains(globKinds, e.kind), linePath(e.path)}
		for _, j := range kept[k] {
			a := all[j]
			if compatibleLines(a, e) {
				continue
			}
			// Several w+ lines append, and may coexist.
			if a.kind == "w" && a.plus && e.kind == "w" && e.plus {
				continue
			}
			dup[i] = j
			break
		}
		if dup[i] < 0 {
			kept[k] = append(kept[k], i)
		}
	}
	return dup
}

// compatibleLines is item_compatible for two ownership lines: the same
// argument, owner, group, mode and Age, with the same prefixes. The Age
// is compared as written: "1d" and "24h" count as different, and the
// later line is ignored, where systemd would keep both — which only
// leaves data.
func compatibleLines(a, b entry) bool {
	return a.arg == b.arg &&
		a.uid == b.uid && a.uidDefault == b.uidDefault && a.uidOnCreate == b.uidOnCreate &&
		a.gid == b.gid && a.gidDefault == b.gidDefault && a.gidOnCreate == b.gidOnCreate &&
		a.mode == b.mode && a.modeDefault == b.modeDefault && a.modeOnCreate == b.modeOnCreate &&
		a.maskMode == b.maskMode && a.age == b.age
}

// otherLines reports a path some line names, literally or through a
// glob (x and X included): emptying a D directory leaves it and what is
// below it, as systemd's dir_cleanup skips a path with "a separate
// entry" or "a separate glob".
func otherLines(all []entry) func(string) bool {
	lit := map[string]bool{}
	// With what a match must begin with and how many slashes it has: the
	// question is asked for every file in the tree.
	type glob struct {
		pat, prefix string
		slashes     int
	}
	var globs []glob
	for _, e := range all {
		if e.path == "" {
			continue // unusedLine's, with no path to tell
		}
		if isGlob(e.path) {
			// Simplified as systemd's path_simplify does every path:
			// /tmp//foo* is /tmp/foo*.
			for _, g := range posixglob.ExpandBraces(e.path) {
				g = linePath(g)
				prefix := g
				if i := strings.IndexAny(g, `*?[\`); i >= 0 {
					prefix = g[:i]
				}
				globs = append(globs, glob{g, prefix, strings.Count(g, "/")})
			}
			continue
		}
		lit[linePath(e.path)] = true
	}
	return func(p string) bool {
		p = linePath(p)
		if lit[p] {
			return true
		}
		slashes := strings.Count(p, "/")
		for _, g := range globs {
			if g.slashes == slashes && strings.HasPrefix(p, g.prefix) && globMatches(g.pat, p) {
				return true
			}
		}
		return false
	}
}

// multiFlag is a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// underPrefixes is --prefix and --exclude-prefix: a path counts when it is
// under one of prefixes (or there are none) and under none of excludes.
func underPrefixes(path string, prefixes, excludes []string) bool {
	under := func(p string) bool {
		p = filepath.Clean(p)
		return path == p || strings.HasPrefix(path, p+"/") || p == "/"
	}
	for _, x := range excludes {
		if under(x) {
			return false
		}
	}
	if len(prefixes) == 0 {
		return true
	}
	for _, p := range prefixes {
		if under(p) {
			return true
		}
	}
	return false
}

func collect(dirs []string) map[string]string {
	out := make(map[string]string)
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if !strings.HasSuffix(e.Name(), ".conf") {
				continue
			}
			out[e.Name()] = filepath.Join(d, e.Name())
		}
	}
	return out
}

// parseFile reads one file. A line that does not parse is reported and
// counted (bad), and the rest of the file still applies, as in
// systemd-tmpfiles: dropping the whole file for one line left /run
// half-made at boot. A line with a specifier that cannot be resolved yet
// (%m before the machine ID exists, on a first boot) is skipped with a
// message and not counted, as systemd skips it. Both kinds are in unused
// too, as far as their path can be told (unusedLine).
func parseFile(path string, warn io.Writer) (out, unused []entry, bad int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, err
	}
	defer f.Close()
	return parseConf(path, f, warn)
}

// inlineConf stands for the lines --inline gives, where a configuration
// file's path goes: in the list of files and in messages.
const inlineConf = "(argument)"

// parseConf is parseFile over r; path names it in messages.
func parseConf(path string, r io.Reader, warn io.Writer) (out, unused []entry, bad int, err error) {
	// Read whole: a bufio.Scanner stops at a line over 64 KiB, and every
	// line of the file, those before it too, went with it.
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, nil, 0, err
	}
	lineno := 0
	for raw := range strings.SplitSeq(string(data), "\n") {
		lineno++
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' {
			continue
		}
		e, err := parseLine(line)
		if err != nil {
			unused = append(unused, unusedLine(line)...)
		}
		var unres errUnresolvable
		switch {
		case errors.As(err, &unres):
			fmt.Fprintf(warn, "slinit-tmpfiles: %s:%d: %v, skipping the line\n", path, lineno, err)
		case err != nil:
			fmt.Fprintf(warn, "slinit-tmpfiles: %s:%d: %v\n", path, lineno, err)
			bad++
		default:
			if e.modeReduced {
				fmt.Fprintf(warn, "slinit-tmpfiles: %s:%d: an owner does not exist, using mode %04o without the special bits\n", path, lineno, e.mode)
			}
			if e.emptyColumn {
				fmt.Fprintf(warn, "slinit-tmpfiles: %s:%d: warning: an empty quoted column counts as \"-\" since 4.21.0 (before, \"\" was dropped and the columns after it shifted); write - instead\n", path, lineno)
			}
			out = append(out, e)
		}
	}
	return out, unused, bad, nil
}

// unusedLine is what a line parseLine refuses may name, so that --remove
// and --clean leave it: an x line with an unclosed quote still says what
// its author wants kept. In a quote that is not closed it is both the
// rest of the line and its first word. There is always an entry, with no
// path when none can be told.
func unusedLine(line string) []entry {
	var rest string
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		rest = strings.TrimLeft(line[i:], " \t")
	}
	word, _, _ := strings.Cut(strings.ReplaceAll(rest, "\t", " "), " ")
	names := []string{word}
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		in, _, closed := strings.Cut(rest[1:], rest[:1])
		names = []string{in}
		if !closed {
			names = append(names, word[1:])
		}
	}
	// As read, and with its escapes resolved, if it can be told which.
	for _, n := range names {
		if u, err := cunescape(n); err == nil && u != n {
			names = append(names, u)
		}
	}
	var out []entry
	for _, n := range names {
		if p, err := expandSpecifiers(n); err == nil && filepath.IsAbs(p) {
			out = append(out, entry{path: p})
		}
	}
	if out == nil {
		out = []entry{{}}
	}
	return out
}

// parseLine splits on whitespace, honouring '-' as "default/skip".
// Columns: Type Path Mode UID GID Age Argument
func parseLine(line string) (entry, error) {
	fields, rest, quotedAge, err := splitColumns(line)
	if err != nil {
		return entry{}, err
	}
	fields = append(fields, argWords(rest)...)
	if len(fields) < 2 {
		return entry{}, fmt.Errorf("need at least Type and Path, got %q", line)
	}
	if fields[0] == "" {
		return entry{}, fmt.Errorf("empty type in %q", line)
	}
	// An empty (quoted) column is as "-".
	emptyColumn := false
	for i := 2; i < len(fields) && i < numColumns; i++ {
		if fields[i] == "" {
			fields[i], emptyColumn = "-", true
		}
	}
	e := entry{
		emptyColumn: emptyColumn,

		mode: 0644,
		uid:  0,
		gid:  0,
	}
	// The type is one letter and its modifiers after it ("L+", "r!",
	// "z-", "f+!"). They used to be stripped from the left, so every line
	// with one failed as an unsupported type.
	typ := fields[0]
	e.kind = typ[:1]
	b64 := false
	for _, m := range typ[1:] {
		switch m {
		case '!':
			e.boot = true
		case '-':
			e.allowFail = true
		case '+':
			e.plus = true
		case '~':
			b64 = true
		case '^':
			e.cred = true
		case '?':
			e.ignoreMissing = true
		case '$':
			e.purge = true // --purge removes what the line creates
		case '=':
			// '=' replaces a mismatching path type; not implemented, the
			// line is applied.
		default:
			return entry{}, fmt.Errorf("unknown type modifier %q in %q", m, typ)
		}
	}
	if e.ignoreMissing && e.kind != "L" {
		return entry{}, fmt.Errorf("modifier ? only applies to L, not %q", typ)
	}
	path, err := expandSpecifiers(fields[1])
	if err != nil {
		return entry{}, err
	}
	if !filepath.IsAbs(path) {
		// As systemd refuses it: what it names depends on the directory
		// the tool was started in.
		return entry{}, fmt.Errorf("path %q is not absolute", path)
	}
	e.path = path
	e.emptySpec = emptySpecifier(fields[1])
	// tmpfiles.d(5): a missing or "-" Mode is 0755 for a directory, and
	// for z/Z/e a missing or "-" Mode, User or Group leaves that alone.
	switch e.kind {
	case "d", "D", "v", "q", "Q":
		e.mode = 0755
	case "z", "Z", "e", "C":
		e.keepMode, e.uid, e.gid = true, -1, -1
	}
	e.modeDefault = len(fields) <= 2 || fields[2] == "-"
	e.uidDefault = len(fields) <= 3 || fields[3] == "-" || fields[3] == ":-"
	e.gidDefault = len(fields) <= 4 || fields[4] == "-" || fields[4] == ":-"
	if len(fields) > 2 && fields[2] != "-" {
		ms := fields[2]
		for len(ms) > 0 && (ms[0] == '~' || ms[0] == ':') {
			if ms[0] == '~' {
				e.maskMode = true
			} else {
				e.modeOnCreate = true
			}
			ms = ms[1:]
		}
		m, err := strconv.ParseUint(ms, 8, 32)
		if err != nil {
			return entry{}, fmt.Errorf("mode %q: %w", fields[2], err)
		}
		e.mode = uint32(m)
		e.keepMode = false
		e.modeSet = true
	}
	if len(fields) > 3 && strings.HasPrefix(fields[3], ":") {
		e.uidOnCreate, fields[3] = true, fields[3][1:]
	}
	if len(fields) > 4 && strings.HasPrefix(fields[4], ":") {
		e.gidOnCreate, fields[4] = true, fields[4][1:]
	}
	noOwner := false
	if len(fields) > 3 && fields[3] != "-" {
		u, err := lookupUID(fields[3])
		switch {
		case graceful && errors.As(err, new(errUnknownName)):
			noOwner, e.uidDefault, e.uidOnCreate = true, true, false
		case err != nil:
			return entry{}, err
		default:
			e.uid = u
		}
	}
	if len(fields) > 4 && fields[4] != "-" {
		g, err := lookupGID(fields[4])
		switch {
		case graceful && errors.As(err, new(errUnknownName)):
			noOwner, e.gidDefault, e.gidOnCreate = true, true, false
		case err != nil:
			return entry{}, err
		default:
			e.gid = g
		}
	}
	// As systemd-tmpfiles --graceful: the line applies as if the column
	// said "-", but a setuid or setgid bit meant for that owner would
	// give root's rights, so the special bits go.
	if noOwner && e.mode&^0o777 != 0 {
		e.mode &= 0o777
		e.modeReduced = true
	}
	// The Age column, kept as written: only --clean reads it, and a bad
	// one fails the line there, not in the passes that ignore it.
	if len(fields) > 5 && fields[5] != "-" {
		e.age = fields[5]
		if quotedAge {
			// Except one in single quotes: those were not understood
			// before 4.21.0, and an argument such as 'hello world' put
			// right after the Group must not vanish as an Age.
			if _, err := parseAge(e.age, e.kind); err != nil {
				return entry{}, err
			}
		}
	}
	if len(fields) > 6 {
		e.arg = strings.Join(fields[6:], " ")
	}
	if (e.kind == "t" || e.kind == "T") && len(fields) > 6 {
		for _, f := range fields[6:] {
			v, err := cunescape(f)
			if err == nil {
				v, err = expandSpecifiers(v)
			}
			if err != nil {
				return entry{}, err
			}
			e.xargs = append(e.xargs, v)
		}
	}
	writes := e.kind == "f" || e.kind == "F" || e.kind == "w"
	if (b64 || e.cred) && !writes {
		return entry{}, fmt.Errorf("modifiers ~ and ^ only apply to f, F and w, not %q", typ)
	}
	if writes {
		if e.arg == "-" { // "-" means no argument, as in every column
			e.arg = ""
		}
		var arg string
		var err error
		if e.cred {
			// As systemd's parse_line: the credential is read now, and
			// one that was not passed skips the line.
			arg, err = readCredential(e.arg)
			if errors.Is(err, errNoCredential) {
				e.credMissing, arg, err = true, "", nil
			}
			if err == nil && b64 && !e.credMissing {
				var b []byte
				b, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(arg), ""))
				arg = string(b)
			}
		} else if b64 {
			var b []byte
			b, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(e.arg), ""))
			arg = string(b)
		} else {
			arg, err = cunescape(e.arg)
			if err == nil {
				// Specifiers after the escapes, as systemd expands them
				// for f, F and w too (so 100%% writes 100%).
				arg, err = expandSpecifiers(arg)
			}
		}
		if err != nil {
			return entry{}, err
		}
		e.arg = arg
	} else if (e.kind == "k" || e.kind == "K") && e.arg == "-" {
		// "-" is no argument, as in every column: a k line needs one
		// (systemd: "Set capabilities requires argument"). Read as a
		// capability text it meant "all, minus nothing" and stripped the
		// file's capabilities.
		e.arg = ""
	} else if e.kind == "L" || e.kind == "C" {
		if e.arg == "-" {
			e.arg = ""
		}
		arg, err := cunescape(e.arg)
		if err == nil {
			arg, err = expandSpecifiers(arg)
		}
		if err != nil {
			return entry{}, err
		}
		e.arg = arg
	}
	return e, nil
}

// errNoCredential is a credential that was not passed: no
// $CREDENTIALS_DIRECTORY, or no such file in it.
var errNoCredential = errors.New("credential not passed")

// readCredential is systemd's read_credential: the file name in
// $CREDENTIALS_DIRECTORY (which must be an absolute, normalized path).
// The name must be what credential_name_valid takes: a file name of
// printable ASCII without ':', at most 255 bytes.
func readCredential(name string) (string, error) {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return "", fmt.Errorf("credential name %q is not valid", name)
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c < ' ' || c > '~' || c == '/' || c == ':' {
			return "", fmt.Errorf("credential name %q is not valid", name)
		}
	}
	p, err := credentialPath(name)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNoCredential
	}
	return string(b), err
}

// credentialPath is where the credential name is, in
// $CREDENTIALS_DIRECTORY (which must be an absolute, normalized path),
// or errNoCredential when there is no such directory or file.
func credentialPath(name string) (string, error) {
	dir, ok := os.LookupEnv("CREDENTIALS_DIRECTORY")
	if !ok {
		return "", errNoCredential
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", fmt.Errorf("$CREDENTIALS_DIRECTORY %q is not an absolute, normalized path", dir)
	}
	p := filepath.Join(dir, name)
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return "", errNoCredential
	}
	return p, nil
}

// cunescape resolves the C-style escapes tmpfiles.d(5) allows in the
// Argument column (see unescapeOne).
func cunescape(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		c, n, err := unescapeOne(s[i+1:])
		if err != nil {
			return "", err
		}
		b.WriteString(c)
		i += n
	}
	return b.String(), nil
}

// unescapeOne decodes the escape s begins with, its backslash already
// gone, and returns what it stands for and its length in s. It is
// systemd's cunescape_one: \a \b \f \n \r \t \v \\ \" \' \s (space),
// \xNN (hex) and \NNN (octal) for a byte, \uNNNN and \UNNNNNNNN for a
// character.
func unescapeOne(s string) (string, int, error) {
	if s == "" {
		return "", 0, errors.New("trailing backslash")
	}
	digits := func(from, n, base, bits int) (uint64, error) {
		if len(s) < from+n {
			return 0, fmt.Errorf("short escape \\%s", s)
		}
		v, err := strconv.ParseUint(s[from:from+n], base, bits)
		if err != nil {
			return 0, fmt.Errorf("bad escape \\%s", s[:from+n])
		}
		return v, nil
	}
	switch c := s[0]; c {
	case 'a':
		return "\a", 1, nil
	case 'b':
		return "\b", 1, nil
	case 'f':
		return "\f", 1, nil
	case 'n':
		return "\n", 1, nil
	case 'r':
		return "\r", 1, nil
	case 't':
		return "\t", 1, nil
	case 'v':
		return "\v", 1, nil
	case 's':
		return " ", 1, nil
	case '\\', '"', '\'':
		return s[:1], 1, nil
	case 'x':
		v, err := digits(1, 2, 16, 8)
		return string([]byte{byte(v)}), 3, err
	case '0', '1', '2', '3', '4', '5', '6', '7':
		v, err := digits(0, 3, 8, 8)
		return string([]byte{byte(v)}), 3, err
	case 'u', 'U':
		n := 4
		if c == 'U' {
			n = 8
		}
		v, err := digits(1, n, 16, 32)
		if err == nil && (v > utf8.MaxRune || !utf8.ValidRune(rune(v)) ||
			// Noncharacters: systemd takes them of \u alone.
			c == 'U' && (v >= 0xFDD0 && v <= 0xFDEF || v&0xFFFE == 0xFFFE)) {
			err = fmt.Errorf("bad escape \\%s", s[:1+n])
		}
		return string(rune(v)), 1 + n, err
	}
	r, _ := utf8.DecodeRuneInString(s)
	return "", 0, fmt.Errorf("unknown escape \\%c", r)
}

// numColumns are the fields before the Argument: Type to Age.
const numColumns = 6

// splitColumns splits off the columns before the Argument and returns
// the rest of the line as it is. Columns are separated by blanks; one may
// have parts in double quotes, or, when it begins with a single quote, in
// those too, as tmpfiles.d(5) has it ("d '/tmp/a b' 0755 - -"); the quote
// that opened a part is the only one that closes it. Elsewhere in a column
// a ' is an ordinary character, as it always was: "d /tmp/it's 0750" makes
// it's (systemd fails the line). Escapes count inside quotes and outside,
// and an invalid one is an error, as with systemd's
// EXTRACT_UNQUOTE|EXTRACT_CUNESCAPE; so is a NUL, which no path can hold.
//
// An empty quoted column is kept as an empty field, so the ones after it
// do not shift. A quote that is never closed is an error: it would swallow
// the rest of the line. quotedAge reports an Age that was in single quotes.
func splitColumns(line string) (cols []string, rest string, quotedAge bool, err error) {
	rest = strings.TrimLeft(line, " \t")
	for rest != "" && len(cols) < numColumns {
		single := rest[0] == '\''
		var buf strings.Builder
		var quote byte // the open quote, 0 for none
		i := 0
	word:
		for ; i < len(rest); i++ {
			switch c := rest[i]; {
			case c == '\\':
				s, n, err := unescapeOne(rest[i+1:])
				if err != nil {
					return nil, "", false, err
				}
				if s == "\x00" {
					return nil, "", false, errors.New("a NUL byte before the argument")
				}
				buf.WriteString(s)
				i += n
			case quote != 0 && c == quote:
				quote = 0
			case quote == 0 && (c == '"' || c == '\'' && single):
				quote = c
			case quote == 0 && (c == ' ' || c == '\t'):
				break word
			default:
				buf.WriteByte(c)
			}
		}
		if quote != 0 {
			return nil, "", false, fmt.Errorf("unterminated %c quote in %q", quote, line)
		}
		quotedAge = single && len(cols) == numColumns-1
		cols = append(cols, buf.String())
		rest = strings.TrimLeft(rest[i:], " \t")
	}
	return cols, rest, quotedAge, nil
}

// argWords splits an Argument at blanks, except between double quotes,
// which it drops with the empty words. A ' is an ordinary character.
func argWords(s string) []string {
	var out []string
	var buf strings.Builder
	quoted := false
	end := func() {
		if buf.Len() > 0 {
			out = append(out, buf.String())
			buf.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			quoted = !quoted
		case (c == ' ' || c == '\t') && !quoted:
			end()
		default:
			buf.WriteByte(c)
		}
	}
	end()
	return out
}

// graceful is --graceful.
var graceful bool

// errUnknownName is a user or group that is in no file.
type errUnknownName struct{ file, name string }

func (e errUnknownName) Error() string {
	return fmt.Sprintf("%s: user/group %q not found", e.file, e.name)
}

func lookupUID(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	// Fall back to /etc/passwd lookup (avoid os/user cgo dep at PID 1).
	return lookupPasswdField("/etc/passwd", s, 2)
}

func lookupGID(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	return lookupPasswdField("/etc/group", s, 2)
}

// lookupPasswdField parses /etc/passwd or /etc/group and returns the
// numeric field at `idx` for the entry whose first field equals `name`.
func lookupPasswdField(file, name string, idx int) (int, error) {
	// Read whole: a group with very many members is a line over the
	// 64 KiB a bufio.Scanner takes, and the groups after it were not found.
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		parts := strings.Split(l, ":")
		if len(parts) > idx && parts[0] == name {
			n, err := strconv.Atoi(parts[idx])
			if err != nil {
				return 0, fmt.Errorf("%s: bad numeric in %s field %d", file, name, idx)
			}
			return n, nil
		}
	}
	return 0, errUnknownName{file, name}
}

func apply(e entry) error {
	if e.credMissing {
		return errSkipped{"credential not passed"}
	}
	if !isGlob(e.path) {
		return applyOne(e)
	}
	if !globTypes[e.kind] {
		if e.kind == "r" || e.kind == "R" {
			// Literal, deliberately (glob.go); say so, since a snippet
			// written for systemd expects the expansion.
			fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s %s: glob characters in an %s path are not expanded; the path is taken literally\n",
				e.kind, e.path, e.kind)
		}
		return applyOne(e)
	}
	// Every match, the first failure reported, as systemd's glob_item
	// gathers them; no match is not an error. A trailing slash goes
	// first, as systemd's path_simplify drops it: Z /x/*/ is Z /x/*.
	pat := e.path
	for len(pat) > 1 && strings.HasSuffix(pat, "/") {
		pat = pat[:len(pat)-1]
	}
	var first error
	for _, m := range expandGlob(pat) {
		one := e
		one.path = m
		if err := applyOne(one); err != nil && (first == nil || isSkip(first)) {
			first = err
		}
	}
	return first
}

// isSkip reports a skipped line rather than a failure.
func isSkip(err error) bool {
	var s errSkipped
	return errors.As(err, &s)
}

// refusesRemoval reports a line that removes what is at or below a path
// in which a specifier expanded to nothing: R /var/lib/%W without a
// VARIANT_ID would remove all of /var/lib. systemd does it; it is never
// what was meant. --create's D is a d here (forPass); --clean checks for
// itself, once it knows the Age cleans anything.
func refusesRemoval(e entry) bool {
	return e.emptySpec && !e.cleanPass &&
		(e.purgePass || e.kind == "r" || e.kind == "R" || e.kind == "D")
}

var errEmptySpec = errors.New("not removing anything: a specifier in the path expands to nothing")

func applyOne(e entry) error {
	if refusesRemoval(e) {
		return errEmptySpec
	}
	if e.purgePass {
		return purgePath(e)
	}
	if e.cleanPass {
		return cleanDir(e)
	}
	switch e.kind {
	case "f":
		return applyFile(e, e.plus)
	case "F":
		return applyFile(e, true)
	case "d", "v", "q", "Q":
		// v, q and Q make a btrfs subvolume where they can, and a plain
		// directory otherwise, as systemd-tmpfiles falls back to.
		return applyDir(e, false)
	case "D":
		if e.removePass {
			return emptyDir(e)
		}
		return applyDir(e, true)
	case "e":
		return applyAdjust(e)
	case "x", "X":
		// Exclusions from the age-based cleanup, which this tool does
		// not run: nothing to do.
		return nil
	case "C":
		return applyCopy(e)
	case "h", "H":
		return applyAttrs(e, e.kind == "H")
	case "a", "A":
		return applyACL(e, e.kind == "A")
	case "t", "T":
		return applyXattrs(e, e.kind == "T")
	case "k", "K":
		return applyCaps(e, e.kind == "K")
	case "p":
		return applyNode(e, unix.S_IFIFO, 0)
	case "c", "b":
		maj, min, ok := strings.Cut(e.arg, ":")
		ma, err1 := strconv.ParseUint(maj, 10, 32)
		mi, err2 := strconv.ParseUint(min, 10, 32)
		// systemd's DEVICE_MAJOR_VALID/DEVICE_MINOR_VALID: mknodat's dev
		// is the kernel's 32-bit encoding, 12 bits of major, 20 of minor;
		// a larger value would be truncated into another device.
		if !ok || err1 != nil || err2 != nil || ma >= 1<<12 || mi >= 1<<20 {
			return fmt.Errorf("%s: argument %q is not MAJOR:MINOR", e.kind, e.arg)
		}
		typ := uint32(unix.S_IFCHR)
		if e.kind == "b" {
			typ = unix.S_IFBLK
		}
		return applyNode(e, typ, unix.Mkdev(uint32(ma), uint32(mi)))
	case "L":
		return applyLink(e)
	case "w":
		return applyWrite(e)
	case "r":
		return applyRemove(e, false)
	case "R":
		if e.removePass {
			return removeTree(e)
		}
		return applyRemove(e, true)
	case "z":
		return applyChown(e, false)
	case "Z":
		return applyChown(e, true)
	default:
		return fmt.Errorf("unsupported type %q", e.kind)
	}
}

// Every type below resolves the entry's parent with safepath, which
// follows a symlinked parent only when that cannot carry root out of what
// the link's owner owns (CHASE_SAFE, see internal/safepath), and then
// works relative to the parent's descriptor, never by path. Resolving the
// whole path let a link anywhere in it redirect root: d base/link/new
// created outside/new, z re-moded and r deleted outside/victim.

func applyFile(e entry, force bool) error {
	// Missing parents get 0755, as for d (systemd's mkdir_parents_item).
	pfd, name, err := safepath.MkdirParent(e.path, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	// O_NOFOLLOW because F has no O_EXCL to refuse a symlink for us,
	// and it does truncate: without it, an F naming a symlink opened
	// and emptied whatever the link pointed at, as root, at boot.
	// O_EXCL covers the plain f — a symlink there fails with EEXIST and
	// is left to adjustExisting, which skips it.
	//
	// O_NONBLOCK because an F naming a FIFO blocked in open(2) waiting
	// for a reader, and hung the boot. The type is checked on the
	// descriptor before anything is written, and the truncate waits for
	// that check: O_TRUNC in the open would have run first.
	//
	// The exclusive create is tried first for F too, so the code knows
	// whether the file is new: the :-prefixed columns and ~MODE treat an
	// existing file differently.
	flag := unix.O_WRONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY | unix.O_CLOEXEC
	fd, err := unix.Openat(pfd, name, flag|unix.O_CREAT|unix.O_EXCL, e.mode&0o777)
	created := err == nil
	if err == unix.EEXIST {
		if !force {
			return adjustExisting(pfd, name, e)
		}
		fd, err = unix.Openat(pfd, name, flag, 0)
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	f, st, err := regularFile(fd, e.path)
	if err != nil {
		return err
	}
	if !created { // else it is this one's, whatever became of the name
		err = checkHardlinkAt(pfd, name, st, e.path)
	}
	if err != nil {
		f.Close()
		return err
	}
	if force {
		if err := f.Truncate(0); err != nil {
			f.Close()
			return err
		}
	}
	if created {
		if e.maskMode {
			e.mode = maskedMode(e.mode, unix.S_IFREG|e.mode&0o777)
		}
	} else {
		e = e.forExisting(st.Mode)
	}
	if e.arg != "" {
		if _, err := f.WriteString(e.arg); err != nil {
			f.Close()
			return err
		}
	}
	// Owner and mode through the descriptor, not the path, which may
	// name something else by now, the way z sets them (chownChmodNew):
	// only what differs, the mode narrowed first when the owner changes
	// too. The create mode above went through the umask and an F on an
	// existing file kept its old mode, so the mode is set explicitly,
	// raw. The inode is stat'ed again after the write.
	if err := unix.Fstat(int(f.Fd()), st); err != nil {
		f.Close()
		return err
	}
	if err := chownChmodNew(int(f.Fd()), st, e.path, e); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// adjustExisting sets the owner and mode of f's file when it was there
// already. Anything but a regular file is refused, as systemd-tmpfiles
// refuses it: the mode meant for a file, 0644 say, made a directory of
// that name one nobody could enter. A symlink is left alone and named.
func adjustExisting(pfd int, name string, e entry) error {
	typ, err := adjustType(pfd, name, e, unix.S_IFREG)
	switch {
	case err != nil || typ == unix.S_IFREG:
		return err
	case typ == unix.S_IFLNK:
		return errSkipped{"it exists and is a symlink, not a regular file"}
	}
	return errors.New("it exists and is not a regular file")
}

// adjustType sets the owner and mode of name in pfd if it is of type
// want, through one descriptor for the look and the change. It returns
// the type found.
func adjustType(pfd int, name string, e entry, want uint32) (uint32, error) {
	fd, err := unix.Openat(pfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := fstat(fd, &st); err != nil {
		return 0, &os.PathError{Op: "stat", Path: e.path, Err: err}
	}
	typ := st.Mode & unix.S_IFMT
	if typ != want {
		return typ, nil
	}
	if err := checkHardlinkAt(pfd, name, &st, e.path); err != nil {
		return typ, err
	}
	return typ, chownChmod(fd, &st, e.path, e)
}

// regularFile takes fd, opened O_NONBLOCK, and returns it as an *os.File
// with O_NONBLOCK cleared, or closes it and fails if it is not a regular
// file. A FIFO, device or socket is refused rather than written to.
func regularFile(fd int, path string) (*os.File, *unix.Stat_t, error) {
	var st unix.Stat_t
	if err := fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, nil, fmt.Errorf("%s: not a regular file", path)
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, nil, err
	}
	return os.NewFile(uintptr(fd), path), &st, nil
}

// checkHardlink refuses to change a non-directory with more than one
// link while fs.protected_hardlinks is off, as systemd-tmpfiles does
// (hardlink_vulnerable): a user could otherwise link /etc/shadow into a
// directory this tool fixes up and have root re-own or empty it.
func checkHardlink(st *unix.Stat_t, path string) error {
	if st.Mode&unix.S_IFMT != unix.S_IFDIR && st.Nlink > 1 && !safepath.HardlinksProtected() {
		return fmt.Errorf("%s: refusing to change a hard-linked file while fs.protected_hardlinks is off", path)
	}
	return nil
}

// checkHardlinkAt is checkHardlink for an inode that was opened as name in
// dirfd. The link count alone is not enough there: a name removed between
// the open and the stat is no longer counted, and the file is then another
// one's by its only name left. In a directory only root (or the user this
// runs as) can write nobody else removes one, and that is most lines': to
// look there would only cost time, up to a refusal under /sys, where a file's
// change time is that of the first look at it.
func checkHardlinkAt(dirfd int, name string, st *unix.Stat_t, path string) error {
	if err := checkHardlink(st, path); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR || !safepath.OthersCanWrite(dirfd, uint32(os.Geteuid())) {
		return nil
	}
	err := safepath.SoleName(dirfd, name, st)
	if err == nil || safepath.HardlinksProtected() {
		return nil
	}
	return fmt.Errorf("%s: %w; not changing it while fs.protected_hardlinks is off", path, err)
}

// fstat is unix.Fstat for the look at an inode just opened by name; a
// variable for the tests, which change the name in between.
var fstat = unix.Fstat

func applyDir(e entry, wipe bool) error {
	// Missing parents get 0755, as systemd's mkdir_parents_label(path, 0755):
	// the line's Mode is for the directory itself.
	pfd, name, err := safepath.MkdirParent(e.path, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	if wipe {
		removeAt(pfd, name, true)
		if afterWipeHook != nil {
			afterWipeHook()
		}
	}
	created := true
	if err := unix.Mkdirat(pfd, name, e.mode&0o777); err != nil {
		if err != unix.EEXIST {
			return &os.PathError{Op: "mkdir", Path: e.path, Err: err}
		}
		created = false
	}
	// An existing entry satisfies the mkdir, and a chmod or chown by
	// path follows a symlink: a link planted at a d path in /tmp (or
	// between D's wipe and the mkdir) had root re-mode and re-own its
	// target. Open the final component without following it and change
	// the directory through the descriptor; a symlink there is refused,
	// as systemd-tmpfiles refuses it.
	fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		var st unix.Stat_t
		if unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("refusing to follow a symlink")
		}
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer syscall.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if !created {
		e = e.forExisting(st.Mode)
	}
	// Owner and mode as for z: what differs only, through the mode the
	// old and new share (chownChmodNew). The mode goes in raw:
	// os.FileMode(e.mode) dropped 07000, which Go keeps as os.ModeSticky
	// and friends, so a 1777 directory lost its sticky bit.
	return chownChmodNew(fd, &st, e.path, e)
}

// afterWipeHook, when set, runs between D's wipe and its mkdir: tests
// use it to plant a symlink in exactly that window.
var afterWipeHook func()

// afterChownHook, when set, runs right after chownChmodNew's chown: tests
// look at the mode in that window.
var afterChownHook func()

func applyLink(e entry) error {
	if e.arg == "" {
		return fmt.Errorf("L: missing target Argument")
	}
	if e.ignoreMissing {
		target := e.arg
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(e.path), target)
		}
		if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
			return nil // L?: nothing to point at, nothing to do
		}
	}
	// Missing parents get 0755, as for d (systemd's mkdir_parents_item).
	pfd, name, err := safepath.MkdirParent(e.path, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	err = unix.Symlinkat(e.arg, pfd, name)
	if err == unix.EEXIST && e.plus {
		// L+: replace what is there. A file or symlink only; systemd
		// would remove a whole directory tree, which at boot, as root,
		// is a step this tool does not take on a typo.
		var st unix.Stat_t
		if serr := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); serr == nil {
			if st.Mode&unix.S_IFMT == unix.S_IFLNK {
				if cur, _ := readlinkAt(pfd, name); cur == e.arg {
					return nil
				}
			}
			if st.Mode&unix.S_IFMT == unix.S_IFDIR {
				return fmt.Errorf("L+: %s is a directory; not removing it", e.path)
			}
		}
		if uerr := unix.Unlinkat(pfd, name, 0); uerr != nil {
			return &os.PathError{Op: "unlink", Path: e.path, Err: uerr}
		}
		err = unix.Symlinkat(e.arg, pfd, name)
	}
	if err != nil && err != unix.EEXIST {
		return &os.PathError{Op: "symlink", Path: e.path, Err: err}
	}
	return nil // without +, an existing entry is left alone, not clobbered
}

func readlinkAt(dirfd int, name string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(dirfd, name, buf)
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

func applyWrite(e entry) error {
	if e.arg == "" {
		return fmt.Errorf("w: missing value Argument")
	}
	pfd, name, err := safepath.OpenParent(e.path)
	if missingPath(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	// No O_CREAT: w writes into a file that exists, and skips a missing
	// one, as systemd-tmpfiles does ("Not writing missing file"). It
	// used to create it. O_NOFOLLOW refuses a symlink at the final
	// component; symlinked directories on the way, such as
	// /sys/class/backlight/*, are root's and still followed.
	pathfd, err := unix.Openat(pfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer unix.Close(pathfd)
	var st unix.Stat_t
	if err := fstat(pathfd, &st); err != nil {
		return &os.PathError{Op: "stat", Path: e.path, Err: err}
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return &os.PathError{Op: "open", Path: e.path, Err: unix.ELOOP}
	}
	// Anything but a regular file is refused (sysfs and procfs knobs are
	// regular files), and so is a hard link a user may have made to
	// another file: both before the file is opened and emptied.
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("%s: not a regular file", e.path)
	}
	if err := checkHardlinkAt(pfd, name, &st, e.path); err != nil {
		return err
	}
	f, err := openChecked(pathfd, &st, pfd, name, e)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(e.arg); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// openChecked opens for writing the file applyWrite has looked at, once: a
// few of the kernel's files take one open at a time, or act on each. w
// empties it, by O_TRUNC, which some of them act on (tracefs' filters); w+
// appends. The file is reached through /proc, so it is that one whatever
// the name is now; without /proc, by the name again and then compared.
func openChecked(pathfd int, st *unix.Stat_t, pfd int, name string, e entry) (*os.File, error) {
	flags := unix.O_WRONLY | unix.O_NONBLOCK | unix.O_NOCTTY | unix.O_CLOEXEC
	trunc := unix.O_TRUNC
	if e.plus {
		flags, trunc = flags|unix.O_APPEND, 0
	}
	fd, err := unix.Open(filepath.Join(procSelfFD, strconv.Itoa(pathfd)), flags|trunc, 0)
	byName := err == unix.ENOENT
	if byName {
		fd, err = unix.Openat(pfd, name, flags|unix.O_NOFOLLOW, 0)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	f, now, err := regularFile(fd, e.path)
	if err != nil || !byName {
		return f, err
	}
	if now.Dev != st.Dev || now.Ino != st.Ino {
		err = fmt.Errorf("%s changed while being opened", e.path)
	} else if !e.plus {
		err = f.Truncate(0)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// procSelfFD is a variable for the test without /proc.
var procSelfFD = "/proc/self/fd"

// missingPath reports an error resolving a line's parent that means the
// path does not exist: a parent missing, or one that is not a directory.
// systemd-tmpfiles runs w, e, z, Z and the other adjusting types through
// glob_item, where such a path matches nothing and the line does nothing;
// slinit-tmpfiles failed z /dev/kvm and Z /run/log/journal/%m on a
// machine without them, and exited 1 at every boot.
func missingPath(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR)
}

func applyRemove(e entry, recursive bool) error {
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	if err := removeAt(pfd, name, recursive); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &os.PathError{Op: "remove", Path: e.path, Err: err}
	}
	return nil
}

// removeAt removes name from the directory dirfd: an R tree with
// safepath.RemoveAllAt, which stops at mount points as systemd's rm_rf
// does (os.Root.RemoveAll, used before, emptied a file system mounted
// below the path), an r entry with unlinkat, as os.Remove did by path.
func removeAt(dirfd int, name string, recursive bool) error {
	if recursive {
		return safepath.RemoveAllAt(dirfd, name)
	}
	err := unix.Unlinkat(dirfd, name, 0)
	if err == unix.EISDIR {
		err = unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR)
	}
	return err
}

// applyChown implements z (this path) and Z (this path, recursively).
//
// Symlinks are skipped rather than followed. There is nothing worth
// setting on a symlink itself on Linux — the mode is ignored and the
// ownership only governs removal from a sticky directory — so skipping
// is both the safe and the correct reading.
//
// The walk goes by descriptor: each entry is opened O_PATH|O_NOFOLLOW
// relative to its parent's descriptor and changed through that. It used
// to Lstat each path (filepath.Walk) and then chown/chmod it by path, so
// whoever owned the tree could swap a subdirectory for a symlink to /etc
// between the check and the change, and root changed /etc (the
// CVE-2017-18078 class). A swap now meets an O_NOFOLLOW open and is
// skipped as a symlink. finit moved this work onto an fd in 9bfbdc6b.
func applyChown(e entry, recursive bool) error {
	if filepath.Clean(e.path) == "/" {
		// "/" has no parent to resolve: systemd's root.conf is z / 555.
		fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: "/", Err: err}
		}
		defer unix.Close(fd)
		return chownAt(fd, ".", "/", e, recursive)
	}
	pfd, name, err := safepath.OpenParent(e.path)
	if missingPath(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	return chownAt(pfd, name, e.path, e, recursive)
}

// chownAt applies e to name in dirfd and, if recursive, below it. A
// refused entry (a hard link) does not stop the rest of the tree; the
// first error is returned.
func chownAt(dirfd int, name, path string, e entry, recursive bool) error {
	fd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil // nothing there to adjust (or gone since the readdir)
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := fstat(fd, &st); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil
	}
	first := checkHardlinkAt(dirfd, name, &st, path)
	if first == nil {
		first = chownChmod(fd, &st, path, e)
	}
	if !recursive || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return first
	}
	names, err := listDir(fd, path)
	if err != nil && first == nil {
		first = err
	}
	for _, n := range names {
		if err := chownAt(fd, n, filepath.Join(path, n), e, true); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// chownChmod gives the inode open as fd (O_PATH) e's owner, then e's
// mode, skipping whichever e leaves alone. It goes through
// the descriptor (safepath.Fchown, safepath.Fchmod), so it is that inode
// whatever its path names now, and no /proc is needed.
// The order and what is skipped are chownChmodNew's. The mode goes in
// raw (see applyDir).
func chownChmod(fd int, st *unix.Stat_t, path string, e entry) error {
	return chownChmodNew(fd, st, path, e.forExisting(st.Mode)) // what is there
}

// negativeMode reports a mode that denies the group what it gives others
// (systemd's mode_has_negative_permissions): a way to keep a group out
// that a process leaves behind by dropping the group. It is warned about
// and applied.
func negativeMode(mode uint32) bool { return mode&7&^(mode>>3&7) != 0 }

// warnf prints a warning that fails nothing; a variable for the tests.
var warnf = func(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "slinit-tmpfiles: warning: "+format+"\n", a...)
}

// chownChmodNew is chownChmod for an inode this run created, or with
// forExisting already applied.
func chownChmodNew(fd int, st *unix.Stat_t, path string, e entry) error {
	if err := checkHardlink(st, path); err != nil {
		return err
	}
	// As systemd's fd_set_perms: chown only what differs, since chown(2)
	// clears setuid, setgid and the file capabilities of a regular file
	// even when the owner stays (a z naming the owner a setuid binary
	// has used to strip the bit); and when both change, narrow the mode
	// to the bits the old and the new one share first, so the file is
	// never the new owner's with the old bits, or the old owner's with
	// the new ones.
	uid, gid := -1, -1
	if e.uid >= 0 && uint32(e.uid) != st.Uid {
		uid = e.uid
	}
	if e.gid >= 0 && uint32(e.gid) != st.Gid {
		gid = e.gid
	}
	doChown := uid >= 0 || gid >= 0
	mode := st.Mode & 0o7777
	if !e.keepMode {
		mode = e.mode & 0o7777
	} else if doChown && st.Mode&unix.S_IFMT != unix.S_IFDIR {
		// Deliberately unlike systemd, which sets the old mode again:
		// a file given another owner by a line that names no mode loses
		// setuid and setgid, as chown(2) leaves it. Otherwise
		// "Z /var/lib/app - svc svc" over a tree where another user
		// dropped a 4755 shell made it setuid svc.
		mode &^= 0o6000
	}
	doChmod := mode != st.Mode&0o7777
	isLink := st.Mode&unix.S_IFMT == unix.S_IFLNK
	if !isLink && (!e.keepMode || e.uid >= 0 || e.gid >= 0) && negativeMode(mode) {
		warnf("%q: mode %04o gives the group less than others (negative permissions)", path, mode)
	}
	if doChown && doChmod && !isLink {
		if m := mode & st.Mode & 0o7777; m != st.Mode&0o7777 {
			if err := safepath.Fchmod(fd, m); err != nil {
				return fmt.Errorf("%s: chmod: %w", path, err)
			}
		}
	}
	if doChown {
		if err := safepath.Fchown(fd, uid, gid); err != nil {
			return fmt.Errorf("%s: chown: %w", path, err)
		}
		if afterChownHook != nil {
			afterChownHook()
		}
	}
	// The final mode, also after a chown that cleared setuid or setgid.
	if (doChmod || doChown) && !isLink {
		if err := safepath.Fchmod(fd, mode); err != nil {
			return fmt.Errorf("%s: chmod: %w", path, err)
		}
	}
	return nil
}
