// slinit-sysusers applies systemd-sysusers.d(5) directives at boot.
// Reads /usr/lib/sysusers.d/*.conf, /usr/local/lib/sysusers.d/*.conf,
// /run/sysusers.d/*.conf, and /etc/sysusers.d/*.conf; for the same file
// name /etc overrides /run overrides /usr/local/lib overrides /usr/lib
// (systemd precedence).
//
// Implemented directives:
//
//	u Name ID GECOS HomeDir Shell   create a user (ID may be UID:GID)
//	g Name GID                       create a group
//	m Name Group                     add user to group
//	r -    Range                     IDs the automatic ones are taken from
//
// As systemd-sysusers does, every file is read before anything is
// created; then all groups are created, then all users, then all
// memberships, so a line may name a group or user declared later.
// An m line whose user or group nobody declares creates it.
//
// Delegates the actual work to shadow-utils (useradd / groupadd /
// gpasswd) so /etc/passwd + /etc/group + /etc/shadow locking is
// handled correctly. Errors when those tools are absent — matches
// what the systemd unit would experience on a minimal image.
package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/internal/confdir"
	"github.com/sunlightlinux/slinit/internal/safepath"
	"golang.org/x/sys/unix"
)

// defaultDirs is in ascending precedence: for the same file name a
// later directory overrides an earlier one (/etc > /run > /usr/lib).
var defaultDirs = []string{
	"/usr/lib/sysusers.d",
	"/usr/local/lib/sysusers.d",
	"/run/sysusers.d",
	"/etc/sysusers.d",
}

type entry struct {
	kind    string
	name    string
	idOrGid string
	gid     string // for u: GID or group name from a UID:GID ID field
	pathGID string // for u with a path as its ID: that file's GID, if usable
	gecos   string
	home    string
	shell   string
	arg     string // for m: group name; for r: range
	src     string // file:line it came from, for messages
	// locked is u!: the account is locked as well as passwordless, so
	// SSH keys and other non-password logins are refused too.
	locked bool
}

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-sysusers version %s\n", version)
		return
	}
	var dirsFlag string
	flag.StringVar(&dirsFlag, "dirs", "",
		"comma-separated sysusers.d dirs, lowest precedence first (defaults to /usr/lib+/usr/local/lib+/run+/etc/sysusers.d)")
	dryRun := flag.Bool("dry-run", false, "print actions without executing them")
	flag.BoolVar(dryRun, "n", false, "the same as --dry-run")
	catConfig := flag.Bool("cat-config", false, "print the configuration files in effect and exit")
	tldr := flag.Bool("tldr", false, "as --cat-config, without comments and empty lines")
	inline := flag.Bool("inline", false, "systemd-sysusers form: the arguments are configuration lines")
	replace := flag.String("replace", "", "systemd-sysusers form: the given configuration stands in for this file")
	root := flag.String("root", "", "operate on the system under this directory (shadow-utils get --root)")
	flag.Parse()

	dirs := defaultDirs
	if *root != "" {
		if err := setRoot(*root); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-sysusers: %v\n", err)
			os.Exit(1)
		}
		dirs = prefixDirs(rootDir, defaultDirs)
	}
	if dirsFlag != "" {
		dirs = strings.Split(dirsFlag, ",")
	}
	if *catConfig || *tldr {
		if *inline || *replace != "" || flag.NArg() > 0 {
			fmt.Fprintln(os.Stderr, "slinit-sysusers: --cat-config and --tldr take no --inline, --replace or configuration files")
			os.Exit(2)
		}
		if err := printConfig(os.Stdout, dirs, *tldr); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-sysusers: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if flag.NArg() == 0 {
		if *inline || *replace != "" {
			fmt.Fprintln(os.Stderr, "slinit-sysusers: --inline and --replace need configuration after them")
			os.Exit(2)
		}
		os.Exit(run(dirs, *dryRun, os.Stdout, os.Stderr))
	}
	// systemd-sysusers' own form, for package scripts: configuration
	// files by path or basename ("-" for standard input), or with
	// --inline the lines themselves.
	confs, cleanup, err := namedConfs(flag.Args(), *inline, collect(dirs), os.Stdin)
	if err == nil && *replace != "" {
		confs = confdir.Replace(collect(dirs), dirs, *replace, confs)
	}
	rc := 1
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-sysusers: %v\n", err)
	} else {
		rc = runNamed(confs, *dryRun, os.Stdout, os.Stderr)
	}
	cleanup() // before os.Exit, which runs no deferred call
	os.Exit(rc)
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

// namedConfs resolves systemd-sysusers' arguments into the files to read:
// a path, a basename found among known (the directories' files), "-" for
// stdin, or with inline every argument a line. Lines that do not come
// from a file are written to a private temporary one, removed by cleanup.
func namedConfs(args []string, inline bool, known map[string]string, stdin io.Reader) (map[string]string, func(), error) {
	confs := map[string]string{}
	var temps []string
	cleanup := func() {
		for _, t := range temps {
			os.Remove(t)
		}
	}
	temp := func(name string, data []byte) error {
		f, err := os.CreateTemp("", "slinit-sysusers-*.conf")
		if err != nil {
			return err
		}
		temps = append(temps, f.Name())
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		confs[name] = f.Name()
		return err
	}
	if inline {
		return confs, cleanup, temp("inline", []byte(strings.Join(args, "\n")+"\n"))
	}
	// Keyed by position, so two paths with one basename both count and
	// the files are read in command-line order, as systemd reads them.
	for i, a := range args {
		key := fmt.Sprintf("%04d-%s", i, filepath.Base(a))
		switch {
		case a == "-":
			b, err := io.ReadAll(stdin)
			if err != nil {
				return confs, cleanup, err
			}
			if err := temp(fmt.Sprintf("%04d-stdin", i), b); err != nil {
				return confs, cleanup, err
			}
		case strings.Contains(a, "/"):
			confs[key] = a
		default:
			p, ok := known[a]
			if !ok {
				return confs, cleanup, fmt.Errorf("no configuration file %s", a)
			}
			confs[key] = p
		}
	}
	return confs, cleanup, nil
}

// run reads every file first and only then touches the account
// database, in the order systemd-sysusers uses: all groups, then all
// users, then all memberships. A line may therefore refer to a group
// or user declared later in the same file or in a later file.
func run(dirs []string, dryRun bool, stdout, stderr io.Writer) int {
	return runNamed(collect(dirs), dryRun, stdout, stderr)
}

// runNamed is run over the given files (basename to path).
func runNamed(confs map[string]string, dryRun bool, stdout, stderr io.Writer) int {
	names := make([]string, 0, len(confs))
	for n := range confs {
		names = append(names, n)
	}
	sort.Strings(names)

	var applied, failed int
	// The credential sysusers.extra is one more file, read after the
	// others whatever their names, as systemd's read_credential_lines.
	if dir, ok := os.LookupEnv("CREDENTIALS_DIRECTORY"); ok {
		p := filepath.Join(dir, "sysusers.extra")
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			fmt.Fprintf(stderr, "slinit-sysusers: $CREDENTIALS_DIRECTORY %q is not an absolute, normalized path\n", dir)
			failed++
		} else if _, err := os.Stat(p); err == nil {
			const key = "\x00credential" // not a file name, so no clash
			confs[key] = p
			names = append(names, key)
		}
	}
	p := newPlan()
	for _, name := range names {
		file := confs[name]
		entries, bad, err := parseFile(file, stderr)
		failed += bad
		if err != nil {
			fmt.Fprintf(stderr, "slinit-sysusers: parse %s: %v\n", file, err)
			failed++
			continue
		}
		for _, e := range entries {
			p.add(e, stderr)
		}
	}
	p.addImplicit()
	var rs []idRange
	for _, r := range p.ranges {
		if rg, err := parseRange(r.arg); err == nil {
			rs = append(rs, rg)
		}
	}
	setPool(rs)
	p.resolvePaths()
	if len(rs) > 0 {
		p.reserveIDs()
	}

	for _, e := range p.ordered() {
		if dryRun {
			fmt.Fprintf(stdout, "would %s %s\n", e.kind, e.name)
			continue
		}
		if err := apply(e, stderr); err != nil {
			fmt.Fprintf(stderr, "slinit-sysusers: %s %s: %v\n", e.kind, e.name, err)
			failed++
			continue
		}
		applied++
	}
	if !dryRun {
		fmt.Fprintf(stderr, "slinit-sysusers: %d applied, %d failed\n", applied, failed)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// plan is the merged content of every file, split by directive type
// as systemd-sysusers keeps it: one user and one group per name (the
// first declaration wins), one membership per user/group pair.
type plan struct {
	ranges, groups, users, members, other []entry
	groupIdx, userIdx                     map[string]int
	memberSeen                            map[[2]string]bool
}

func newPlan() *plan {
	return &plan{
		groupIdx:   make(map[string]int),
		userIdx:    make(map[string]int),
		memberSeen: make(map[[2]string]bool),
	}
}

func (p *plan) add(e entry, warn io.Writer) {
	switch e.kind {
	case "u", "g":
		list, idx, what := &p.users, p.userIdx, "user"
		if e.kind == "g" {
			list, idx, what = &p.groups, p.groupIdx, "group"
		}
		if i, ok := idx[e.name]; ok {
			// Identical lines are fine; a different one loses to the
			// first, with a warning (systemd-sysusers does the same).
			if prev := (*list)[i]; !sameEntry(prev, e) {
				fmt.Fprintf(warn, "slinit-sysusers: %s: conflict with earlier configuration for %s '%s' in %s, ignoring line\n",
					e.src, what, e.name, prev.src)
			}
			return
		}
		idx[e.name] = len(*list)
		*list = append(*list, e)
	case "m":
		key := [2]string{e.name, e.arg}
		if p.memberSeen[key] {
			return
		}
		p.memberSeen[key] = true
		p.members = append(p.members, e)
	case "r":
		p.ranges = append(p.ranges, e)
	default:
		p.other = append(p.other, e)
	}
}

// sameEntry compares two declarations ignoring where they came from.
func sameEntry(a, b entry) bool {
	a.src, b.src = "", ""
	return a == b
}

// addImplicit declares the users and groups that m lines name but no
// u or g line does, as systemd-sysusers' add_implicit() does. A group
// named by a u line is not added: useradd creates it with the user.
func (p *plan) addImplicit() {
	for _, m := range p.members {
		if _, ok := p.userIdx[m.name]; !ok {
			p.add(entry{kind: "u", name: m.name, src: m.src}, io.Discard)
		}
		if m.arg == "" {
			continue
		}
		_, isUser := p.userIdx[m.arg]
		_, isGroup := p.groupIdx[m.arg]
		if !isUser && !isGroup {
			p.add(entry{kind: "g", name: m.arg, src: m.src}, io.Discard)
		}
	}
}

// resolvePaths replaces the IDs that are paths by the owner of that file (u:
// its UID; g: its GID) when that is a free system ID; otherwise, or when the
// file is missing, the ID is allocated, as sysusers.d(5) has it. After the r
// lines of every file are known: they say which IDs can be taken.
func (p *plan) resolvePaths() {
	for _, list := range [][]entry{p.groups, p.users} {
		for i := range list {
			resolvePath(&list[i])
		}
	}
}

func resolvePath(e *entry) {
	if !strings.HasPrefix(e.idOrGid, "/") {
		return
	}
	if e.kind == "u" {
		e.pathGID = groupIDFromPath(e.idOrGid)
	}
	e.idOrGid = idFromPath(*e)
}

// reserveIDs claims the IDs u and g lines name, for accounts that do not
// exist yet, so the pool does not hand one out to an earlier line that
// takes any.
func (p *plan) reserveIDs() {
	for _, e := range p.groups {
		if !fileHasName(groupFile, e.name) {
			reservedIDs["g"+e.idOrGid] = true
		}
	}
	for _, e := range p.users {
		if !fileHasName(passwdFile, e.name) {
			reservedIDs["u"+e.idOrGid] = true
			if e.gid == "" { // the group made with the user
				reservedIDs["g"+e.idOrGid] = true
			}
		}
	}
}

// ordered returns the entries in application order: ranges, groups,
// users, memberships, then lines of an unknown type (which fail).
// A user whose primary group is another user's group (u foo -:bar
// with u bar but no g bar) comes after that user, whose useradd
// creates the group.
func (p *plan) ordered() []entry {
	out := make([]entry, 0, len(p.ranges)+len(p.groups)+len(p.users)+len(p.members)+len(p.other))
	out = append(out, p.ranges...)
	out = append(out, p.groups...)
	done := make([]bool, len(p.users))
	var visit func(i int)
	visit = func(i int) {
		if done[i] {
			return
		}
		done[i] = true
		u := p.users[i]
		if _, isGroup := p.groupIdx[u.gid]; !isGroup && u.gid != "" {
			if j, ok := p.userIdx[u.gid]; ok {
				visit(j)
			}
		}
		out = append(out, u)
	}
	for i := range p.users {
		visit(i)
	}
	out = append(out, p.members...)
	return append(out, p.other...)
}

func collect(dirs []string) map[string]string {
	out := make(map[string]string)
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
				continue
			}
			out[e.Name()] = filepath.Join(d, e.Name())
		}
	}
	return out
}

// parseFile reads one configuration file. A line that does not parse is
// reported to warn as FILE:LINE and counted in bad, and the rest of the
// file still counts, as systemd-sysusers goes on past a bad line: the
// whole file used to be dropped for one.
func parseFile(path string, warn io.Writer) ([]entry, int, error) {
	// Read whole: a bufio.Scanner stops at a line over 64 KiB, and the
	// file's other lines went with it.
	data, err := readFile(path)
	if err != nil {
		return nil, 0, err
	}
	var out []entry
	bad := 0
	lineno := 0
	for _, raw := range strings.Split(string(data), "\n") {
		lineno++
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' {
			continue
		}
		e, err := parseLine(line)
		if err != nil {
			fmt.Fprintf(warn, "slinit-sysusers: %s:%d: %v, ignoring line\n", path, lineno, err)
			bad++
			continue
		}
		e.src = fmt.Sprintf("%s:%d", path, lineno)
		out = append(out, e)
	}
	return out, bad, nil
}

func parseLine(line string) (entry, error) {
	fields, err := splitFields(line)
	if err != nil {
		return entry{}, err
	}
	if len(fields) < 2 {
		return entry{}, fmt.Errorf("need at least Type and Name, got %q", line)
	}
	// Words after the sixth: the line is wrong (a GECOS with spaces
	// that was not quoted shifts every column after it), and
	// systemd-sysusers refuses it as "Trailing garbage".
	if len(fields) > 6 {
		return entry{}, fmt.Errorf("trailing garbage after the shell column: %q", strings.Join(fields[6:], " "))
	}
	for i := 2; i < len(fields); i++ {
		if fields[i] == "" { // '' is an empty column, as "-"
			fields[i] = "-"
		}
	}
	for i := 1; i < len(fields); i++ {
		// Name, ID, GECOS, home and shell, as systemd expands them.
		if i == 1 && fields[1] == "-" {
			continue
		}
		v, err := expandSpecifiers(fields[i])
		if err != nil {
			return entry{}, fmt.Errorf("failed to replace specifiers in '%s': %w", fields[i], err)
		}
		fields[i] = v
	}
	if strings.HasPrefix(fields[0], "r") {
		if fields[0] != "r" {
			return entry{}, fmt.Errorf("flag '!' not permitted on lines of type 'r'")
		}
		if fields[1] != "-" {
			return entry{}, fmt.Errorf("lines of type 'r' don't take a name field")
		}
		if len(fields) < 3 || fields[2] == "-" {
			return entry{}, fmt.Errorf("lines of type 'r' require an ID range in the third field")
		}
		if slices.ContainsFunc(fields[3:], func(f string) bool { return f != "-" }) {
			return entry{}, fmt.Errorf("lines of type 'r' don't take a GECOS, home directory or login shell field")
		}
		if _, err := parseRange(fields[2]); err != nil {
			return entry{}, fmt.Errorf("invalid UID range %s", fields[2])
		}
	}
	e := entry{kind: fields[0], name: fields[1]}
	if e.name != "-" || e.kind != "r" {
		if !validName(e.name) {
			return entry{}, fmt.Errorf("'%s' is not a valid user or group name", e.name)
		}
	}
	// "u!" is a u line for a fully locked account. It used to be an
	// unknown type, so those users (bin, daemon, polkitd, ... on a
	// typical system) were never created as declared.
	if e.kind == "u!" {
		e.kind, e.locked = "u", true
	}
	if len(fields) > 2 && fields[2] != "-" {
		e.idOrGid = fields[2]
	}
	// sysusers.d(5): a u line's ID may be UID:GID, the GID part being
	// a number or a group name.
	// UID:GID; an absolute path is taken whole, colons and all, as
	// systemd-sysusers takes it (uid_path), and only another ID is split.
	if e.kind == "u" && !strings.HasPrefix(e.idOrGid, "/") {
		if uid, gid, ok := strings.Cut(e.idOrGid, ":"); ok {
			e.idOrGid, e.gid = uid, gid
			if e.idOrGid == "-" {
				e.idOrGid = ""
			}
			if !validID(gid) && !validName(gid) {
				return entry{}, fmt.Errorf("failed to parse GID: '%s'", gid)
			}
		}
	}
	// The ID of a u or g line is a number the kernel can have, or a path
	// (resolvePath); anything else was passed to useradd, which then
	// failed with its own message, after the group of the user had been
	// made. systemd-sysusers refuses the line: "Failed to parse UID".
	if (e.kind == "u" || e.kind == "g") && e.idOrGid != "" && !strings.HasPrefix(e.idOrGid, "/") && !validID(e.idOrGid) {
		what := "UID"
		if e.kind == "g" {
			what = "GID"
		}
		return entry{}, fmt.Errorf("failed to parse %s: '%s'", what, e.idOrGid)
	}
	if e.kind == "m" && !validName(e.idOrGid) {
		return entry{}, fmt.Errorf("'%s' is not a valid user or group name", e.idOrGid)
	}
	if len(fields) > 3 && fields[3] != "-" && !validGECOS(fields[3]) {
		return entry{}, fmt.Errorf("'%s' is not a valid GECOS field", fields[3])
	}
	if len(fields) > 4 && fields[4] != "-" && !validHome(simplifyPath(fields[4])) {
		return entry{}, fmt.Errorf("'%s' is not a valid home directory field", fields[4])
	}
	if len(fields) > 5 && fields[5] != "-" {
		if sh := simplifyPath(fields[5]); !validHome(sh) || sh == "/" || strings.HasSuffix(sh, "/..") {
			return entry{}, fmt.Errorf("'%s' is not a valid login shell field", fields[5])
		}
	}
	if len(fields) > 3 && fields[3] != "-" {
		e.gecos = fields[3]
	}
	if len(fields) > 4 && fields[4] != "-" {
		e.home = fields[4]
	}
	if len(fields) > 5 && fields[5] != "-" {
		e.shell = fields[5]
	}
	// For `m` the second field is the group name; parseLine already
	// captured it as e.idOrGid. Copy across for clarity.
	if e.kind == "m" {
		e.arg = e.idOrGid
	}
	if e.kind == "r" {
		e.arg = e.idOrGid // range like "500-800"
	}
	return e, nil
}

// splitFields splits a line into columns as systemd-sysusers does, with
// extract_many_words(EXTRACT_UNQUOTE): words are separated by
// whitespace, single or double quotes keep whitespace in one (a pair of quotes
// alone is an empty word), and a backslash takes the next character
// literally, inside quotes too. An unterminated quote or a trailing
// backslash is an error, as there.
func splitFields(line string) ([]string, error) {
	var out []string
	var buf strings.Builder
	inWord, backslash := false, false
	var quote byte
	// Byte by byte: a name that is no UTF-8 is to be refused, not repaired.
	for i := 0; i < len(line); i++ {
		r := line[i]
		switch {
		case backslash:
			buf.WriteByte(r)
			backslash = false
		case quote != 0:
			switch r {
			case quote:
				quote = 0
			case '\\':
				backslash = true
			default:
				buf.WriteByte(r)
			}
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inWord {
				out = append(out, buf.String())
				buf.Reset()
				inWord = false
			}
		default:
			inWord = true
			switch r {
			case '\'', '"':
				quote = r
			case '\\':
				backslash = true
			default:
				buf.WriteByte(r)
			}
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if backslash {
		return nil, fmt.Errorf("trailing backslash")
	}
	if inWord {
		out = append(out, buf.String())
	}
	return out, nil
}

// idFromPath is the ID a path names, or "" to allocate one. As
// systemd-sysusers, a candidate that is 0, outside the range IDs are
// allocated from (systemID) or already
// someone's is not used: useradd --uid 0 failed with "not unique" and
// left the user uncreated.
func idFromPath(e entry) string {
	var st syscall.Stat_t
	if err := statInRoot(e.idOrGid, &st); err != nil {
		return ""
	}
	id, file, db := st.Uid, passwdFile, "passwd"
	if e.kind == "g" {
		id, file, db = st.Gid, groupFile, "group"
	}
	if !systemID(e.kind, id) {
		return ""
	}
	n := strconv.FormatUint(uint64(id), 10)
	if fileHasID(file, n) || nssLookup(db, n) || claimedIDs[e.kind+n] {
		return ""
	}
	// uid_is_ok's check_with_gid: a UID that is the GID of a group of
	// another name is left free, so that the group named after the user
	// can get the same number.
	if e.kind == "u" {
		if g := groupNameForGID(n); g != "" && g != e.name {
			return ""
		}
	}
	claimedIDs[e.kind+n] = true // a second line naming the same file allocates
	return n
}

// groupIDFromPath is the GID of the file path, for the group of a user
// whose UID comes from it, or "" when it is no system one. Whether it is
// free is seen when the group is made.
func groupIDFromPath(path string) string {
	var st syscall.Stat_t
	if err := statInRoot(path, &st); err != nil || !systemID("g", st.Gid) {
		return ""
	}
	return strconv.FormatUint(uint64(st.Gid), 10)
}

// systemID reports whether id is one that could be allocated: one of the r
// lines when there are any, else one of the system range of login.defs, with
// the defaults of the shadow-utils.
func systemID(kind string, id uint32) bool {
	if len(idPool) > 0 {
		return id != 0 && id != 0xFFFF && slices.ContainsFunc(idPool, func(r idRange) bool { return r.lo <= id && id <= r.hi })
	}
	key := "SYS_UID_"
	if kind == "g" {
		key = "SYS_GID_"
	}
	return id != 0 && id >= loginDefsID(key+"MIN", 101) && id <= loginDefsID(key+"MAX", 999)
}

// claimedIDs are the IDs path lines have taken in this run ("u1234",
// "g1234"): free in the database but promised to an earlier line.
var claimedIDs = map[string]bool{}

// reservedIDs are the IDs u and g lines name, in the same form; allocID
// leaves them to those lines.
var reservedIDs = map[string]bool{}

// loginDefsPath is shadow's configuration; a variable for the tests.
var loginDefsPath = "/etc/login.defs"

// loginDefsID is key from login.defs, def when unset.
func loginDefsID(key string, def uint32) uint32 {
	if b, err := readFile(loginDefsPath); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			l, _, _ = strings.Cut(l, "#")
			f := strings.Fields(l)
			if len(f) == 2 && f[0] == key {
				if n, err := strconv.ParseUint(f[1], 10, 32); err == nil {
					return uint32(n)
				}
			}
		}
	}
	return def
}

// fileHasID reports whether a passwd- or group-format file has an entry
// with ID id (the third field).
func fileHasID(path, id string) bool {
	b, err := readFile(path)
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Split(l, ":"); len(f) > 2 && f[2] == id {
			return true
		}
	}
	return false
}

func apply(e entry, warn io.Writer) error {
	switch e.kind {
	case "u":
		return applyUser(e, warn)
	case "g":
		return applyGroup(e, warn)
	case "m":
		return applyMembership(e)
	case "r":
		return nil // the ranges are read once, into idPool, before anything is applied
	default:
		return fmt.Errorf("unsupported type %q", e.kind)
	}
}

func applyUser(e entry, warn io.Writer) error {
	if userExists(e.name) {
		return resumeUser(e)
	}
	// The ID is a suggestion, as systemd-sysusers' uid_is_ok has it: one
	// that is someone else's already is not used, and one is allocated.
	// useradd --uid failed "not unique" and left the user uncreated. Nor is
	// one that is the number of a group, when the user is still to get its
	// own: the two could not have the same.
	ownGroup := e.gid == "" && !groupExists(e.name)
	if e.idOrGid != "" && (idTaken(passwdFile, "passwd", e.idOrGid) || ownGroup && idTaken(groupFile, "group", e.idOrGid)) {
		fmt.Fprintf(warn, "slinit-sysusers: Suggested user ID %s for %s already used.\n", e.idOrGid, e.name)
		e.idOrGid = ""
	}
	if _, err := lookPath("useradd"); err != nil {
		return fmt.Errorf("useradd(8) not in PATH — shadow-utils required")
	}
	// The other way round, a user without an ID gets the number of the
	// group of its name, if free ("g render 105", "u render -").
	if e.idOrGid == "" && e.gid == "" {
		e.idOrGid = freeUIDOfGroup(e.name)
	}
	// A user whose group does not exist yet gets a group of the same
	// number if that is free, as systemd-sysusers makes them: "u nobody
	// 65534" is nobody:nobody 65534:65534. useradd --system gives the
	// group a number of its own from the system range.
	gid := ""
	if n := e.pathGID; ownGroup && n != "" && !claimedIDs["g"+n] &&
		!idTaken(groupFile, "group", n) && !idTaken(passwdFile, "passwd", n) {
		// The group of the file whose UID the user takes comes first, and
		// serves for the UID when that was no good.
		gid = n
		if e.idOrGid == "" && !claimedIDs["u"+n] && !reservedIDs["u"+n] {
			e.idOrGid = n
		}
	}
	if e.idOrGid == "" && len(idPool) > 0 {
		// r lines name the pool automatic IDs come from; the number must
		// be free as both.
		id, err := allocID("u", ownGroup && gid == "")
		if err != nil {
			return err
		}
		e.idOrGid = id
		if gid == "" {
			gid = id
		}
	} else if _, err := strconv.ParseUint(e.idOrGid, 10, 32); gid == "" && err == nil && !idTaken(groupFile, "group", e.idOrGid) {
		gid = e.idOrGid
	}
	if err := ensureShadow("shadow", "gshadow"); err != nil {
		return err
	}
	// The group first, as systemd-sysusers writes them: useradd writes it
	// after the user, so on a full disk the user was there and the group,
	// whose number a later line could then get, was not. A group alone is
	// taken up by the next run.
	if ownGroup {
		if err := addGroup(e.name, gid); err != nil {
			return err
		}
		if e.idOrGid == "" {
			e.idOrGid = freeUIDOfGroup(e.name)
		}
	}
	if !e.locked {
		return runCmd("useradd", userAddArgs(e)...)
	}
	// A u! account is made in two steps, and marked until the second is
	// done: one that is there without the mark is left as it is, so a
	// failure or a power cut in between would leave it open for good.
	made := e
	made.gecos, made.shell = unfinishedGECOS, unfinishedShell
	if err := runCmd("useradd", userAddArgs(made)...); err != nil {
		return err
	}
	return finishUser(e)
}

// unfinishedGECOS and unfinishedShell mark a u! account that is not locked
// yet. The comment alone does not: it is a text anybody may have.
const (
	unfinishedGECOS = "account not yet locked (slinit-sysusers)"
	unfinishedShell = "/sbin/nologin"
)

// resumeUser finishes the account of e, which exists, if it is one this
// tool began and did not lock. Any other is left as it is.
func resumeUser(e entry) error {
	uid, gid, gecos, shell := fileUser(e.name)
	if gecos != unfinishedGECOS || shell != unfinishedShell {
		return nil
	}
	e.idOrGid = uid // the one it got: it decides the default shell
	if err := ensureShadow("shadow", "gshadow"); err != nil {
		return err
	}
	// The group was made first, but a power cut can lose the older of two
	// files too. The account keeps its GID unless that is another's now; a
	// group of its name may be there since, with another number.
	if e.gid == "" {
		if !groupExists(e.name) {
			n := gid
			if idTaken(groupFile, "group", n) {
				n = ""
			}
			if err := addGroup(e.name, n); err != nil {
				return err
			}
		}
		if g := groupNameForGID(gid); g != e.name {
			if err := runCmd("usermod", "--gid", e.name, e.name); err != nil {
				return err
			}
		}
	}
	return finishUser(e)
}

// addGroup makes the group of a user, with the number gid or, when that
// is "", one groupadd picks.
func addGroup(name, gid string) error {
	if _, err := lookPath("groupadd"); err != nil {
		return fmt.Errorf("groupadd(8) not in PATH — shadow-utils required")
	}
	args := []string{"--system"}
	if gid != "" {
		args = append(args, "--gid", gid)
	}
	return runCmd("groupadd", append(args, name)...)
}

// freeUIDOfGroup is the number of the group called name when no user has
// it or is to get it, or "".
func freeUIDOfGroup(name string) string {
	n := groupGID(name)
	if n == "" || claimedIDs["u"+n] || reservedIDs["u"+n] || idTaken(passwdFile, "passwd", n) {
		return ""
	}
	return n
}

// finishUser locks an account made with unfinishedGECOS and then, in a
// step of its own so that the mark goes last, gives it its real comment
// and shell.
func finishUser(e entry) error {
	if e.locked {
		// systemd-sysusers locks a u! account with an expiry date of day
		// 1, which ends logins by any means, not only by password. useradd
		// takes --expiredate but with --system writes none, so usermod.
		if err := runCmd("usermod", "--expiredate", "1", e.name); err != nil {
			return err
		}
	}
	return runCmd("usermod", "--comment", e.gecos, "--shell", loginShell(e), e.name)
}

// ensureShadow makes the given files next to passwd when they are
// missing, empty and with mode 0000 as systemd-sysusers makes them.
// Without them the shadow-utils keep passwords in passwd and group, which
// all can read, and usermod cannot set an expiry date.
func ensureShadow(names ...string) error {
	dir := filepath.Dir(passwdFile)
	var dfd int
	var err error
	if rootDir != "" {
		dfd, err = safepath.OpenInRoot(rootDir, "etc", unix.O_RDONLY|unix.O_DIRECTORY)
	} else {
		dfd, err = unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer unix.Close(dfd)
	for _, n := range names {
		fd, err := unix.Openat(dfd, n, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.EEXIST {
			continue
		}
		if err != nil {
			return fmt.Errorf("create %s: %w", filepath.Join(dir, n), err)
		}
		unix.Close(fd)
	}
	return nil
}

// userAddArgs builds useradd's argv for e. Without a group in the line
// the primary group is the one of the user's name, which is there by now:
// left to itself useradd makes one only if login.defs has USERGROUPS_ENAB
// yes, and otherwise puts every account in the one group it has as a
// default.
func userAddArgs(e entry) []string {
	args := []string{"--system"}
	if e.idOrGid != "" {
		args = append(args, "--uid", e.idOrGid)
	}
	if e.gid != "" {
		args = append(args, "--gid", e.gid)
	} else {
		args = append(args, "--gid", e.name)
	}
	if e.gecos != "" {
		args = append(args, "--comment", e.gecos)
	}
	// sysusers.d(5): the home directory is "/" when none is given (useradd
	// made it /home/NAME), and it is only recorded, never created.
	home := "/"
	if e.home != "" {
		home = simplifyPath(e.home)
	}
	args = append(args, "--home-dir", home, "--no-create-home")
	return append(args, "--shell", loginShell(e), e.name)
}

// loginShell is the shell of e's account.
func loginShell(e entry) string {
	switch {
	case e.shell != "":
		return e.shell
	case e.idOrGid == "0":
		// pick_shell: the account of UID 0 gets a shell that logs in.
		return defaultRootShell()
	}
	return "/sbin/nologin"
}

// defaultRootShell is systemd's default_root_shell: bash when the
// system has it, /bin/sh otherwise. A variable so a test can fix it.
var defaultRootShell = func() string {
	if _, err := os.Stat(filepath.Join(rootDir, "/bin/bash")); err == nil {
		return "/bin/bash"
	}
	return "/bin/sh"
}

// simplifyPath is systemd's path_simplify: repeated slashes and "."
// components go, and so does a trailing slash; ".." is kept.
func simplifyPath(p string) string {
	var parts []string
	for _, c := range strings.Split(p, "/") {
		if c != "" && c != "." {
			parts = append(parts, c)
		}
	}
	out := strings.Join(parts, "/")
	if strings.HasPrefix(p, "/") {
		return "/" + out
	}
	if out == "" {
		return "."
	}
	return out
}

func applyGroup(e entry, warn io.Writer) error {
	if groupExists(e.name) {
		return nil
	}
	// As for a user (gid_is_ok): a GID already someone else's is not
	// used, and one is allocated.
	if e.idOrGid != "" && idTaken(groupFile, "group", e.idOrGid) {
		fmt.Fprintf(warn, "slinit-sysusers: Suggested group ID %s for %s already used.\n", e.idOrGid, e.name)
		e.idOrGid = ""
	}
	if e.idOrGid == "" && len(idPool) > 0 {
		id, err := allocID("g", false)
		if err != nil {
			return err
		}
		e.idOrGid = id
	}
	if err := ensureShadow("gshadow"); err != nil {
		return err
	}
	return addGroup(e.name, e.idOrGid)
}

func applyMembership(e entry) error {
	if e.arg == "" {
		return fmt.Errorf("m: missing group name")
	}
	// gpasswd writes the files again for a member too, which fails at
	// every boot where /etc is read-only.
	if isMember(e.name, e.arg) {
		return nil
	}
	if _, err := lookPath("gpasswd"); err != nil {
		return fmt.Errorf("gpasswd(8) not in PATH — shadow-utils required")
	}
	return runCmd("gpasswd", "-a", e.name, e.arg)
}

// The account database and the shadow-utils tools, as variables so
// tests can point them at a scratch tree and a fake runner.
var (
	passwdFile = "/etc/passwd"
	groupFile  = "/etc/group"
	lookPath   = exec.LookPath
	runCmd     = func(bin string, args ...string) error {
		cmd := exec.Command(bin, withRoot(args)...)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
)

// nssLookup asks the name service switch (getent) whether db
// ("passwd" or "group") knows name. systemd-sysusers checks through
// NSS too: an account that lives in LDAP, sssd or userdb exists even
// though /etc/passwd does not list it, and creating a local system
// account of the same name would shadow it. A system without getent
// falls back to the files alone.
var nssLookup = func(db, name string) bool {
	if rootDir != "" {
		return false // the host's NSS says nothing about another tree
	}
	bin, err := exec.LookPath("getent")
	if err != nil {
		return false
	}
	return exec.Command(bin, db, name).Run() == nil
}

// idTaken reports whether a numeric ID is in use in db ("passwd" or
// "group"): in its file, or through NSS (getent takes an ID too).
func idTaken(file, db, id string) bool {
	if _, err := strconv.ParseUint(id, 10, 32); err != nil {
		return false // not a number: useradd judges it
	}
	return fileHasID(file, id) || nssLookup(db, id)
}

func userExists(name string) bool {
	return fileHasName(passwdFile, name) || nssLookup("passwd", name)
}

func groupExists(name string) bool {
	return fileHasName(groupFile, name) || nssLookup("group", name)
}

func fileHasName(path, name string) bool {
	// Read whole: a group with very many members is a line over the 64
	// KiB a bufio.Scanner takes, and the names after it were not seen.
	b, err := readFile(path)
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if idx := strings.IndexByte(l, ':'); idx > 0 && l[:idx] == name {
			return true
		}
	}
	return false
}

// validName is systemd's valid_user_group_name in its strict form, the
// one systemd-sysusers applies: a letter or "_" first, then letters,
// digits, "_" and "-", at most 31 bytes (utmp's ut_user). No name can
// start with "-", so none reaches useradd or groupadd as an option.
func validName(n string) bool {
	if n == "" || len(n) > 31 {
		return false
	}
	for i, c := range []byte(n) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case i > 0 && (c >= '0' && c <= '9' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// hasControl reports a C0 control character or DEL, systemd's
// string_has_cc, or invalid UTF-8.
func hasControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, c := range []byte(s) {
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

// validGECOS is systemd's valid_gecos: no control character, no ":"
// (the passwd field separator).
func validGECOS(s string) bool {
	return !hasControl(s) && !strings.Contains(s, ":")
}

// validHome is systemd's valid_home, for a path already simplified:
// absolute, no ".." component, no control character, no ":".
func validHome(p string) bool {
	if !strings.HasPrefix(p, "/") || hasControl(p) || strings.Contains(p, ":") {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		if c == ".." {
			return false
		}
	}
	return true
}

// fileUser is what the passwd file has for the account called name.
func fileUser(name string) (uid, gid, gecos, shell string) {
	b, _ := readFile(passwdFile)
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Split(l, ":"); len(f) > 6 && f[0] == name {
			return f[2], f[3], f[4], f[6]
		}
	}
	return "", "", "", ""
}

// groupGID is the GID of the group called name in the group file, or "".
func groupGID(name string) string {
	b, _ := readFile(groupFile)
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Split(l, ":"); len(f) > 2 && f[0] == name {
			return f[2]
		}
	}
	return ""
}

// isMember reports whether the group file lists user in group.
func isMember(user, group string) bool {
	b, _ := readFile(groupFile)
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Split(l, ":"); len(f) > 3 && f[0] == group {
			return slices.Contains(strings.Split(strings.TrimSpace(f[3]), ","), user)
		}
	}
	return false
}

// groupNameForGID is the name of the group with GID gid, from the group
// file or NSS, or "".
func groupNameForGID(gid string) string {
	if b, err := readFile(groupFile); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Split(l, ":"); len(f) > 2 && f[2] == gid {
				return f[0]
			}
		}
	}
	return nssGroupName(gid)
}

// nssGroupName asks NSS (getent) for the name of group gid; a variable
// for the tests.
var nssGroupName = func(gid string) string {
	if rootDir != "" {
		return ""
	}
	bin, err := exec.LookPath("getent")
	if err != nil {
		return ""
	}
	out, err := exec.Command(bin, "group", gid).Output()
	if err != nil {
		return ""
	}
	name, _, _ := strings.Cut(string(out), ":")
	return name
}

// idRange is an inclusive range of IDs from an r line.
type idRange struct{ lo, hi uint32 }

// idPool is the pool of the r lines, empty when there are none: the IDs
// are then left to useradd and groupadd, which take them from
// SYS_UID_MIN..SYS_UID_MAX of login.defs.
var idPool []idRange

// parseRange reads "N" or "FROM-TO", decimal. As for systemd, 65535 and
// 4294967295 cannot be either end: they are (uid_t) -1, "no ID", in 16
// and 32 bits. Inside a range 65535 is skipped, and so is 0 (allocID).
func parseRange(s string) (idRange, error) {
	from, to, two := strings.Cut(s, "-")
	lo, err := strconv.ParseUint(from, 10, 32)
	if err != nil {
		return idRange{}, err
	}
	hi := lo
	if two {
		if hi, err = strconv.ParseUint(to, 10, 32); err != nil {
			return idRange{}, err
		}
	}
	if lo > hi || hi == 0xFFFFFFFF || lo == 0xFFFF || hi == 0xFFFF {
		return idRange{}, fmt.Errorf("bad range %q", s)
	}
	return idRange{uint32(lo), uint32(hi)}, nil
}

// maxProbes bounds the accounts looked up through NSS for one ID.
const maxProbes = 1024

// allocID picks the highest free ID of the pool, as systemd-sysusers
// searches downwards. kind is "u" or "g"; with both the ID must be free
// as a UID and as a GID. Used IDs come from the files, a candidate is
// then asked of NSS too.
func allocID(kind string, both bool) (string, error) {
	asUser, asGroup := kind == "u", kind == "g" || both
	used := map[uint32]bool{}
	collect := func(file string) {
		b, _ := readFile(file)
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Split(l, ":"); len(f) > 2 {
				if n, err := strconv.ParseUint(f[2], 10, 32); err == nil {
					used[uint32(n)] = true
				}
			}
		}
	}
	if asUser {
		collect(passwdFile)
	}
	if asGroup {
		collect(groupFile)
	}
	probes := 0
	for _, r := range idPool {
		for id := uint64(r.hi); id >= uint64(r.lo) && id > 0; id-- {
			n := strconv.FormatUint(id, 10)
			if id == 0xFFFF || used[uint32(id)] ||
				asUser && (claimedIDs["u"+n] || reservedIDs["u"+n]) ||
				asGroup && (claimedIDs["g"+n] || reservedIDs["g"+n]) {
				continue
			}
			if probes++; probes > maxProbes {
				return "", fmt.Errorf("no free ID found in the r ranges after %d lookups", maxProbes)
			}
			if asUser && nssLookup("passwd", n) || asGroup && nssLookup("group", n) {
				continue
			}
			if asUser {
				claimedIDs["u"+n] = true
			}
			if asGroup {
				claimedIDs["g"+n] = true
			}
			return n, nil
		}
	}
	return "", fmt.Errorf("no free ID in the r ranges")
}

// setPool makes rs the pool, highest range first: IDs are taken from the
// top down.
func setPool(rs []idRange) {
	idPool = append(idPool[:0], rs...)
	sort.Slice(idPool, func(i, j int) bool { return idPool[i].hi > idPool[j].hi })
}

// rootDir is --root: the tree the account database lives in. Empty for
// the running system. The shadow-utils get --root too, and chroot into
// it, so the files are edited in place with their own locking.
var rootDir string

// setRoot makes dir the root; "/" is no root at all. The files and the
// login.defs are then those of the tree.
func setRoot(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return fmt.Errorf("--root %s: not a directory", dir)
	}
	if abs == "/" {
		return nil
	}
	rootDir = abs
	passwdFile = filepath.Join(abs, "etc/passwd")
	groupFile = filepath.Join(abs, "etc/group")
	loginDefsPath = filepath.Join(abs, "etc/login.defs")
	// The specifiers %m, %o, %w ... describe the tree too; the boot ID
	// and the host name stay the running system's, as in systemd.
	machineIDPath = filepath.Join(abs, "etc/machine-id")
	osReleasePath = prefixDirs(abs, osReleasePath)
	return nil
}

// prefixDirs puts root in front of every directory.
func prefixDirs(root string, dirs []string) []string {
	out := make([]string, len(dirs))
	for i, d := range dirs {
		out[i] = filepath.Join(root, d)
	}
	return out
}

// withRoot is the argv of a shadow-utils tool under --root: its own
// option comes first, before the account options.
func withRoot(args []string) []string {
	if rootDir == "" {
		return args
	}
	return append([]string{"--root", rootDir}, args...)
}

// statInRoot is stat(2) of path as seen from the root: ".." and
// symlinks, absolute ones too, stay inside it, so a tree that is
// someone else's cannot name the host's files.
func statInRoot(path string, st *syscall.Stat_t) error {
	if rootDir == "" {
		return syscall.Stat(path, st)
	}
	fd, err := safepath.OpenInRoot(rootDir, path, unix.O_PATH)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Fstat(fd, st)
}

// readFile is os.ReadFile, except that a file inside the --root tree is
// read as the tree sees it: a link in it pointing at an absolute path
// means that path in the tree, not on the host.
func readFile(path string) ([]byte, error) {
	f, err := openFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// openFile is os.Open with the same rule as readFile.
func openFile(path string) (*os.File, error) {
	if rootDir != "" {
		if rel, err := filepath.Rel(rootDir, path); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			fd, err := safepath.OpenInRoot(rootDir, rel, syscall.O_RDONLY)
			if err != nil {
				return nil, err
			}
			return os.NewFile(uintptr(fd), path), nil
		}
	}
	return os.Open(path)
}

// validID is a decimal UID or GID: 32 bits, but neither (uid_t) -1 nor
// the 16-bit one, which systemd's uid_is_valid() refuses too.
func validID(s string) bool {
	n, err := strconv.ParseUint(s, 10, 32)
	return err == nil && n != 0xFFFF && n != 0xFFFFFFFF
}
