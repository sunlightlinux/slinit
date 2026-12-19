package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/unitname"
)

// sourceList is what a description was read from, kept with the service to
// tell whether a reload would read the same (NeedDaemonReload=): each file,
// those looked for and not there, and the drop-ins each systemd unit had.
type sourceList struct {
	files    []fileStamp
	scope    *ManagerScope
	unitDirs []string
	units    []unitDropins
}

type unitDropins struct {
	unit string
	list []string
}

// fileStamp is a file as it was before it was read, so that a change made
// while it was being read shows.
type fileStamp struct {
	path    string
	there   bool
	unknown bool // it could not be looked at
	mtime   int64
	size    int64
	ino     uint64
}

func stampFile(path string) fileStamp {
	s := fileStamp{path: path}
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return s
	case err != nil:
		s.unknown = true
		return s
	}
	s.there = true
	// The kernel's own files have the time they are looked at, and a mask's
	// is that of /dev/null: systemd does not go by them either.
	if !fi.Mode().IsRegular() || strings.HasPrefix(path, "/proc/") || strings.HasPrefix(path, "/sys/") {
		return s
	}
	s.mtime, s.size = fi.ModTime().UnixNano(), fi.Size()
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		s.ino = st.Ino
	}
	return s
}

// file notes path, about to be read or looked for.
func (l *sourceList) file(path string) (there bool) {
	if l == nil {
		return false
	}
	s := stampFile(path)
	l.files = append(l.files, s)
	return s.there
}

// search notes the first of name in dirs, and that those before it are not
// there.
func (l *sourceList) search(name string, dirs []string) {
	if l == nil {
		return
	}
	for _, d := range dirs {
		if l.file(filepath.Join(d, name)) {
			return
		}
	}
}

// ownUnits notes name, the socket, timer or path unit of a service, and for
// an instance its template's (findOwnUnit).
func (l *sourceList) ownUnits(name string, dirs []string) {
	l.search(name, dirs)
	if unitname.IsValid(name, unitname.Instance) {
		prefix, _, _ := cutInstance(name)
		l.search(prefix+"@"+filepath.Ext(name), dirs)
	}
}

// dropins notes the drop-ins unit has.
func (l *sourceList) dropins(scope *ManagerScope, unitDirs []string, unit string, list []string) {
	if l == nil {
		return
	}
	l.scope, l.unitDirs = scope, unitDirs
	l.units = append(l.units, unitDropins{unit, list})
	for _, p := range list {
		l.file(p)
	}
}

// changed says whether a load would read something else now. known is false
// when that cannot be told; it never is together with changed.
func (l *sourceList) changed() (changed, known bool) {
	known = true
	for _, was := range l.files {
		now := stampFile(was.path)
		switch {
		case was.unknown || now.unknown:
			known = false
		case now != was:
			return true, true
		}
	}
	for _, u := range l.units {
		now, warns, err := systemdDropins(l.scope, l.unitDirs, u.unit)
		switch {
		case err != nil || len(warns) > 0: // a directory that cannot be read
			known = false
		case !slices.Equal(now, u.list):
			return true, true
		}
	}
	return false, known
}
