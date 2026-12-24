// slinit-sysctl — systemd-sysctl(1) clone.
//
// Applies kernel tunables from sysctl.d(5) config files to
// /proc/sys/*. Called once at boot so every /etc/sysctl.d/*.conf and
// /usr/lib/sysctl.d/*.conf entry (net.ipv4.ip_forward=1,
// vm.swappiness=60, fs.file-max=…, kernel.printk=4 4 1 7, and
// friends) actually takes effect. Without it the kernel boots with
// its default values regardless of what the distro shipped under
// /usr/lib/sysctl.d/.
//
// Usage
//
//	slinit-sysctl                # apply everything the discovery finds
//	slinit-sysctl PATH1 PATH2    # apply only the named files
//	slinit-sysctl --strict       # disable dash-prefix "ignore errors"
//	slinit-sysctl --root=DIR     # test seam: rewrite every hardcoded path
//
// Exit codes: 0 success  1 partial failure  2 usage.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/slinit/internal/confdir"
)

const (
	exitOK       = 0
	exitFailure  = 1
	exitBadUsage = 2
)

var version = "dev"

func main() {
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		switch err {
		case errHelp:
			os.Exit(exitOK)
		case errVersion:
			fmt.Printf("slinit-sysctl %s\n", version)
			os.Exit(exitOK)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitBadUsage)
	}

	if opts.root != "" {
		sysctlDirs = prefixDirs(opts.root, sysctlDirs)
		legacySysctlConf = filepath.Join(opts.root, legacySysctlConf)
		procSysRoot = filepath.Join(opts.root, procSysRoot)
		runSysctlDir = filepath.Join(opts.root, runSysctlDir)
		createMissing = true
	}

	keyPrefixes, verifyWrites, saveName = opts.prefixes, opts.verify, opts.save
	if opts.revert != "" {
		if err := revert(opts.revert); err != nil {
			fmt.Fprintln(os.Stderr, "--revert:", err)
			os.Exit(exitFailure)
		}
	}
	paths := opts.files
	if opts.catConfig || opts.tldr {
		if err := confdir.Cat(os.Stdout, discover(sysctlDirs, legacySysctlConf), opts.tldr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(exitFailure)
		}
		return
	}
	var res *applyResult
	if opts.inline {
		res = applyInline(paths, opts.strict, opts.verbose)
	} else {
		var credErr error
		if len(paths) == 0 {
			paths = discover(sysctlDirs, legacySysctlConf)
			var cred string
			if cred, credErr = credentialPath(); cred != "" {
				paths = append(paths, cred)
			}
		}
		res = applyFiles(paths, opts.strict, opts.verbose)
		if credErr != nil {
			res.errors = append(res.errors, credErr)
		}
	}
	for _, w := range res.warnings {
		fmt.Fprintln(os.Stderr, w)
	}
	for _, e := range res.errors {
		fmt.Fprintln(os.Stderr, e)
	}
	if opts.verbose {
		fmt.Fprintln(os.Stderr, res.String())
	}
	if len(res.errors) > 0 {
		os.Exit(exitFailure)
	}
}

// prefixDirs joins root onto every entry, matching what
// slinit-binfmt does — used by the --root test seam so a fixture
// tree replaces the system paths without any conditional branches
// inside apply().
func prefixDirs(root string, dirs []string) []string {
	out := make([]string, len(dirs))
	for i, d := range dirs {
		out[i] = filepath.Join(root, strings.TrimPrefix(d, "/"))
	}
	return out
}
