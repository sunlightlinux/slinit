package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/platform"
)

// initdRefs is what the loader needs to settle the dependencies of an
// init.d script.
type initdRefs struct {
	// facilities are the depends-on names that come from an LSB
	// "$facility", which names no script but a state of the system.
	facilities []string
}

// openrcBootServices are names scripts "need" for a state of the system
// that OpenRC's own boot scripts bring about. Under slinit other services
// do, or slinit itself, so the script is rarely there: that must not keep
// every daemon from loading.
var openrcBootServices = []string{
	"binfmt", "bootmisc", "cgroups", "clock", "dev", "dev-mount", "dev-settle",
	"devfs", "dns", "entropy", "fsck", "hostname", "hwclock", "hwdrivers",
	"localmount", "logger", "loopback", "machine-id", "modules", "mtab", "net",
	"net-online", "netmount", "procfs", "root", "seedrng", "swap", "sysctl",
	"sysfs", "udev", "udev-settle", "urandom",
}

// settleInitDRefs turns the hard dependencies of an init.d script into
// names that load. A name no service has can be one a script provides
// (OpenRC's "need logger" is met by whichever syslog is installed); one
// that nothing provides is left out where it stands for a state of the
// system. Any other stays, and fails the load, as under OpenRC. A script
// OpenRC would not run on this platform (keyword) meets no need: it is
// left out, as its dependencies are there.
func (dl *DirLoader) settleInitDRefs(desc *ServiceDescription, name string) {
	settle := func(n string, hard bool) string {
		if n == name || n == desc.Name || n == desc.Provides {
			return "" // OpenRC ignores a service that names itself
		}
		if !dl.descriptionExists(n) {
			if !hard {
				return n // left out when it is not found
			}
			p := dl.initDProvider(n, name)
			if p == "" {
				if slices.Contains(desc.initd.facilities, n) || slices.Contains(openrcBootServices, n) {
					fmt.Fprintf(os.Stderr, "slinit: service '%s': '%s', which the script needs, left out: "+
						"no service of that name\n", name, n)
					return ""
				}
				return n
			}
			n = p
		}
		if dl.initDKeywordSkips(n) {
			return ""
		}
		return n
	}
	each := func(refs []string, hard bool) []string {
		var out []string
		for _, r := range refs {
			if n := settle(r, hard); n != "" && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
		return out
	}
	desc.DependsOn = each(desc.DependsOn, true)
	desc.WaitsFor = each(desc.WaitsFor, false)
	desc.AfterOptional = each(desc.AfterOptional, false)
	desc.BeforeOptional = each(desc.BeforeOptional, false)
}

// initDScript is the init.d script a load of name would read, or "".
func (dl *DirLoader) initDScript(name string) string {
	if strings.Contains(name, "/") {
		return ""
	}
	for _, dir := range dl.dirs {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return ""
		}
	}
	for _, dir := range dl.initDirs {
		if p := filepath.Join(dir, name); IsInitDScript(p) {
			return p
		}
	}
	return ""
}

// initDKeywordSkips reports whether name is an OpenRC script that says it
// is not for this platform ("keyword -lxc").
func (dl *DirLoader) initDKeywordSkips(name string) bool {
	if dl.platformSys == platform.None {
		return false
	}
	p := dl.initDScript(name)
	if p == "" || !scriptMentions(p, "keyword") {
		return false
	}
	dep, err := ParseOpenRCDepend(p)
	return err == nil && platform.ShouldSkip(dep.Keyword, dl.platformSys)
}

// initDProvider finds the init.d script that provides the name virt, for
// a script that needs it: one in an OpenRC runlevel first, as that is the
// one the administrator chose, then the first by name.
func (dl *DirLoader) initDProvider(virt, self string) string {
	var found string
	for _, dir := range dl.initDirs {
		entries, err := os.ReadDir(dir) // sorted
		if err != nil {
			continue
		}
		for _, e := range entries {
			n := e.Name()
			p := filepath.Join(dir, n)
			if n == self || dl.initDScript(n) != p || !mayProvide(p, virt) || !scriptProvides(p, virt) {
				continue
			}
			if on, _ := filepath.Glob(filepath.Join(openrcRunlevelDir, "*", n)); len(on) > 0 {
				return n
			}
			if found == "" {
				found = n
			}
		}
	}
	return found
}

// openrcRunlevelDir is where rc-update links the scripts of a runlevel.
var openrcRunlevelDir = "/etc/runlevels"

// mayProvide is a cheap look before a script is run for its depend: a
// line that could be "provide virt", literally or through a variable.
func mayProvide(path, virt string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for line := range bytes.Lines(b) {
		if bytes.Contains(line, []byte("rovide")) &&
			(bytes.Contains(line, []byte(virt)) || bytes.ContainsRune(line, '$')) {
			return true
		}
	}
	return false
}

// scriptMentions is such a look for a single word.
func scriptMentions(path, word string) bool {
	b, err := os.ReadFile(path)
	return err == nil && bytes.Contains(b, []byte(word))
}

func scriptProvides(path, virt string) bool {
	header, err := readShebang(path)
	if err != nil {
		return false
	}
	if lsb, err := ParseLSBHeaders(path); err == nil && slices.Contains(lsb.Provides, virt) {
		return true
	}
	if !LooksLikeOpenRCScript(header) {
		return false
	}
	dep, err := ParseOpenRCDepend(path)
	return err == nil && slices.Contains(dep.Provide, virt)
}
