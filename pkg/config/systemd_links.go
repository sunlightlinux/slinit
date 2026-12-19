package config

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// A .timer or .path may start, and a .socket may be for, a service of
// another name (Unit=, Service=). slinit reads a trigger unit with the
// service of its own name only, so the other service is never started by
// it, and that service's load says so.
//
// It is not enough to read such a unit as foo.timer is read with foo: that
// one counts because it is there, enabled or not. Packages ship sockets of
// another name that are meant to stay closed until enabled
// (mariadb-extra.socket, libvirtd-tcp.socket), and slinit does not look at
// the links systemctl enable makes.

// triggerLink is a trigger unit of a directory and its Unit= or Service=
// values, unexpanded: none when it starts its namesake or is masked.
type triggerLink struct {
	name string
	vals []string
}

// The links of a directory, kept while its stamp stands (dirStamp), so
// that a boot that loads a hundred units reads its timers once. A unit
// edited in place is seen when the directory next changes: the links are
// used for a warning only.
var triggerLinks struct {
	sync.Mutex
	dirs map[string]triggerLinkDir
}

type triggerLinkDir struct {
	stamp dirStamp
	links []triggerLink
}

func triggerLinksIn(dir string) []triggerLink {
	fi, err := os.Stat(dir)
	if err != nil {
		return nil
	}
	triggerLinks.Lock()
	defer triggerLinks.Unlock()
	if d, ok := triggerLinks.dirs[dir]; ok && d.stamp == stampDir(fi) {
		return d.links
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var links []triggerLink
	for _, e := range entries {
		name := e.Name()
		section, key := "", "Unit"
		switch filepath.Ext(name) {
		case ".timer":
			section = "Timer"
		case ".path":
			section = "Path"
		case ".socket":
			section, key = "Socket", "Service"
		default:
			continue
		}
		path := filepath.Join(dir, name)
		if strings.Contains(name, "@.") {
			continue // a template: its instances are no files
		}
		if to, err := os.Readlink(path); err == nil && to != "/dev/null" && filepath.Base(to) != name {
			continue // an alias of a unit listed by its own name
		}
		l := triggerLink{name: name}
		// An unreadable or masked one still hides a lower directory's.
		if text, ok := readTriggerText(path); ok {
			l.vals = unitValues(text, section, key)
		}
		links = append(links, l)
	}
	// A change within the clock tick of the modification time would not
	// show in it. One in the future is no such time: a machine that boots
	// with its clock behind has every directory there.
	if time.Since(fi.ModTime()).Abs() > 2*time.Second {
		if triggerLinks.dirs == nil {
			triggerLinks.dirs = map[string]triggerLinkDir{}
		}
		triggerLinks.dirs[dir] = triggerLinkDir{stampDir(fi), links}
	}
	return links
}

// maxTriggerText bounds what is read of a unit that may be for another
// service altogether.
const maxTriggerText = 1 << 20

func readTriggerText(path string) (string, bool) {
	f, err := openConfigFile(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTriggerText+1))
	return string(b), err == nil && len(b) <= maxTriggerText
}

// unitValues are the values key has in section of a unit's text.
func unitValues(text, section, key string) []string {
	var out []string
	sec := ""
	for _, raw := range joinSystemdLines(text) {
		line := strings.TrimSpace(raw)
		if m := sectionRe().FindStringSubmatch(line); m != nil {
			sec = m[1]
		} else if m := kvRe().FindStringSubmatch(line); m != nil && sec == section && m[1] == key {
			out = append(out, strings.TrimSpace(trimQuotes(strings.TrimSpace(m[2]))))
		}
	}
	return out
}

// notItsNamesake is the warning at the service that has the trigger unit's
// name.
func notItsNamesake(name, other string) string {
	msg := fmt.Sprintf("%s starts %s, not this service: not read", name, other)
	if base, ok := strings.CutSuffix(other, ".service"); ok {
		msg += fmt.Sprintf(", and %s is NOT started by it; slinit reads only %s%s for that", other, base, filepath.Ext(name))
	}
	return msg
}

// warnForeignTriggers warns of the timers, paths and sockets of another
// name that are for this service.
func warnForeignTriggers(cfg *SystemdConfig, unitDirs []string) []SystemdWarning {
	var warns []SystemdWarning
	dirs := append(slices.Clone(unitDirs), filepath.Dir(cfg.unitPath))
	links := make([][]triggerLink, len(dirs))
	for i, dir := range dirs {
		links[i] = triggerLinksIn(dir)
	}
	for i, dir := range dirs {
		for _, l := range links[i] {
			// Every service looks at every trigger unit: the few that may
			// be for this one are told first, and cheaply.
			if !slices.ContainsFunc(l.vals, func(v string) bool {
				return v == cfg.svcName+".service" || strings.Contains(v, "%")
			}) {
				continue
			}
			// A higher directory has one of this name.
			if slices.ContainsFunc(links[:i], func(above []triggerLink) bool {
				return slices.ContainsFunc(above, func(a triggerLink) bool { return a.name == l.name })
			}) {
				continue
			}
			ext := filepath.Ext(l.name)
			base := strings.TrimSuffix(l.name, ext)
			if base == cfg.svcName || slices.Contains(cfg.socketUnits, l.name) || slices.Contains(cfg.socketsRead, l.name) {
				continue
			}
			key := "Unit"
			if ext == ".socket" {
				key = "Service"
			}
			// Specifiers are of the trigger unit.
			tc := &SystemdConfig{scope: cfg.scope, live: cfg.live, svcName: base, unitPath: filepath.Join(dir, l.name)}
			target := ""
			for _, v := range l.vals {
				t, _ := tc.triggersOther(l.name, key, v)
				if t != "" {
					target = t
					if key == "Unit" {
						break // the first one counts, of Service= the last
					}
				}
			}
			if target != cfg.svcName+".service" {
				continue
			}
			ownName := cfg.svcName + ext
			own := findUnitFile(ownName, dirs)
			if own != "" && sameFile(own, filepath.Join(dir, l.name)) {
				continue // linked under the service's name, and so read
			}
			msg := fmt.Sprintf("%s starts this service (Unit=%s), but slinit reads only %s for it: the service is NOT started by %s; "+
				"if it should be, ", l.name, target, ownName, l.name)
			switch {
			case key == "Service":
				msg = fmt.Sprintf("%s is for this service (Service=%s), but slinit opens only %s and the sockets Sockets= names: "+
					"the service is started WITHOUT it (a socket enabled with systemctl enable is a choice slinit does not see: opening it is the owner's decision); "+
					"if it should have it, name it in a Sockets= line of the service", l.name, target, ownName)
				if own != "" {
					msg += ", with " + ownName
				}
			case own != "":
				msg += fmt.Sprintf("add its settings to %s in a %s.d/*.conf", ownName, ownName)
			default:
				msg += fmt.Sprintf("link it as %s in a unit directory", ownName)
			}
			warns = append(warns, SystemdWarning{"WARN", msg})
		}
	}
	return warns
}

func sameFile(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}
