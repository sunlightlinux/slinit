// slinit-delta finds the configuration files an administrator (or
// another package) overrides, masks, redirects or extends, as
// systemd-delta(1) does: for each directory a file can live in under
// /etc, /run, /usr/local and /usr, the copy that wins against the one it
// shadows. Besides systemd's directories it looks at slinit's own: the
// service directories slinit.d and slinit.d/user (with the .override
// files and /etc/slinit.conf.d overlays that extend a service) and
// sysusers.d. Installed as systemd-delta too.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var version = "dev"

// prefixes are searched in order: an earlier one wins.
var prefixes = []string{"/etc", "/run", "/usr/local/lib", "/usr/local/share", "/usr/lib", "/usr/share"}

// suffixes are the directories under each prefix, systemd-delta's and
// slinit's.
var suffixes = []string{
	"slinit.d",
	"slinit.d/user",
	"sysctl.d",
	"tmpfiles.d",
	"sysusers.d",
	"modules-load.d",
	"binfmt.d",
	"systemd/system",
	"systemd/user",
	"systemd/system-preset",
	"systemd/user-preset",
	"udev/rules.d",
	"modprobe.d",
}

// haveDropins are the suffixes whose files take <name>.d/*.conf drop-ins.
var haveDropins = map[string]bool{"systemd/system": true, "systemd/user": true}

// slinitServiceDirs are the suffixes holding slinit service descriptions:
// <name>.override next to a description, and an overlay in confDir,
// extend it; an .override file is not a service of its own.
var slinitServiceDirs = map[string]bool{"slinit.d": true, "slinit.d/user": true}

// confDir is slinit's default conf.d overlay directory.
var confDir = "/etc/slinit.conf.d"

// root is prepended to every path looked at; "" in use, a temporary
// directory in the tests.
var root = ""

type show uint8

const (
	showMasked show = 1 << iota
	showEquivalent
	showRedirected
	showOverridden
	showUnchanged
	showExtended
	showDefaults = showMasked | showEquivalent | showRedirected | showOverridden | showExtended
)

type delta struct {
	out, errw io.Writer
	flags     show
	diff      bool
	color     bool
	arrow     string
}

func (d *delta) paint(code, s string) string {
	if !d.color {
		return s
	}
	return code + s + "\x1b[0m"
}

const (
	red   = "\x1b[0;1;31m"
	green = "\x1b[0;1;32m"
	bold  = "\x1b[0;1;39m"
)

// rel turns a path under root back into the one shown.
func rel(p string) string {
	if root == "" {
		return p
	}
	return "/" + strings.TrimLeft(strings.TrimPrefix(p, root), "/")
}

// nullOrEmpty is null_or_empty_path: /dev/null itself, or what the path
// resolves to is a character device or an empty regular file.
func nullOrEmpty(p string) bool {
	if rel(p) == "/dev/null" {
		return true
	}
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		return false
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFCHR:
		return true
	case syscall.S_IFREG:
		return st.Size <= 0
	}
	return false
}

// equivalent is delta.c's equivalent: a and b resolve to one path.
func equivalent(a, b string) bool {
	x, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	y, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	x, _ = filepath.Abs(x)
	y, _ = filepath.Abs(y)
	return x == y
}

func (d *delta) notify(kind show, tag, pad, top, bottom string) int {
	if d.flags&kind == 0 {
		return 0
	}
	code := bold
	switch kind {
	case showMasked:
		code = red
	case showEquivalent:
		code = green
	}
	fmt.Fprintf(d.out, "%s%s %s %s %s\n", d.paint(code, tag), pad, rel(top), d.arrow, rel(bottom))
	return 1
}

// foundOverride is delta.c's found_override.
func (d *delta) foundOverride(top, bottom string) int {
	if nullOrEmpty(top) {
		return d.notify(showMasked, "[MASKED]", "    ", top, bottom)
	}
	if dest, err := os.Readlink(top); err == nil {
		// A relative target is taken from the current directory, as
		// systemd's chase() takes it.
		if equivalent(dest, bottom) {
			return d.notify(showEquivalent, "[EQUIVALENT]", "", top, bottom)
		}
		return d.notify(showRedirected, "[REDIRECTED]", "", top, bottom)
	}
	n := d.notify(showOverridden, "[OVERRIDDEN]", "", top, bottom)
	if !d.diff {
		return n
	}
	fmt.Fprintln(d.out)
	cmd := exec.Command("diff", "-us", "--", rel(bottom), rel(top))
	if root != "" {
		cmd = exec.Command("diff", "-us", "--", bottom, top)
	}
	cmd.Stdout, cmd.Stderr = d.out, d.errw
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			fmt.Fprintf(d.errw, "Failed to execute diff: %v\n", err)
		}
	}
	fmt.Fprintln(d.out)
	return n
}

// ordered is an insertion-ordered map, as systemd's OrderedHashmap.
type ordered struct {
	keys []string
	vals map[string]string
}

func (o *ordered) put(key, val string, override bool) {
	if o.vals == nil {
		o.vals = map[string]string{}
	}
	if _, ok := o.vals[key]; ok {
		if !override {
			return
		}
		for i, k := range o.keys {
			if k == key {
				o.keys = append(o.keys[:i], o.keys[i+1:]...)
				break
			}
		}
	}
	o.keys = append(o.keys, key)
	o.vals[key] = val
}

// hiddenOrBackup is hidden_or_backup_file.
func hiddenOrBackup(name string) bool {
	if strings.HasPrefix(name, ".") || name == "lost+found" || name == "aquota.user" ||
		name == "aquota.group" || strings.HasSuffix(name, "~") {
		return true
	}
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 {
		return false
	}
	switch name[dot+1:] {
	case "ignore", "rpmnew", "rpmsave", "rpmorig", "dpkg-old", "dpkg-new", "dpkg-tmp", "dpkg-dist",
		"dpkg-bak", "dpkg-backup", "dpkg-remove", "ucf-new", "ucf-old", "ucf-dist", "swp", "bak", "old", "new":
		return true
	}
	return false
}

type tables struct {
	top, bottom ordered
	drops       map[string]*ordered
	dropOrder   []string
}

// enumerateDirD is delta.c's enumerate_dir_d.
func (t *tables) enumerateDirD(toppath, drop string) error {
	path := filepath.Join(toppath, drop)
	unit := strings.TrimSuffix(drop, ".d")
	ents, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("Failed to enumerate %s: %w", rel(path), err)
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, f := range names {
		if !strings.HasSuffix(f, ".conf") {
			continue
		}
		p := filepath.Join(path, f)
		t.top.put(f, p, false)
		t.bottom.put(f, p, true)
		h := t.drops[unit]
		if h == nil {
			h = &ordered{}
			t.drops[unit] = h
			t.dropOrder = append(t.dropOrder, unit)
		}
		h.put(f, p, false)
	}
	return nil
}

// enumerateDir is delta.c's enumerate_dir.
func (t *tables) enumerateDir(path string, dropins, services bool) error {
	ents, err := os.ReadDir(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("Failed to open %s: %w", rel(path), err)
	}
	var files, dirs []string
	for _, e := range ents {
		name := e.Name()
		typ := e.Type()
		if dropins && typ.IsDir() && strings.HasSuffix(name, ".d") {
			dirs = append(dirs, name)
		}
		if !(typ.IsRegular() || typ&fs.ModeSymlink != 0) || hiddenOrBackup(name) {
			continue
		}
		if services && strings.HasSuffix(name, ".override") {
			continue // extends a service, reported with it
		}
		files = append(files, name)
	}
	sort.Strings(dirs)
	sort.Strings(files)
	for _, dd := range dirs {
		if err := t.enumerateDirD(path, dd); err != nil {
			return err
		}
	}
	for _, f := range files {
		p := filepath.Join(path, f)
		t.top.put(f, p, false)
		t.bottom.put(f, p, true)
	}
	return nil
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// processSuffix is delta.c's process_suffix; onlyprefix limits what is
// reported to the files under it.
func (d *delta) processSuffix(suffix, onlyprefix string) (int, error) {
	t := &tables{drops: map[string]*ordered{}}
	var firstErr error
	for _, p := range prefixes {
		if err := t.enumerateDir(filepath.Join(root+p, suffix), haveDropins[suffix], slinitServiceDirs[suffix]); err != nil {
			fmt.Fprintln(d.errw, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	match := func(p string) bool { return onlyprefix == "" || strings.HasPrefix(rel(p), onlyprefix) }
	found := 0
	for _, key := range t.top.keys {
		f := t.top.vals[key]
		o := t.bottom.vals[key]
		if match(o) {
			if o == f {
				if d.flags&showUnchanged != 0 {
					fmt.Fprintf(d.out, "[UNCHANGED]  %s\n", rel(f))
				}
			} else {
				found += d.foundOverride(f, o)
			}
		}
		if h := t.drops[key]; h != nil {
			for _, k := range h.keys {
				if o := h.vals[k]; match(o) {
					found += d.notify(showExtended, "[EXTENDED]", "  ", f, o)
				}
			}
		}
		// slinit: the .override next to the description that wins, and
		// a conf.d overlay of the service, extend it.
		if slinitServiceDirs[suffix] {
			for _, o := range []string{f + ".override", filepath.Join(root+confDir, key)} {
				if suffix != "slinit.d" && strings.HasPrefix(o, root+confDir) {
					continue // conf.d overlays are the system instance's
				}
				if isFile(o) && match(o) {
					found += d.notify(showExtended, "[EXTENDED]", "  ", f, o)
				}
			}
		}
	}
	return found, firstErr
}

func (d *delta) processSuffixes(onlyprefix string) (int, error) {
	n := 0
	for _, s := range suffixes {
		k, err := d.processSuffix(s, onlyprefix)
		if err != nil {
			return n, err
		}
		n += k
	}
	return n, nil
}

// processSuffixChop is delta.c's process_suffix_chop: a suffix, or an
// absolute path naming a prefix or a directory under one.
func (d *delta) processSuffixChop(arg string) (int, error) {
	if !strings.HasPrefix(arg, "/") {
		return d.processSuffix(arg, "")
	}
	for _, p := range prefixes {
		if s, ok := strings.CutPrefix(arg, p); ok {
			s = strings.TrimLeft(s, "/")
			if s != "" {
				return d.processSuffix(s, p)
			}
			return d.processSuffixes(arg)
		}
	}
	err := fmt.Errorf("Invalid suffix specification %s.", arg)
	fmt.Fprintln(d.errw, err)
	return 0, err
}

// simplify is a path_simplify sufficient for the arguments: repeated
// slashes, "." components and a trailing slash go.
func simplify(p string) string {
	if p == "" {
		return p
	}
	c := filepath.Clean(p)
	if strings.Contains(p, "..") {
		// path_simplify keeps "..", which Clean would resolve.
		parts := strings.Split(p, "/")
		var out []string
		for _, s := range parts {
			if s == "" || s == "." {
				continue
			}
			out = append(out, s)
		}
		c = strings.Join(out, "/")
		if strings.HasPrefix(p, "/") {
			c = "/" + c
		}
	}
	return c
}

func parseFlags(s string, flags show) (show, error) {
	for _, w := range strings.Split(s, ",") {
		switch w {
		case "masked":
			flags |= showMasked
		case "equivalent":
			flags |= showEquivalent
		case "redirected":
			flags |= showRedirected
		case "overridden":
			flags |= showOverridden
		case "unchanged":
			flags |= showUnchanged
		case "extended":
			flags |= showExtended
		case "default":
			flags |= showDefaults
		default:
			return 0, errors.New("bad flag")
		}
	}
	return flags, nil
}

func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "1", "yes", "y", "true", "t", "on":
		return true, nil
	case "0", "no", "n", "false", "f", "off":
		return false, nil
	}
	return false, errors.New("bad boolean")
}

const usage = `%s [OPTIONS...] [SUFFIX...]

Find overridden configuration files.

  -h --help           Show this help
     --version        Show package version
     --no-pager       Do not pipe output into a pager
     --diff[=1|0]     Show a diff when overridden files differ
  -t --type=LIST...   Only display a selected set of override types
`

// utf8Locale is is_locale_utf8's answer from the environment.
func utf8Locale() bool {
	if v, ok := os.LookupEnv("SYSTEMD_UTF8"); ok {
		if b, err := parseBool(v); err == nil {
			return b
		}
	}
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := os.Getenv(k); v != "" {
			l := strings.ToLower(v)
			return strings.Contains(l, "utf-8") || strings.Contains(l, "utf8")
		}
	}
	return true // no locale set: systemd assumes UTF-8
}

func run(argv []string, stdout, stderr io.Writer, tty bool) int {
	prog := "slinit-delta"
	d := &delta{out: stdout, errw: stderr}
	diff := -1
	var args []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--":
			args = append(args, argv[i+1:]...)
			i = len(argv)
		case a == "-h" || a == "--help":
			fmt.Fprintf(stdout, usage, prog)
			return 0
		case a == "--version":
			fmt.Fprintf(stdout, "slinit-delta %s\n", version)
			return 0
		case a == "--no-pager":
		case a == "--diff":
			diff = 1
		case strings.HasPrefix(a, "--diff="):
			b, err := parseBool(strings.TrimPrefix(a, "--diff="))
			if err != nil {
				fmt.Fprintf(stderr, "Failed to parse --diff= argument: %s\n", strings.TrimPrefix(a, "--diff="))
				return 1
			}
			diff = map[bool]int{true: 1, false: 0}[b]
		case a == "-t" || a == "--type" || strings.HasPrefix(a, "--type=") || (strings.HasPrefix(a, "-t") && len(a) > 2):
			var v string
			switch {
			case strings.HasPrefix(a, "--type="):
				v = strings.TrimPrefix(a, "--type=")
			case strings.HasPrefix(a, "-t") && len(a) > 2:
				v = a[2:]
			default:
				if i+1 >= len(argv) {
					fmt.Fprintf(stderr, "%s: option requires an argument -- 't'\n", prog)
					return 1
				}
				i++
				v = argv[i]
			}
			f, err := parseFlags(v, d.flags)
			if err != nil {
				fmt.Fprintln(stderr, "Failed to parse flags field.")
				return 1
			}
			d.flags = f
		case strings.HasPrefix(a, "-") && a != "-":
			fmt.Fprintf(stderr, "%s: unrecognized option '%s'\n", prog, a)
			return 1
		default:
			args = append(args, a)
		}
	}
	if d.flags == 0 {
		d.flags = showDefaults
	}
	if diff < 0 {
		d.diff = d.flags&showOverridden != 0
	} else if diff == 1 {
		d.diff = true
		d.flags |= showOverridden
	}
	d.color = tty && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	d.arrow = "->"
	if utf8Locale() {
		d.arrow = "→"
	}

	found, failed := 0, false
	if len(args) > 0 {
		for _, a := range args {
			n, err := d.processSuffixChop(simplify(a))
			if err != nil {
				failed = true
				continue
			}
			found += n
		}
	} else {
		n, err := d.processSuffixes("")
		if err != nil {
			failed = true
		}
		found += n
	}
	if failed {
		return 1
	}
	nl := ""
	if found > 0 {
		nl = "\n"
	}
	fmt.Fprintf(stdout, "%s%d overridden configuration files found.\n", nl, found)
	return 0
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-delta %s\n", version)
		return
	}
	_, err := unix.IoctlGetTermios(int(os.Stdout.Fd()), unix.TCGETS)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, err == nil))
}
