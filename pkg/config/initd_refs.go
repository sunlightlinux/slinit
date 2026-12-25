package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/platform"
)

// initdRefs is what the loader needs to settle the dependencies of an
// init.d script.
type initdRefs struct {
	// facilities are the depends-on names that come from an LSB
	// "$facility", which names no script but a state of the system.
	facilities []string
}

// openrcBootServices are names scripts "need" that OpenRC's own boot
// scripts have, or provide: mostly a state of the system (localmount,
// hostname), some a daemon (udev, logger). Under slinit other services
// bring these about, or slinit itself, so the script is rarely there: that
// must not keep every daemon from loading.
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
//
// say is unset for a look ahead (PrepareLoad), after which the load says it.
func (dl *DirLoader) settleInitDRefs(desc *ServiceDescription, name string, b *scanBudget, say bool) {
	settle := func(n string, hard bool) string {
		if n == name || n == desc.Name || n == desc.Provides {
			return "" // OpenRC ignores a service that names itself
		}
		if !dl.descriptionExists(n) {
			if !hard {
				return n // left out when it is not found
			}
			p := dl.initDProvider(n, name, b)
			if p == "" {
				if slices.Contains(desc.initd.facilities, n) || slices.Contains(openrcBootServices, n) {
					if say {
						fmt.Fprintf(os.Stderr, "slinit: service '%s': '%s', which the script needs, left out: "+
							"no service of that name\n", name, n)
					}
					return ""
				}
				return n
			}
			n = p
		}
		if dl.initDKeywordSkips(n, b) {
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

// hasInitDScript reports whether a load of any name would read an init.d
// script. /etc/rc.d is there on many systems that have none, with an
// rc.local that may not be executed or an empty init.d.
func (dl *DirLoader) hasInitDScript() bool {
	for _, dir := range dl.initDirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if dl.initDScript(e.Name()) != "" {
				return true
			}
		}
	}
	return false
}

// initDKeywordSkips reports whether name is an OpenRC script that says it
// is not for this platform ("keyword -lxc").
func (dl *DirLoader) initDKeywordSkips(name string, b *scanBudget) bool {
	if dl.platformSys == platform.None {
		return false
	}
	p := dl.initDScript(name)
	if p == "" || !scriptMentions(p, "keyword") {
		return false
	}
	dep, err := parseOpenRCDepend(dl.scripts, p)
	b.stopped = b.stopped || errors.Is(err, errScriptsStopped)
	return err == nil && platform.ShouldSkip(dep.Keyword, dl.platformSys)
}

// scanBudget is the time all searches of one load for a script that
// provides a name may take, together: a load can hold the lock the state
// machine works under, and a script can hang.
type scanBudget struct {
	left    time.Duration
	stopped bool // a script was not read, as StopScripts was called
}

const dependScanTime = 2 * time.Second

func newScanBudget() *scanBudget { return &scanBudget{left: dependScanTime} }

// initDProvider finds the init.d script that provides the name virt, for
// a script that needs it: one in an OpenRC runlevel first, as that is the
// one the administrator chose, then the first by name.
func (dl *DirLoader) initDProvider(virt, self string, b *scanBudget) string {
	type candidate struct {
		name, path string
		provides   bool
		err        error
	}
	var cands []*candidate
	for _, dir := range dl.initDirs {
		entries, err := os.ReadDir(dir) // sorted
		if err != nil {
			continue
		}
		for _, e := range entries {
			n := e.Name()
			p := filepath.Join(dir, n)
			if n != self && dl.initDScript(n) == p && mayProvide(p, virt) {
				cands = append(cands, &candidate{name: n, path: p})
			}
		}
	}
	// Together, so that one that hangs does not use up the others' time.
	start := time.Now()
	ctx, cancel := context.WithTimeout(dl.scripts, max(b.left, 0))
	defer cancel()
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, c := range cands {
		wg.Add(1)
		slots <- struct{}{}
		crashguard.Go("config.initDProvider", func() {
			defer func() { <-slots; wg.Done() }()
			c.provides, c.err = scriptProvides(ctx, c.path, virt)
		})
	}
	wg.Wait()
	b.left -= time.Since(start)

	var found string
	for _, c := range cands {
		b.stopped = b.stopped || errors.Is(c.err, errScriptsStopped)
		if !c.provides {
			continue
		}
		if on, _ := filepath.Glob(filepath.Join(openrcRunlevelDir, "*", c.name)); len(on) > 0 {
			return c.name
		}
		if found == "" {
			found = c.name
		}
	}
	return found
}

// StopScripts ends the init.d scripts that are run for their dependencies,
// with all they started, and lets no other be run, by a PrepareLoad or by a
// load: a shutdown has begun. One that was started after the last processes
// were killed would keep a file system busy, or, with slinit executed again,
// run on for good. A load that needs one fails from now on. It does not wait.
func (dl *DirLoader) StopScripts() { dl.stopScripts() }

// PrepareLoad reads the init.d scripts a load of name will want, which
// means running them, so that the load, which holds the state machine's
// lock, finds them read. It takes no lock and changes nothing; what it
// misses the load reads itself. reload is for a service that is loaded.
func (dl *DirLoader) PrepareLoad(name string, reload bool) {
	if !dl.hasInitDScript() {
		return
	}
	if reload {
		if p := dl.initDScript(name); p != "" {
			forgetDepend(p) // what depend looks at may have changed
		}
	}
	dl.prepareLoad(name, newScanBudget(), map[string]bool{}, reload)
}

// LoadRunsScripts reports whether a load of name, which is not loaded, would
// read init.d scripts, its own or those of what it depends on: PrepareLoad
// can then take long. It runs none.
func (dl *DirLoader) LoadRunsScripts(name string) bool {
	return dl.hasInitDScript() && dl.wantsScripts(name, map[string]bool{})
}

func (dl *DirLoader) wantsScripts(name string, seen map[string]bool) bool {
	if seen[name] || dl.set.FindService(name, false) != nil {
		return false
	}
	seen[name] = true
	return dl.initDScript(name) != "" ||
		slices.ContainsFunc(dl.namedServices(name), func(r string) bool { return dl.wantsScripts(r, seen) })
}

func (dl *DirLoader) prepareLoad(name string, b *scanBudget, seen map[string]bool, root bool) {
	if dl.scripts.Err() != nil || seen[name] || (!root && dl.set.FindService(name, false) != nil) {
		return
	}
	seen[name] = true
	var refs []string
	if p := dl.initDScript(name); p != "" {
		desc, err := initDToServiceDescription(dl.scripts, p)
		if err != nil {
			return
		}
		dl.settleInitDRefs(desc, name, b, false)
		refs = slices.Concat(desc.DependsOn, desc.WaitsFor, desc.AfterOptional, desc.BeforeOptional)
	} else {
		refs = dl.namedServices(name)
	}
	for _, r := range refs {
		dl.prepareLoad(r, b, seen, false)
	}
}

// nativeRef is a name in a dependency line; dir: of a directory (.d) of
// links named after the services.
type nativeRef struct {
	name string
	dir  bool
}

// nativeRefs finds the services a slinit description names, or the
// directories of links, roughly. By hand, as every description is gone
// through where there are init.d scripts: a regular expression made that a
// third slower.
func nativeRefs(data []byte) []nativeRef {
	var refs []nativeRef
	for line := range bytes.Lines(data) {
		line = bytes.TrimLeft(line, " \t")
		end := bytes.IndexAny(line, " \t:=")
		if end < 0 {
			continue
		}
		key, dir := bytes.CutSuffix(line[:end], []byte(".d"))
		switch string(key) {
		case "depends-on", "depends-ms", "waits-for", "before", "after":
		default:
			continue
		}
		val := bytes.TrimLeft(line[end:], " \t")
		if len(val) == 0 || val[0] != ':' && val[0] != '=' {
			continue
		}
		val = bytes.TrimLeft(val[1:], " \t")
		if end = bytes.IndexAny(val, " \t\n\f\r#$"); end >= 0 {
			val = val[:end]
		}
		if len(val) > 0 {
			refs = append(refs, nativeRef{string(val), dir})
		}
	}
	return refs
}

// namedServices are the services the slinit description of name refers to.
func (dl *DirLoader) namedServices(name string) (refs []string) {
	if strings.Contains(name, "/") {
		return nil
	}
	for _, dir := range dl.dirs {
		if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		data, _ := os.ReadFile(filepath.Join(dir, name))
		for _, m := range nativeRefs(data) {
			ref := m.name
			if !m.dir {
				refs = append(refs, ref)
				continue
			}
			if !filepath.IsAbs(ref) {
				ref = filepath.Join(dir, ref)
			}
			entries, _ := os.ReadDir(ref)
			for _, e := range entries {
				refs = append(refs, e.Name())
			}
		}
		break
	}
	return refs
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

func scriptProvides(ctx context.Context, path, virt string) (bool, error) {
	header, err := readShebang(path)
	if err != nil {
		return false, err
	}
	if lsb, err := ParseLSBHeaders(path); err == nil && slices.Contains(lsb.Provides, virt) {
		return true, nil
	}
	if !LooksLikeOpenRCScript(header) {
		return false, nil
	}
	dep, err := cachedDepend(ctx, path)
	return err == nil && slices.Contains(dep.Provide, virt), err
}
