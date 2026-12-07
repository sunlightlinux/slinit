package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// mask and unmask, systemctl's: a masked service is refused for every
// start — by hand, as a dependency, at boot — until unmasked. As for a
// systemd unit, the mask is a link to /dev/null under the service's name
// in the first service directory (/etc/slinit.d), which the loader finds
// before any other copy and before a systemd unit of that name. No daemon
// is needed, so a package script in a chroot can mask.

// cmdMask masks name in dir. A real description there is refused: in
// slinit that file is the service itself (systemd keeps the vendor unit
// elsewhere and masks over it), and replacing it would lose it.
func cmdMask(dir, name string) error {
	if err := checkMaskName(name); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if config.IsMaskFile(path) {
		info("Service '%s' is already masked.\n", name)
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s exists: it is the service's description, not a copy to mask over; "+
			"move it away first, or use manual = yes and refuse-manual-start = yes in it", path)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Symlink(os.DevNull, path); err != nil {
		return fmt.Errorf("mask %s: %w", name, err)
	}
	info("Service '%s' masked (%s -> /dev/null).\n", name, path)
	return nil
}

// cmdUnmask removes the mask, and nothing but a mask.
func cmdUnmask(dir, name string) error {
	if err := checkMaskName(name); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if !config.IsMaskFile(path) {
		info("Service '%s' is not masked.\n", name)
		return nil
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("unmask %s: %w", name, err)
	}
	info("Service '%s' unmasked.\n", name)
	return nil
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
	for _, d := range maskSearchDirs {
		if p := maskedName(d, name); p != "" {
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
// its template's (tp), as the loader looks the full name up first.
func maskedName(dir, name string) string {
	for _, n := range []string{name, stripServiceArg(name)} {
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
		if maskedName(d, n) != "" {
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
