package main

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

	"golang.org/x/sys/unix"
)

// Drop-in directories for logind.conf and sleep.conf.
//
// systemd and elogind read a configuration file as its main file plus
// every *.conf in <name>.conf.d/ directories under /etc, /run,
// /usr/local/lib and /usr/lib (config_parse_standard_file_with_dropins).
// Only the main file was read here, so a distribution's or an
// operator's logind.conf.d/50-lid.conf saying HandleLidSwitch= or
// KillUserProcesses= was silently ignored.
//
// The semantics are systemd's:
//
//   - the main file is the first of its candidates that exists; here
//     that stays /etc/slinit/<name>, then /etc/elogind/<name>, exactly
//     as before drop-ins were read, so a setup without drop-ins is
//     read the same;
//   - drop-ins are the *.conf files in the <name>.d directories, listed
//     in priority order. A file name seen in a higher-priority
//     directory hides the same name in every lower one, and a drop-in
//     that is a symlink to /dev/null (or /dev/null itself) masks that
//     name without contributing anything;
//   - the drop-ins left are applied after the main file in the order of
//     their file names, whichever directory each came from, so a later
//     key overrides an earlier one;
//   - a main file that is the same file as one of the drop-ins is not
//     read twice (systemd skips it as the main file).
//
// Two namespaces are read: slinit's own and elogind's, so the drop-ins
// an elogind package or an operator migrating off it installed keep
// applying, just as its main file already did. Within each location
// slinit's directory comes first, so a same-named drop-in in
// /etc/slinit/logind.conf.d hides /etc/elogind/logind.conf.d's; across
// locations /etc beats /run beats /usr/local/lib beats /usr/lib for
// both namespaces, so an administrator's file always masks a vendor's.

// confRoot prefixes every configuration path: "/" in the daemon, a
// temporary directory in the tests, which must never read the real /etc.
var confRoot = "/"

// confNamespaces are the directory names read under each location,
// highest priority first.
var confNamespaces = []string{"slinit", "elogind"}

// confLocations are systemd's CONF_PATHS, highest priority first.
var confLocations = []string{"etc", "run", "usr/local/lib", "usr/lib"}

// confLayout is where one configuration file and its drop-ins live.
type confLayout struct {
	// Main are the candidate main files; the first that exists is read.
	Main []string
	// DropinDirs are the <name>.d directories, highest priority first.
	DropinDirs []string
}

// confLayoutFor is the layout of name ("logind.conf", "sleep.conf")
// under confRoot.
func confLayoutFor(name string) confLayout {
	var l confLayout
	for _, ns := range confNamespaces {
		l.Main = append(l.Main, filepath.Join(confRoot, "etc", ns, name))
	}
	for _, loc := range confLocations {
		for _, ns := range confNamespaces {
			l.DropinDirs = append(l.DropinDirs, filepath.Join(confRoot, loc, ns, name+".d"))
		}
	}
	return l
}

// confFile is one file read: its path and contents.
type confFile struct {
	Path string
	Data string
}

// Bounds on what is read. The files are root's, but nothing written to
// them should make the daemon allocate without limit: a logind.conf is
// a few KiB, and a directory holding thousands of drop-ins is a mistake.
const (
	confFileMaxBytes = 1 << 20
	confDropinsMax   = 256
)

// readConfFiles returns the files of l in the order to apply them —
// the main file, then the drop-ins sorted by name — and what went wrong
// on the way. A missing file or directory is not a problem; one that
// exists and cannot be read is reported, never silently skipped, since
// a drop-in that is not applied is a setting that is not in force.
func readConfFiles(l confLayout) (files []confFile, warnings []string) {
	warnf := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}

	// Collect the drop-ins first: the main file is skipped when it is
	// one of them.
	type dropin struct {
		name, path string
		info       os.FileInfo
	}
	seen := map[string]bool{} // names taken, by a file or a mask
	var dropins []dropin
	for _, dir := range l.DropinDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				warnf("%s: cannot list drop-ins: %v", dir, err)
			}
			// ReadDir returns what it read before an error; use none of
			// a directory only half listed, as its order is unknown.
			continue
		}
		for _, e := range entries {
			name := e.Name()
			// systemd skips hidden files and takes only *.conf.
			if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".conf") || seen[name] {
				continue
			}
			p := filepath.Join(dir, name)
			info, err := os.Stat(p) // follows symlinks, as systemd's chase
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					warnf("%s: %v", p, err)
				}
				// A dangling symlink is nothing, and masks nothing.
				continue
			}
			if isDevNull(info) {
				seen[name] = true // a mask
				continue
			}
			if !info.Mode().IsRegular() {
				continue // a directory named x.conf, a socket: not a drop-in
			}
			seen[name] = true
			dropins = append(dropins, dropin{name, p, info})
		}
	}
	sort.Slice(dropins, func(i, j int) bool { return dropins[i].name < dropins[j].name })
	if len(dropins) > confDropinsMax {
		warnf("%d drop-ins for %s; reading the first %d by name", len(dropins),
			filepath.Base(l.Main[0]), confDropinsMax)
		dropins = dropins[:confDropinsMax]
	}

	for _, p := range l.Main {
		info, err := os.Stat(p)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				warnf("%s: %v", p, err)
			}
			continue
		}
		dup := false
		for _, d := range dropins {
			if os.SameFile(info, d.info) {
				dup = true
				break
			}
		}
		if dup || isDevNull(info) {
			break // found, and nothing of its own to read
		}
		if data, err := readConfFile(p); err != nil {
			warnf("%s: %v", p, err)
		} else {
			files = append(files, confFile{p, data})
		}
		break
	}
	for _, d := range dropins {
		if data, err := readConfFile(d.path); err != nil {
			warnf("%s: %v", d.path, err)
		} else {
			files = append(files, confFile{d.path, data})
		}
	}
	return files, warnings
}

// isDevNull reports whether info is /dev/null, a drop-in's mask.
func isDevNull(info os.FileInfo) bool {
	if info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && unix.Major(uint64(st.Rdev)) == 1 && unix.Minor(uint64(st.Rdev)) == 3
}

// readConfFile reads one regular file of at most confFileMaxBytes.
// O_NONBLOCK and the fstat keep a FIFO swapped in after the listing
// from hanging the daemon on open or read.
func readConfFile(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, confFileMaxBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > confFileMaxBytes {
		return "", fmt.Errorf("larger than %d bytes, not read", confFileMaxBytes)
	}
	return string(b), nil
}

// confPaths lists the paths of files, for the debug log.
func confPaths(files []confFile) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}
