package main

import (
	"fmt"
	"strings"
)

type options struct {
	files   []string
	strict  bool
	verbose bool
	root    string
	// catConfig / tldr: print the files in effect instead of applying
	// them; inline: the arguments are configuration lines.
	catConfig, tldr, inline bool
	// prefixes is --prefix: only keys under these (slashed, no leading
	// slash), as udev runs systemd-sysctl for an interface that appears.
	prefixes []string
	// verify: read every value back. save, revert: a file of
	// /run/sysctl.d to write or to remove, .conf included.
	verify       bool
	save, revert string
}

// parseArgs is the same getopt_long-lite walker as slinit-binfmt.
func parseArgs(args []string) (options, error) {
	var opts options
	i := 0
	hasValue := false // --flag=VALUE, VALUE possibly empty
	need := func(name, attached string) (string, error) {
		if attached != "" || hasValue {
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
		hasValue = false
		if strings.HasPrefix(name, "--") {
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				hasValue = true
				attached = name[eq+1:]
				name = name[:eq]
			}
		} else if len(name) > 2 {
			attached = name[2:]
			name = name[:2]
		}
		switch name {
		case "-s", "--strict":
			opts.strict = true
		case "--cat-config":
			opts.catConfig = true
		case "--tldr":
			opts.tldr = true
		case "--inline":
			opts.inline = true
		case "--verify":
			opts.verify = true
		case "--save", "--revert":
			v, err := need(name, attached)
			if err != nil {
				return opts, err
			}
			if v, err = confFileName(name, v); err != nil {
				return opts, err
			}
			if name == "--save" {
				opts.save = v
			} else {
				opts.revert = v
			}
		case "-v", "--verbose":
			opts.verbose = true
		case "-p", "--prefix":
			v, err := need(name, attached)
			if err != nil {
				return opts, err
			}
			// /net/ipv4/conf/eth0.100, /proc/sys/net/..., or the dotted
			// net.ipv4.conf.eth0/100: normalised as keys are, so the dot
			// of a VLAN in a slashed prefix stays (udev passes those).
			v = strings.TrimPrefix(v, "/proc/sys")
			v = strings.Trim(normalizeKey(strings.TrimLeft(v, "/")), "/")
			if v == "" {
				return opts, fmt.Errorf("empty --prefix")
			}
			opts.prefixes = append(opts.prefixes, v)
		case "--root":
			v, err := need(name, attached)
			if err != nil {
				return opts, err
			}
			opts.root = v
		case "-h", "--help":
			printUsage()
			return opts, errHelp
		case "-V", "--version":
			return opts, errVersion
		default:
			return opts, fmt.Errorf("unknown flag: %s", name)
		}
	}
	if (opts.catConfig || opts.tldr) && (len(opts.files) > 0 || opts.inline) {
		return opts, fmt.Errorf("--cat-config and --tldr take no files and no --inline")
	}
	if opts.inline && len(opts.files) == 0 {
		return opts, fmt.Errorf("--inline requires arguments")
	}
	if opts.save != "" && len(opts.files) == 0 {
		return opts, fmt.Errorf("--save requires files, or --inline and lines")
	}
	return opts, nil
}

var (
	errHelp    = fmt.Errorf("help requested")
	errVersion = fmt.Errorf("version requested")
)

func printUsage() {
	fmt.Print(`Usage: slinit-sysctl [OPTIONS] [FILE...]

Without arguments, applies every *.conf under:
  /usr/lib/sysctl.d, /usr/local/lib/sysctl.d, /run/sysctl.d, /etc/sysctl.d
Then applies /etc/sysctl.conf if it exists.

Line format:
  key.dotted.or/slashed = value       # regular
  -key.dotted = value                 # ignore write errors (best-effort)
  net.ipv4.conf.*.rp_filter = 2       # glob: every matching key
  -net.ipv4.conf.all.rp_filter        # exclude a key from the globs
  ; or # in column 0                  # comment

A bad line is reported with file:line and skipped; the rest applies.
A missing tunable or a refused write (EROFS/EACCES/EPERM) is ignored
unless --strict.

Options:
  -s, --strict     every failed write is an error ('-' prefix included)
  -v, --verbose    print a summary line to stderr; log skipped writes
  -p, --prefix=KEY only keys under KEY (/net/ipv4/conf/eth0); repeatable,
                   as udev runs it for an interface that appears
      --root DIR   prefix DIR onto every hardcoded path (test seam)
  -h, --help       this help
  -V, --version    version string
      --cat-config print the files that would be read, then exit
      --tldr       as --cat-config, without comments and empty lines
      --inline     the arguments are configuration lines, not files
      --verify     read every value back; one that differs is a failed write
      --save=NAME  write the settings of FILE... to /run/sysctl.d/NAME.conf,
                   then apply them
      --revert=NAME
                   remove /run/sysctl.d/NAME.conf first

A FILE of "-" is read from standard input. Without FILEs, the credential
sysctl.extra ($CREDENTIALS_DIRECTORY) is read after the other files.

Exit: 0 ok  1 at least one non-ignored failure  2 usage
`)
}
