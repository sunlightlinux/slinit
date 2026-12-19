package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The other names of a unit: symlinks to it in the unit directories, which
// its Alias= has systemctl enable make and packages ship (dbus.service to
// dbus-broker.service, mysql.service to mariadb.service). To systemd they
// are one unit, read with the drop-ins of every name it has
// (unit_file_build_name_map, unit_file_find_dropin_paths). slinit loads
// the service under the unit's own name, whichever was asked for, and the
// drop-ins of the others, where `systemctl edit dbus` writes them, were
// left out with nothing said, what they confine included.

// unitLink is a symlink named as a unit in a unit directory, and the last
// component of what it leads to.
type unitLink struct{ name, to string }

// The links of a directory, kept while its modification time stands, which
// making, removing or replacing a link changes: every unit that is loaded
// asks for them.
var unitLinks struct {
	sync.Mutex
	dirs map[string]unitLinkDir
}

type unitLinkDir struct {
	mtime time.Time
	links []unitLink
	files map[string]bool // unit names that are no link
}

// unitLinksIn lists dir. A directory that is not there, or that slinit has
// no permission for, has none; any other error is returned.
func unitLinksIn(dir string) (unitLinkDir, error) {
	none := func(err error) (unitLinkDir, error) {
		if noSuchDir(err) || errors.Is(err, fs.ErrPermission) {
			err = nil
		}
		return unitLinkDir{}, err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return none(err)
	}
	unitLinks.Lock()
	defer unitLinks.Unlock()
	if d, ok := unitLinks.dirs[dir]; ok && d.mtime.Equal(fi.ModTime()) {
		return d, nil
	}
	entries, err := readDropinDir(dir)
	if err != nil {
		return none(err)
	}
	d := unitLinkDir{mtime: fi.ModTime(), files: map[string]bool{}}
	for _, e := range entries {
		name := e.Name()
		if !sdUnitTypes[strings.TrimPrefix(filepath.Ext(name), ".")] {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			if to, err := os.Readlink(filepath.Join(dir, name)); err == nil && filepath.Base(to) != name {
				d.links = append(d.links, unitLink{name, filepath.Base(to)})
				continue
			}
		}
		d.files[name] = true
	}
	// A change within the clock tick of the modification time would not
	// show in it, nor is one in the future a time to go by (triggerLinksIn).
	if time.Since(fi.ModTime()).Abs() > 2*time.Second {
		if unitLinks.dirs == nil {
			unitLinks.dirs = map[string]unitLinkDir{}
		}
		unitLinks.dirs[dir] = d
	}
	return d, nil
}

// maxAliasNames bounds the other names of one unit.
const maxAliasNames = 64

// systemdUnitNames returns the own name of unit, what it leads to when it
// is itself a link, and the unit's other names, sorted. For an instance
// (getty@tty1.service) a link to its template counts too, as the instance
// of the link's name (autovt@.service: autovt@tty1.service).
func systemdUnitNames(unitDirs []string, unit string) (id string, aliases []string, err error) {
	ext := filepath.Ext(unit)
	links := map[string]*[2]string{} // name -> where it leads, the link's path
	for i, dir := range unitDirs {
		if slices.Contains(unitDirs[:i], dir) {
			continue
		}
		d, err := unitLinksIn(dir)
		if err != nil {
			return "", nil, err
		}
		for _, l := range d.links {
			// The directory of the higher priority decides for a name.
			if _, seen := links[l.name]; !seen && filepath.Ext(l.name) == ext {
				links[l.name] = &[2]string{l.to, filepath.Join(dir, l.name)}
			}
		}
		for f := range d.files {
			if _, seen := links[f]; !seen && filepath.Ext(f) == ext {
				links[f] = &[2]string{}
			}
		}
	}
	// An instance a unit directory has no file for is its template's.
	_, instance, _ := cutInstance(strings.TrimSuffix(unit, ext))
	inst := func(name string) string {
		if p, i, ok := cutInstance(strings.TrimSuffix(name, ext)); ok && i == "" && instance != "" {
			return p + "@" + instance + ext
		}
		return name
	}
	next := func(name string) (to, path string) {
		l, ok := links[name]
		if p, i, isInst := cutInstance(strings.TrimSuffix(name, ext)); !ok && isInst && i != "" {
			l = links[p+"@"+ext]
		}
		if l == nil {
			return "", ""
		}
		return l[0], l[1]
	}
	leadsTo := func(name string) string {
		for range maxAliasHops {
			to, path := next(name)
			// Only to a unit of the same type and instance that the unit
			// directories have, where the link does lead to a file.
			if to == "" || filepath.Ext(to) != ext {
				return name
			}
			if _, known := links[to]; !known {
				if p, _, isInst := cutInstance(strings.TrimSuffix(to, ext)); !isInst || links[p+"@"+ext] == nil {
					return name
				}
			}
			if real, err := filepath.EvalSymlinks(path); err != nil || filepath.Ext(real) != ext {
				return name
			}
			to = inst(to)
			_, i, isInst := cutInstance(strings.TrimSuffix(to, ext))
			if _, was, wasInst := cutInstance(strings.TrimSuffix(name, ext)); to == name || i != was || isInst != wasInst {
				return name
			}
			name = to
		}
		return name
	}
	id = leadsTo(unit)
	// Most links lead elsewhere in one step; the others are followed.
	reach := map[string]bool{id: true}
	for grown := true; grown && len(aliases) < maxAliasNames; {
		grown = false
		for name, l := range links {
			if l[0] == "" {
				continue
			}
			a := inst(name)
			if !reach[a] && reach[inst(l[0])] && leadsTo(a) == id {
				reach[a], grown = true, true
				aliases = append(aliases, a)
			}
		}
	}
	slices.Sort(aliases)
	return id, aliases, nil
}
