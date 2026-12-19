package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// systemd drop-ins: foo.service.d/*.conf beside a unit, in any of the
// unit directories, adding to or overriding the unit's assignments.
// `systemctl edit foo` writes /etc/systemd/system/foo.service.d/
// override.conf, and distributions ship drop-ins to adjust upstream
// units, so a unit read without them is not the unit systemd runs: the
// loader used to ignore them, and an admin's override changed nothing.
//
// The search follows systemd's src/shared/dropin.c and
// src/basic/conf-files.c:
//
//   - names, most specific first: the unit; for an instance, its
//     template; then the dash prefixes, so foo-bar-baz.service also
//     reads foo-bar-.service.d and foo-.service.d; then the same for
//     each other name the unit has, a symlink to it in a unit directory
//     (systemd_alias.go); and last the top-level service.d, which
//     applies to every service (socket.d to every socket, and so on);
//   - directories: for the unit's own names, each unit directory, in
//     priority order (/etc before /run before /usr/lib), and in it each
//     name's NAME.d that exists; then so for each other name, and for
//     the top-level one;
//   - files: every *.conf in those directories, one per file name, the
//     first found winning, so /etc/foo.service.d/10-x.conf overrides
//     /usr/lib/foo.service.d/10-x.conf and a /dev/null symlink of that
//     name masks it; applied in the lexical order of the file names.

// systemdDropinNames returns the names whose NAME.d directories hold
// drop-ins for unit, most specific first, but for the top-level "service".
func systemdDropinNames(unit string) []string {
	var names []string
	seen := map[string]bool{}
	var expand func(name string)
	expand = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
		ext := filepath.Ext(name)
		base, ok := strings.CutSuffix(name, ext)
		if !ok || !sdUnitTypes[strings.TrimPrefix(ext, ".")] {
			return
		}
		prefix, instance, isInstance := base, "", false
		if i := strings.IndexByte(base, '@'); i >= 0 {
			prefix, instance = base[:i], base[i+1:]
			if instance != "" {
				isInstance = true
				expand(prefix + "@" + ext) // the template
			}
		}
		// The dash prefix: "foo-bar" gives "foo-", and "foo-" (already a
		// prefix, with its trailing dash) gives "foo" with the dash chopped
		// once and then the next dash to the left, as unit_file_expand_
		// dropin_names does. A leading dash ends the walk.
		chopped := false
		for {
			dash := strings.LastIndexByte(prefix, '-')
			if dash <= 0 {
				return
			}
			if dash+1 < len(prefix) || chopped {
				prefix = prefix[:dash+1]
				break
			}
			prefix = prefix[:dash]
			chopped = true
		}
		// unit_name_build_from_type: an instance keeps its instance, a
		// template loses its "@" (foo-bar@.service gives foo-.service).
		built := prefix
		if isInstance {
			built += "@" + instance
		}
		expand(built + ext)
	}
	expand(unit)
	return names
}

// systemdDropinNameSets is the order NAME.d directories are looked through
// for unit: each set in every unit directory before the next set. The
// unit's own names come first, then those of each other name it has, then
// its type.
func systemdDropinNameSets(unitDirs []string, unit string) ([][]string, error) {
	id, aliases, err := systemdUnitNames(unitDirs, unit)
	if err != nil {
		return nil, err
	}
	sets := [][]string{systemdDropinNames(id)}
	for _, a := range aliases {
		sets = append(sets, systemdDropinNames(a))
	}
	return append(sets, []string{strings.TrimPrefix(filepath.Ext(unit), ".")}), nil
}

// systemdDropins returns the drop-in files of unit (a NAME.service file
// name) found in unitDirs, highest priority first, in the order systemd
// applies them.
//
// systemd logs a drop-in directory it cannot list and goes on. Here the
// load fails when slinit is short of descriptors or memory, or the disk
// does not answer, since what the directory holds may confine the service
// and is there the next time; also when a system instance has no
// permission for the directory itself. A user instance has none for many,
// and goes on with a warning, as does either when the unit directory cannot
// be searched. A name too long to exist and a symlink loop hold no drop-ins.
func systemdDropins(scope *ManagerScope, unitDirs []string, unit string) ([]string, []SystemdWarning, error) {
	var warns []SystemdWarning
	sets, err := systemdDropinNameSets(unitDirs, unit)
	if err != nil {
		return nil, nil, &dropinDirError{err}
	}
	byFile := map[string]string{} // file name -> path; the first one found wins
	closed := map[string]bool{}   // unit directories that cannot be searched
	for _, names := range sets {
		for _, dir := range unitDirs {
			for _, n := range names {
				if closed[dir] {
					break
				}
				d := filepath.Join(dir, n+".d")
				entries, err := readDropinDir(d)
				if noSuchDir(err) {
					continue
				}
				if errors.Is(err, fs.ErrPermission) {
					if _, serr := statDropinDir(d); errors.Is(serr, fs.ErrPermission) {
						warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("no permission to search %s: the drop-ins there are not applied", dir)})
						closed[dir] = true // nor for the other names
						break
					}
					if scope.IsUser() || os.Geteuid() != 0 { // or a tool run by a user
						warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("no permission to list %s: the drop-ins there are not applied", d)})
						continue
					}
				}
				if err != nil {
					return nil, nil, &dropinDirError{err}
				}
				for _, e := range entries {
					f := e.Name()
					if !strings.HasSuffix(f, ".conf") {
						continue
					}
					if _, ok := byFile[f]; !ok {
						byFile[f] = filepath.Join(dir, n+".d", f)
					}
				}
			}
		}
	}
	files := make([]string, 0, len(byFile))
	for f := range byFile {
		files = append(files, f)
	}
	sort.Strings(files)
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = byFile[f]
	}
	return out, warns, nil
}

// noSuchDir reports whether err, from listing a directory, says that there is
// none, under a name too long or through a loop of links included.
func noSuchDir(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.ELOOP)
}

// dropinDirError is a drop-in directory that fails the load.
type dropinDirError struct{ err error }

func (e *dropinDirError) Error() string { return "drop-in directory: " + e.err.Error() }
func (e *dropinDirError) Unwrap() error { return e.err }

// unitReadFails reports whether err, from reading a socket, timer or path
// unit of a service, fails the service's load. Left out with a warning, the
// service came back from a reload without its socket. Another error, such as
// one unreadable file, is still only a warning.
func unitReadFails(err error) bool {
	var dir *dropinDirError
	return errors.As(err, &dir) || process.IsShortage(err) || errors.Is(err, syscall.EIO)
}

// readDropinDir and statDropinDir are os.ReadDir and os.Stat. A test
// replaces them.
var (
	readDropinDir = os.ReadDir
	statDropinDir = os.Stat
)

// SystemdDropins returns the drop-in files that apply to the unit file
// named unit (NAME.service) in unitDirs, in the order they are applied.
func SystemdDropins(scope *ManagerScope, unitDirs []string, unit string) ([]string, []SystemdWarning, error) {
	return systemdDropins(scope, unitDirs, unit)
}

// readUnitAndDropins reads the unit file at path and the drop-ins that
// unit (NAME.service, NAME.socket ...) has in unitDirs. src, if any, notes
// them.
func readUnitAndDropins(src *sourceList, scope *ManagerScope, path string, unitDirs []string, unit string) (texts, read []string, warns []SystemdWarning, err error) {
	dropins, dirWarns, err := systemdDropins(scope, unitDirs, unit)
	if err != nil {
		return nil, nil, nil, err
	}
	src.file(path)
	src.dropins(scope, unitDirs, unit, dropins)
	texts, read, warns, err = readUnitFiles(path, dropins)
	return texts, read, append(dirWarns, warns...), err
}

// readUnitFiles reads the unit file at path and its drop-ins, in order.
// PID 1 reads them with the loader's lock held, so anything but a
// regular file is refused (openConfigFile): a FIFO named 10-x.conf
// blocked the open, and with it every later load, start and reload. A
// drop-in that is a dangling symlink is left out with a warning, as
// systemd leaves it out (config_parse takes ENOENT as nothing to read);
// any other that cannot be read is an error, for what it holds may
// confine the service.
func readUnitFiles(path string, dropins []string) (texts, read []string, warns []SystemdWarning, err error) {
	for i, p := range append([]string{path}, dropins...) {
		b, err := readUnitFile(p)
		if i > 0 && errors.Is(err, fs.ErrNotExist) {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("drop-in %s is a symbolic link to a file that does not exist — ignored, as systemd does", p)})
			continue
		}
		if err != nil {
			if i > 0 {
				err = fmt.Errorf("drop-in: %w", err)
			}
			return nil, nil, nil, err
		}
		texts = append(texts, string(b))
		read = append(read, p)
	}
	return texts, read, warns, nil
}

// maxUnitFile is the most read of one unit file or drop-in: PID 1 holds
// all of it in memory.
const maxUnitFile = 4 << 20

func readUnitFile(path string) ([]byte, error) {
	f, err := openConfigFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxUnitFile+1))
	if err == nil && len(b) > maxUnitFile {
		return nil, fmt.Errorf("%s is larger than %d MiB", path, maxUnitFile>>20)
	}
	return b, err
}
