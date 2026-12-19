package main

import (
	"fmt"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/fstab"
)

var version = "dev"

// parseArgs is the same getopt_long-lite walker used by the other
// slinit standalone binaries: fused short values (`-p=1`), spaced
// long values (`--fstype ext4`), and `--flag=value`. --passno accepts
// a `=N`/`<N`/`>N` operator, otherwise it's a plain mountpoint.
func parseArgs(args []string) (options, error) {
	opts := options{
		mode:      outputFile,
		fstabPath: fstab.DefaultPath,
	}
	i := 0
	// hasAttached is whether the current option carried its value in
	// the same word (--opt=VALUE, -oVALUE). An empty VALUE is a value:
	// `--node-regex= /mnt` must not take /mnt for the regex.
	hasAttached := false
	need := func(name, attached string) (string, error) {
		if hasAttached {
			return attached, nil
		}
		if i+1 >= len(args) {
			return "", fmt.Errorf("flag %s requires an argument", name)
		}
		i++
		return args[i], nil
	}

	for i = 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			opts.files = append(opts.files, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			opts.files = append(opts.files, a)
			continue
		}
		name := a
		attached := ""
		hasAttached = false
		if strings.HasPrefix(name, "--") {
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				attached = name[eq+1:]
				name = name[:eq]
				hasAttached = true
			}
		} else if len(name) > 2 {
			if shortTakesArg(name[:2]) {
				attached = name[2:]
				name = name[:2]
				hasAttached = true
			} else {
				// A cluster of flags (-qv, -iq): getopt takes them one at
				// a time. Handle the first now and the rest as the next
				// word, instead of dropping them silently.
				args = append(append(append([]string(nil), args[:i+1]...), "-"+name[2:]), args[i+1:]...)
				name = name[:2]
			}
		}
		switch name {
		case "-M", "--mount":
			opts.mode = outputMount
		case "-R", "--remount":
			opts.mode = outputRemount
		case "-b", "--blockdevice":
			opts.mode = outputBlockDev
		case "-o", "--options":
			opts.mode = outputOptions
		case "-m", "--mountargs":
			opts.mode = outputMountArgs
		case "-p", "--passno":
			v, err := need(name, attached)
			if err != nil {
				return opts, err
			}
			op, val, plain, err := parsePassNoArg(v)
			if err != nil {
				return opts, err
			}
			if op != 0 {
				opts.selectors = append(opts.selectors, selector{passnoOp: op, passnoValue: val})
			} else {
				// Plain form: print the passno of an explicit mountpoint.
				opts.selectors = append(opts.selectors, selector{file: plain})
				opts.mode = outputPassno
			}
		case "-t", "--fstype":
			v, err := need(name, attached)
			if err != nil {
				return opts, err
			}
			opts.selectors = append(opts.selectors, selector{fstypes: strings.Split(v, ",")})
		case "--file":
			// Non-standard but useful: override fstab path (test seam).
			v, err := need(name, attached)
			if err != nil {
				return opts, err
			}
			opts.fstabPath = v
		case "-h", "--help":
			printUsage()
			return opts, errHelp
		case "-V", "--version":
			return opts, errVersion
		case "-q", "--quiet":
			// The only way to silence output: fstabinfo.c unsets an
			// inherited EINFO_QUIET and lets -q set it.
			opts.quiet = true
		case "-v", "--verbose":
			// Cosmetic — no per-line diagnostics to gate on.
		default:
			return opts, fmt.Errorf("unknown flag: %s", name)
		}
	}
	return opts, nil
}

// shortTakesArg reports whether the short option takes a value.
func shortTakesArg(name string) bool {
	switch name {
	case "-p", "-t":
		return true
	}
	return false
}

var (
	errHelp    = fmt.Errorf("help requested")
	errVersion = fmt.Errorf("version requested")
)

func printUsage() {
	fmt.Print(`Usage: slinit-fstabinfo [OPTIONS] [MOUNTPOINT...]

Output modes (default: mountpoint):
  -b, --blockdevice           print the block device / fs_spec field
  -o, --options               print the mount options field
  -m, --mountargs             print the args mount(8) would consume
  -p, --passno {=N|<N|>N}     filter by passno with an operator
  -p, --passno MOUNTPOINT     print passno for a specific mountpoint

Actions:
  -M, --mount                 invoke mount(8) for matching entries
  -R, --remount               invoke mount -o remount for matching entries

Selection (each -t / -p OP N adds its matches to one list):
  -t, --fstype TYPE[,TYPE]    entries with the given fs type(s)
      MOUNTPOINT...           keep only these from the list; if the list
                              is empty, select these mountpoints instead

Misc:
      --file PATH             use PATH instead of /etc/fstab (test seam)
  -q, --quiet                 print nothing (actions and exit status unchanged);
                              an inherited EINFO_QUIET is ignored
  -h, --help                  this help
  -V, --version               version string

Exit: 0 = ok  1 = nothing selected / mountpoint not in fstab
      other = sum of mount(8) exit codes  2 = usage
`)
}
