package main

import "strings"

// getoptArgs rewrites a getopt_long(3) command line for package flag, so
// that checkpath lines of OpenRC's init scripts do what they do there:
// options may follow a path ("-d /run/foo -m 0755"), short ones may be
// joined ("-dm0755"). flag stopped at the first path, and made the rest
// of the line into directories. -q, -v, -C and -s (and their long names)
// have no meaning here and are dropped.
func getoptArgs(args []string) []string {
	var opts, paths []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			paths = append(paths, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			paths = append(paths, a)
			continue
		}
		name, _, attached := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch name {
		case "quiet", "verbose", "nocolor", "symlinks":
			continue
		case "mode", "owner", "m", "o":
			opts = append(opts, a)
			if !attached && i+1 < len(args) {
				i++
				opts = append(opts, args[i])
			}
			continue
		}
		if strings.HasPrefix(a, "--") || isLong(name) {
			opts = append(opts, a) // flag knows it, or says that it does not
			continue
		}
		for j := 1; j < len(a); j++ {
			switch c := a[j]; c {
			case 'q', 'v', 'C', 's':
			case 'm', 'o':
				opts = append(opts, "-"+string(c))
				if rest := a[j+1:]; rest != "" {
					opts = append(opts, rest)
				} else if i+1 < len(args) {
					i++
					opts = append(opts, args[i])
				}
				j = len(a)
			default:
				opts = append(opts, "-"+string(c))
			}
		}
	}
	return append(append(opts, "--"), paths...)
}

// isLong reports whether name is a long option, which flag also takes
// with one dash.
func isLong(name string) bool {
	switch name {
	case "directory", "directory-truncate", "file", "file-truncate", "pipe", "writable", "help":
		return true
	}
	return false
}
