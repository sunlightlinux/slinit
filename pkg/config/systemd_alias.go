package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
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

// linkPath is the absolute path that the symlink at path leads to in one
// step, not cleaned: after a symlink, ".." is not the directory before it.
func linkPath(path string) (string, error) {
	to, err := os.Readlink(path)
	if err == nil && !filepath.IsAbs(to) {
		to = filepath.Dir(path) + "/" + to
	}
	return to, err
}

// unitDirSet tells what is in the unit directories, however they are
// reached (/lib/systemd/system and /usr/lib/systemd/system).
type unitDirSet struct {
	dirs []string
	real map[string]string // directory -> without symlinks
}

func (u *unitDirSet) resolve(dir string) string {
	real, ok := u.real[dir]
	if !ok {
		var err error
		if real, err = filepath.EvalSymlinks(dir); err != nil {
			real = filepath.Clean(dir)
		}
		if u.real == nil {
			u.real = map[string]string{}
		}
		u.real[dir] = real
	}
	return real
}

// has reports whether path, the last component not followed, is in a unit
// directory. A link to there makes another name of that unit; one that
// leads elsewhere (systemctl link) is a unit of its own, whatever the file
// is called there (unit_file_resolve_symlink).
func (u *unitDirSet) has(path string) bool {
	parent := path[:strings.LastIndexByte(path, '/')+1]
	if !strings.Contains(parent, "..") && slices.Contains(u.dirs, filepath.Clean(parent)) {
		return true
	}
	real := u.resolve(parent) + "/"
	return slices.ContainsFunc(u.dirs, func(d string) bool {
		return strings.HasPrefix(real, u.resolve(d)+"/")
	})
}

// aliasedUnit follows the link at path for as long as it stays in the unit
// directories dirs, and returns the name of the .service file it comes to
// there; "" when there is no such file.
func aliasedUnit(path string, dirs []string) string {
	if real, err := filepath.EvalSymlinks(path); err != nil || filepath.Ext(real) != ".service" {
		return ""
	}
	u := unitDirSet{dirs: dirs}
	for range maxAliasHops {
		to, err := linkPath(path)
		if err != nil || !u.has(to) {
			break
		}
		path = to
	}
	return filepath.Base(path)
}

// dirStamp tells a directory as it was listed from a later state of it, and
// from another directory of the same name. The modification time is not
// enough: tar, rsync and cp -p put an old one back after they have added a
// file, and an image may have the same for every directory. No program sets
// the change time.
type dirStamp struct {
	dev, ino     uint64
	mtime, ctime syscall.Timespec
}

func stampDir(fi fs.FileInfo) dirStamp {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return dirStamp{}
	}
	return dirStamp{uint64(st.Dev), st.Ino, st.Mtim, st.Ctim}
}

// The unit names of a directory, kept while its stamp stands, which making,
// removing or replacing a link changes: every unit that is loaded asks for
// them.
var unitLinks struct {
	sync.Mutex
	dirs map[string]unitLinkDir
}

// unitLinkDir is not written to once unitLinksIn has returned it.
type unitLinkDir struct {
	stamp dirStamp
	links map[string]string   // symlink -> the path it leads to (linkPath)
	to    map[string][]string // last component of that path -> the symlinks
	files map[string]bool     // unit names that are no link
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
	if d, ok := unitLinks.dirs[dir]; ok && d.stamp == stampDir(fi) {
		return d, nil
	}
	entries, err := readDropinDir(dir)
	if err != nil {
		return none(err)
	}
	d := unitLinkDir{stamp: stampDir(fi), links: map[string]string{}, to: map[string][]string{}, files: map[string]bool{}}
	for _, e := range entries {
		name := e.Name()
		if !sdUnitTypes[strings.TrimPrefix(filepath.Ext(name), ".")] {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			if to, err := linkPath(filepath.Join(dir, name)); err == nil && filepath.Base(to) != name {
				d.links[name] = to
				d.to[filepath.Base(to)] = append(d.to[filepath.Base(to)], name)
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
//
// It looks up what unit leads to and what leads to it, and does not go
// through the directories: asked several times for each unit, that made a
// load cost the square of their number.
func systemdUnitNames(unitDirs []string, unit string) (id string, aliases []string, err error) {
	ext := filepath.Ext(unit)
	in := unitDirSet{dirs: unitDirs}
	list := make([]unitLinkDir, len(unitDirs))
	for i, dir := range unitDirs {
		if j := slices.Index(unitDirs, dir); j < i {
			list[i] = list[j]
		} else if list[i], err = unitLinksIn(dir); err != nil {
			return "", nil, err
		}
	}
	// lookup returns the name that the link called name leads to and the
	// link's path, both empty when it is a file or leads out of the unit
	// directories. The directory of the higher priority decides for a name.
	lookup := func(name string) (to, path string, known bool) {
		for i, d := range list {
			if to, ok := d.links[name]; ok {
				if !in.has(to) {
					return "", "", true
				}
				return filepath.Base(to), filepath.Join(unitDirs[i], name), true
			}
			if d.files[name] {
				return "", "", true
			}
		}
		return "", "", false
	}
	// template is foo@.service for foo@bar.service, "" for any other.
	template := func(name string) string {
		if p, i, ok := cutInstance(strings.TrimSuffix(name, ext)); ok && i != "" {
			return p + "@" + ext
		}
		return ""
	}
	// An instance a unit directory has no file for is its template's.
	_, instance, _ := cutInstance(strings.TrimSuffix(unit, ext))
	inst := func(name string) string {
		if p, i, ok := cutInstance(strings.TrimSuffix(name, ext)); ok && i == "" && instance != "" {
			return p + "@" + instance + ext
		}
		return name
	}
	leadsTo := func(name string) string {
		for range maxAliasHops {
			to, path, known := lookup(name)
			if tmpl := template(name); !known && tmpl != "" {
				to, path, _ = lookup(tmpl)
			}
			// Only to a unit of the same type and instance that the unit
			// directories have, where the link does lead to a file.
			if to == "" || filepath.Ext(to) != ext {
				return name
			}
			if _, _, known := lookup(to); !known {
				p, _, isInst := cutInstance(strings.TrimSuffix(to, ext))
				if !isInst {
					return name
				}
				if _, _, known := lookup(p + "@" + ext); !known {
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
	// The links to id, then those to them, and so on.
	reach := map[string]bool{id: true}
	for level := []string{id}; len(level) > 0 && len(aliases) < maxAliasNames; {
		var found []string
		// linksTo takes the links whose path ends in target, where that is
		// still what the name leads to.
		linksTo := func(target string) {
			for _, d := range list {
				for _, name := range d.to[target] {
					a := inst(name)
					if filepath.Ext(name) != ext || reach[a] {
						continue
					}
					if to, _, _ := lookup(name); to == target && leadsTo(a) == id {
						reach[a] = true
						found = append(found, a)
					}
				}
			}
		}
		for _, name := range level {
			linksTo(name)
			if tmpl := template(name); tmpl != "" {
				linksTo(tmpl)
			}
		}
		aliases = append(aliases, found...)
		level = found
	}
	slices.Sort(aliases)
	return id, aliases, nil
}
