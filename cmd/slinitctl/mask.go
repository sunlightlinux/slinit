package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
)

// mask and unmask, systemctl's: a masked service is refused for every
// start — by hand, as a dependency, at boot — until unmasked. As for a
// systemd unit, the mask is a link to /dev/null under the service's name
// in the first service directory (/etc/slinit.d), which the loader finds
// before any other copy and before a systemd unit of that name. No daemon
// is needed, so a package script in a chroot can mask.

// serviceName is name as the loader takes it (its serviceSuffixTarget):
// "foo.service" is the service foo unless a description in dirs has
// exactly that name (a mask is not one), or it is an instance of a
// native template there (tp@x.service: tp with the argument
// "x.service"). An init.d script of that very
// name, which the loader also lets keep it, is not looked for here.
func serviceName(dirs []string, name string) string {
	base, ok := strings.CutSuffix(name, ".service")
	if !ok || base == "" || strings.HasSuffix(base, "@") || strings.HasSuffix(base, "/") || strings.HasSuffix(base, ".service") {
		return name
	}
	files := []string{name}
	if tmpl := stripServiceArg(name); tmpl != name && tmpl != "" {
		files = append(files, tmpl)
	}
	// dirs, and the rest of the daemon's path where it told it.
	for _, d := range append(dirs[:len(dirs):len(dirs)], daemonPathDirs...) {
		for _, f := range files {
			p := filepath.Join(d, f)
			if _, err := os.Stat(p); err == nil && !config.IsMaskFile(p) {
				return name
			}
		}
	}
	return base
}

// searchPathWhole says the client knows the daemon's whole search path:
// the default one, or the one the daemon told (learnSearchPath). It
// does not when -d names one directory and no daemon that loads from it
// answers. Then a real description NAME.service, or a native template,
// may be in a directory it cannot see, and whether NAME.service is
// another name of NAME is a guess. The guess is good enough to read by
// (is-enabled, the hint in an error); a command that makes or removes a
// link then acts on the name as typed, and on no link under the other
// name: the link may be another service's.
var searchPathWhole = true

// daemonPathDirs is the daemon's search path, where -d named one
// directory of it and the daemon told the rest (learnSearchPath).
var daemonPathDirs []string

// knownPath is the search path a command acting in dir knows: dir, the
// path of this instance, and whether that is all of it.
func knownPath(dir string) (dirs []string, whole bool) {
	return append([]string{dir}, maskSearchDirs...), searchPathWhole
}

// learnSearchPath asks the daemon behind conn for its search path
// (CmdQueryServiceDscDir), for a client given -d flagDir. The answer is
// used only when flagDir is one of its directories: -d may as well name
// a tree this daemon has nothing to do with (a chroot being built).
func learnSearchPath(flagDir string, conn net.Conn) {
	dirs, err := queryServiceDirs(conn)
	if err != nil {
		return
	}
	if !slices.ContainsFunc(dirs, func(d string) bool { return sameDir(d, flagDir) }) {
		return
	}
	daemonPathDirs, searchPathWhole = dirs, true
}

// sameDir reports a and b the same directory, by name or through links.
func sameDir(a, b string) bool {
	if aa, err := filepath.Abs(a); err == nil {
		a = aa
	}
	if bb, err := filepath.Abs(b); err == nil {
		b = bb
	}
	if a == b {
		return true
	}
	fa, erra := os.Stat(a)
	fb, errb := os.Stat(b)
	return erra == nil && errb == nil && os.SameFile(fa, fb)
}

// otherMask is the mask of name written under its other name,
// name.service, in dir: what `slinitctl mask foo.service` made before
// it masked foo. "" when there is none, and when a real description
// name.service exists in dirs, the search path: that is a service of
// its own, and the mask is its mask.
func otherMask(dirs []string, dir, name string) string {
	if strings.HasSuffix(name, ".service") {
		return ""
	}
	p := filepath.Join(dir, name+".service")
	if !config.IsMaskFile(p) || serviceName(dirs, name+".service") != name {
		return ""
	}
	return p
}

// cmdMask masks name in dir. A real description there is refused: in
// slinit that file is the service itself (systemd keeps the vendor unit
// elsewhere and masks over it), and replacing it would lose it.
func cmdMask(dir, name string) error {
	if err := checkMaskName(name); err != nil {
		return err
	}
	// Under the service's own name, where the loader and every other
	// command look: foo.service is the service foo. Under the name
	// typed where that cannot be known (searchPathWhole).
	dirs, whole := knownPath(dir)
	if whole {
		name = serviceName(dirs, name)
	}
	path := filepath.Join(dir, name)
	if config.IsMaskFile(path) || (whole && otherMask(dirs, dir, name) != "") {
		info("Service '%s' is already masked.\n", name)
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s exists: it is the service's description, not a copy to mask over; "+
			"move it away first, or use manual = yes and refuse-manual-start = yes in it", path)
	}
	_, statErr := os.Lstat(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Symlink(os.DevNull, path); err != nil {
		return fmt.Errorf("mask %s: %w", name, err)
	}
	// As enable does: a mask that a power cut undoes lets the service start.
	statefile.SyncDir(dir)
	if statErr != nil {
		statefile.SyncDir(filepath.Dir(dir))
	}
	info("Service '%s' masked (%s -> /dev/null).\n", name, path)
	return nil
}

// cmdUnmask removes the mask, and nothing but a mask.
func cmdUnmask(dir, name string) error {
	if err := checkMaskName(name); err != nil {
		return err
	}
	dirs, whole := knownPath(dir)
	other := ""
	if whole {
		name = serviceName(dirs, name)
		other = otherMask(dirs, dir, name)
	}
	// The mask, under either name it may have been made.
	removed := false
	for _, path := range []string{filepath.Join(dir, name), other} {
		if path == "" || !config.IsMaskFile(path) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("unmask %s: %w", name, err)
		}
		removed = true
	}
	if !removed {
		if p := filepath.Join(dir, name+".service"); !whole && config.IsMaskFile(p) {
			// Not removed on a guess: it may be another service's.
			info("Service '%s' is not masked (%s is the mask of %s.service; if no description of that name exists it masks %s too: slinitctl unmask %s.service removes it).\n",
				name, p, name, name, name)
			return nil
		}
		info("Service '%s' is not masked.\n", name)
		return nil
	}
	statefile.SyncDir(dir)
	info("Service '%s' unmasked.\n", name)
	return nil
}

// errForeignDir is for a -d directory the daemon does not load from.
var errForeignDir = errors.New("the running daemon does not load from this directory")

// daemonLoadsFrom is nil when flagDir is one of the directories the
// daemon at conn loads services from, else errForeignDir.
func daemonLoadsFrom(conn net.Conn, flagDir string) error {
	dirs, err := queryServiceDirs(conn)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(dirs, func(d string) bool { return sameDir(d, flagDir) }) {
		return errForeignDir
	}
	return nil
}

// stopMasked stops those of names the daemon at sockPath has loaded. One
// it has not loaded has nothing running, and masked it cannot be loaded.
// flagDir is -d's directory, "" without it: a daemon that does not load
// from it runs other services, which only share their names.
func stopMasked(sockPath, flagDir string, names []string, noWait bool) error {
	conn, err := connectSocket(sockPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	if conn, err = versionHandshake(conn); err != nil {
		return err
	}
	if flagDir != "" {
		if err := daemonLoadsFrom(conn, flagDir); err != nil {
			return err
		}
	}
	return eachServiceArg(names, func(name string) error {
		name = serviceName(maskSearchDirs, name)
		if err := control.WritePacket(conn, control.CmdFindService, control.EncodeServiceName(name)); err != nil {
			return err
		}
		rply, _, err := readReply(conn)
		switch {
		case err != nil:
			return err
		case rply == control.RplyNoService:
			return nil
		case rply != control.RplyServiceRecord:
			return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
		return cmdStop(conn, name, false, false, true, noWait)
	})
}

func checkMaskName(name string) error {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return fmt.Errorf("%q is not a service name", name)
	}
	return nil
}

// maskSearchDirs are the directories maskedIn looks in, the daemon's
// search path for this instance; main sets them.
var maskSearchDirs []string

// maskedIn is the mask hiding name, for a clearer refusal than the
// daemon's "not found" (a masked service loads as not found, as a masked
// systemd unit does): the first directory of the search path holding
// one, or "" when a real description comes first or there is none.
func maskedIn(name string) string {
	name = serviceName(maskSearchDirs, name)
	for _, d := range maskSearchDirs {
		if p := maskedName(maskSearchDirs, d, name); p != "" {
			return p
		}
		for _, n := range []string{name, stripServiceArg(name)} {
			if _, err := os.Lstat(filepath.Join(d, n)); err == nil {
				return "" // a real description comes first
			}
		}
	}
	return ""
}

// maskedName is the mask for name in dir: the instance's own (tp@x), or
// its template's (tp), as the loader looks the full name up first. dirs
// is the search path dir is one of.
func maskedName(dirs []string, dir, name string) string {
	for _, n := range []string{name, stripServiceArg(name)} {
		// The mask under the other name counts, as for the loader.
		if p := otherMask(dirs, dir, n); p != "" {
			return p
		}
		p := filepath.Join(dir, n)
		if config.IsMaskFile(p) {
			return p
		}
		if _, err := os.Lstat(p); err == nil {
			return ""
		}
	}
	return ""
}

// daemonSearchDirs is the daemon's search path, as cmd/slinit's
// resolveServiceDirs builds it.
func daemonSearchDirs(flagDir string, system bool) []string {
	if flagDir != "" {
		return []string{flagDir}
	}
	if system {
		return []string{"/etc/slinit.d", "/run/slinit.d", "/usr/local/lib/slinit.d", "/lib/slinit.d"}
	}
	var dirs []string
	home, _ := os.UserHomeDir()
	def := home + "/.config/slinit.d"
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		dirs = append(dirs, xdg+"/slinit.d")
		if xdg+"/slinit.d" != def {
			dirs = append(dirs, def)
		}
	} else {
		dirs = append(dirs, def)
	}
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		dirs = append(dirs, rt+"/slinit.d")
	}
	return append(dirs, "/etc/slinit.d/user", "/usr/lib/slinit.d/user", "/usr/local/lib/slinit.d/user")
}

// cmdListUnitFiles is systemctl list-unit-files for slinit's
// descriptions: each name the daemon's search path holds, the first copy
// winning, with its state as is-enabled tells it — enabled, disabled or
// masked ("bad" for one that does not parse). No daemon is needed.
// f selects by name pattern, -t and --state (over the STATE column), and
// says whether the header and the count are printed (since 4.15.0).
func cmdListUnitFiles(w io.Writer, dirs []string, f listFilter) int {
	var names, states []string
	for _, n := range descriptionNames(dirs) {
		if f.noneOfType || !matchesPatterns(f.patterns, n) {
			continue
		}
		state := unitFileState(dirs, n)
		if len(f.states) > 0 && !slices.Contains(f.states, state) {
			continue
		}
		names, states = append(names, n), append(states, state)
	}
	width := 0
	if f.legend {
		width = len("SERVICE")
	}
	for _, n := range names {
		width = max(width, len(n))
	}
	if f.legend {
		fmt.Fprintf(w, "%-*s  %s\n", width, "SERVICE", "STATE")
	}
	for i, n := range names {
		fmt.Fprintf(w, "%-*s  %s\n", width, n, states[i])
	}
	if f.legend {
		fmt.Fprintf(w, "\n%d service files listed.\n", len(names))
	}
	return 0
}

// descriptionNames are the service names dirs hold, each once, sorted.
func descriptionNames(dirs []string) []string {
	seen := map[string]bool{}
	var names []string
	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			n := e.Name()
			// Directories (waits-for.d, conf.d), overrides and editor
			// leftovers are not descriptions.
			if e.IsDir() || !isDescriptionName(n) || seen[n] {
				continue
			}
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// isDescriptionName leaves out what sits in a service directory without
// being a service: hidden files, editor and package-manager leftovers,
// overrides, env sidecars, READMEs and *.conf snippets.
func isDescriptionName(n string) bool {
	if strings.HasPrefix(n, ".") || strings.HasSuffix(n, "~") || strings.EqualFold(n, "README") ||
		strings.HasPrefix(strings.ToUpper(n), "README.") {
		return false
	}
	for _, suf := range []string{".override", ".env", ".conf", ".rpmnew", ".rpmsave", ".rpmorig",
		".dpkg-old", ".dpkg-new", ".dpkg-dist", ".dpkg-bak", ".pacnew", ".pacsave", ".orig", ".bak", ".swp"} {
		if strings.HasSuffix(n, suf) {
			return false
		}
	}
	return true
}

// unitFileState is list-unit-files' verdict for one name: masked, bad
// (does not parse), enabled (the waits-for.d link is there), or disabled
// — also when the enabling service cannot be found, where is-enabled
// would report an error for every name.
func unitFileState(dirs []string, n string) string {
	for _, d := range dirs {
		if maskedName(dirs, d, n) != "" {
			return "masked"
		}
		if _, err := os.Lstat(filepath.Join(d, n)); err != nil {
			continue
		}
		if _, _, err := offlineDesc(d, n); err != nil {
			return "bad"
		}
		if link, _, err := offlineLinkPathIn(dirs, d, "", n); err == nil {
			if _, err := os.Lstat(link); err == nil {
				return "enabled"
			}
		}
		return "disabled"
	}
	return "disabled"
}
