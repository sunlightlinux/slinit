// slinit-mountinfo — OpenRC-compatible /proc/mounts query utility.
//
// Drop-in replacement for OpenRC's mountinfo(8): parses the kernel
// mount table, applies regex + netdev + positional filters, and
// prints one field per matching entry in reverse order (the order
// init.d scripts want for umount sequencing).
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/fstab"
	"github.com/sunlightlinux/slinit/pkg/mounts"
)

const (
	exitOK       = 0
	exitFailure  = 1
	exitBadUsage = 2
)

// outputField selects which field of the entry we print for matching
// rows. Default is the mountpoint (fs_file).
type outputField int

const (
	fieldMountPoint outputField = iota
	fieldOptions
	fieldFstype
	fieldNode // fs_spec / mnt_fsname
)

type netFilter int

const (
	netIgnore netFilter = iota
	netYes
	netNo
)

type options struct {
	// Output selector.
	field outputField

	// Regex filters (nil = don't filter on that dimension).
	fstypeRe, skipFstypeRe   *regexp.Regexp
	nodeRe, skipNodeRe       *regexp.Regexp
	optionsRe, skipOptionsRe *regexp.Regexp
	pointRe, skipPointRe     *regexp.Regexp

	// _netdev via /etc/fstab.
	netdev netFilter

	// quiet is set by -q; an EINFO_QUIET inherited from the
	// environment silences output too (OpenRC's mountinfo.c, unlike
	// fstabinfo.c, does not unset it).
	quiet bool

	// Positional list of mountpoints. When non-empty, only entries
	// whose fs_file matches one of these are printed.
	mountpoints []string

	// Test seams — non-standard.
	procMounts string
	etcFstab   string
}

func main() {
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		switch err {
		case errHelp:
			os.Exit(exitOK)
		case errVersion:
			fmt.Printf("slinit-mountinfo %s\n", version)
			os.Exit(exitOK)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitBadUsage)
	}
	os.Exit(run(opts))
}

// run reads the mount table and drives the filter chain. Returns an
// LSB-style exit code so init.d scripts can `if slinit-mountinfo…`
// their conditionals.
func run(opts options) int {
	entries, err := mounts.ReadFile(opts.procMounts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", opts.procMounts, err)
		return exitFailure
	}

	// fstab is only consulted when a netdev filter is active. Missing
	// fstab is fatal only in that case — the rest of the tool works
	// without one.
	var fstabEntries []fstab.Entry
	if opts.netdev != netIgnore {
		fstabEntries, err = fstab.ReadFile(opts.etcFstab)
		if err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", opts.etcFstab, err)
			return exitFailure
		}
	}

	quiet := opts.quiet || isTruthy(os.Getenv("EINFO_QUIET"))
	matched := 0
	// Reverse iteration matches OpenRC: init.d scripts want the
	// deepest / most-recent mount first for umount sequencing.
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if !accept(e, opts, fstabEntries) {
			continue
		}
		matched++
		if quiet {
			continue
		}
		printField(e, opts.field)
	}
	if matched == 0 {
		return exitFailure
	}
	return exitOK
}

// accept walks every filter in the same order as OpenRC's
// process_mount(), so a straight port of a script that relied on
// filter precedence keeps its shape.
func accept(e fstab.Entry, opts options, fstabEntries []fstab.Entry) bool {
	// Silly rootfs — skip on Linux, matches OpenRC.
	if e.VFSType == "rootfs" {
		return false
	}

	// The netdev test, exactly as process_mount() in OpenRC's
	// mountinfo.c: it applies only when the mountpoint is in fstab or
	// positional mountpoints were given; then it alone decides and the
	// node/fstype/options regexen are skipped. A mount absent from fstab
	// with no positional arguments falls through to the regexen, so
	// `mountinfo -e` also lists every mount fstab does not know about.
	status := mounts.NetdevUnknown
	if opts.netdev != netIgnore {
		status = mounts.LookupNetdev(fstabEntries, e.File)
	}
	netdevApplies := status != mounts.NetdevUnknown || len(opts.mountpoints) > 0
	if opts.netdev == netYes && netdevApplies {
		if status != mounts.NetdevYes {
			return false
		}
	} else if opts.netdev == netNo && netdevApplies {
		if status != mounts.NetdevNo {
			return false
		}
	} else {
		if opts.nodeRe != nil && !opts.nodeRe.MatchString(e.Spec) {
			return false
		}
		if opts.skipNodeRe != nil && opts.skipNodeRe.MatchString(e.Spec) {
			return false
		}
		if opts.fstypeRe != nil && !opts.fstypeRe.MatchString(e.VFSType) {
			return false
		}
		if opts.skipFstypeRe != nil && opts.skipFstypeRe.MatchString(e.VFSType) {
			return false
		}
		if opts.optionsRe != nil && !opts.optionsRe.MatchString(e.MntOps) {
			return false
		}
		if opts.skipOptionsRe != nil && opts.skipOptionsRe.MatchString(e.MntOps) {
			return false
		}
	}

	if opts.pointRe != nil && !opts.pointRe.MatchString(e.File) {
		return false
	}
	if opts.skipPointRe != nil && opts.skipPointRe.MatchString(e.File) {
		return false
	}

	if len(opts.mountpoints) > 0 {
		found := false
		for _, mp := range opts.mountpoints {
			if e.File == mp {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// printField prints one field the way OpenRC does: the raw
// /proc/mounts text. mounts.ReadFile decodes the octal escapes in the spec
// and mountpoint (\040 space, \011 tab, \012 newline, \134
// backslash) so matching works on real paths; they are re-encoded
// here, or a mountpoint with a space would print as two words and a
// newline would split one entry into two lines.
func printField(e fstab.Entry, f outputField) {
	switch f {
	case fieldMountPoint:
		fmt.Println(escapeMountField(e.File, pathEscapes))
	case fieldOptions:
		fmt.Println(e.MntOps)
	case fieldFstype:
		fmt.Println(e.VFSType)
	case fieldNode:
		fmt.Println(escapeMountField(e.Spec, devnameEscapes))
	}
}

// The bytes the kernel escapes in /proc/mounts (fs/proc_namespace.c):
// seq_path_root() for the mountpoint, mangle() for the device name.
const (
	pathEscapes    = " \t\n\\"
	devnameEscapes = " \t\n\\#"
)

// escapeMountField encodes every byte of s found in set as \ooo, the
// inverse of mounts.ReadFile's decoding.
func escapeMountField(s, set string) string {
	if !strings.ContainsAny(s, set) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; strings.IndexByte(set, c) >= 0 {
			fmt.Fprintf(&b, "\\%03o", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "y", "yes", "true", "on":
		return true
	}
	return false
}

// realpath is used on positional mountpoint arguments so that a
// symlinked pathspec still matches its canonical form in the mount
// table. Errors fall back to the original path — OpenRC does the
// same via realpath(3).
func realpath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return abs
	}
	return real
}
