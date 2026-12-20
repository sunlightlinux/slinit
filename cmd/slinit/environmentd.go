package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/envfile"
)

// environment.d(5): the *.conf files that give every service of a user's
// service manager its variables, as systemd --user reads them (its
// 30-systemd-environment-d-generator). A desktop, an input method or a
// package such as flatpak drops one there.

// systemEnvironmentDirs is where they are, highest precedence first, after
// the user's own directory.
var systemEnvironmentDirs = []string{
	"/etc/environment.d",
	"/run/environment.d",
	"/usr/local/lib/environment.d",
	"/usr/lib/environment.d",
}

// environmentDirs is all of them. The user's own follows $XDG_CONFIG_HOME
// only when that is an absolute path.
func environmentDirs() []string {
	if c := config.CurrentManagerScope(true).ConfigDir; c != "" {
		return append([]string{filepath.Join(c, "environment.d")}, systemEnvironmentDirs...)
	}
	return systemEnvironmentDirs
}

// maxEnvironmentFile bounds one file, which is also what one expansion goes
// over, again for each brace that does not end. maxEnvironmentValue bounds
// what a value expands to: execve takes no longer string (MAX_ARG_STRLEN).
const (
	maxEnvironmentFile  = 64 << 10
	maxEnvironmentValue = 128 << 10
)

// environmentFiles lists the *.conf files of dirs, highest precedence first,
// in the order they are read: by name, whatever their directory. A file hides
// those of its name further down the list, also when it is empty or a link to
// /dev/null.
func environmentFiles(dirs []string, warn func(format string, args ...any)) []string {
	byName := map[string]string{}
	var names []string
	for _, dir := range dirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				warn("environment.d: %v", err)
			}
			continue
		}
		for _, e := range ents {
			name := e.Name()
			if _, have := byName[name]; have || !strings.HasSuffix(name, ".conf") || name[0] == '.' {
				continue
			}
			path := filepath.Join(dir, name)
			fi, err := os.Stat(path)
			if err != nil {
				// A link to a file that is not there (99-environment.conf,
				// to /etc/environment) is none.
				if !os.IsNotExist(err) {
					warn("environment.d: %v", err)
				}
				continue
			}
			null := fi.Mode()&os.ModeCharDevice != 0
			if !fi.Mode().IsRegular() && !null {
				warn("environment.d: %s is not a regular file", path)
				continue
			}
			byName[name] = path
			if !null {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	for i, n := range names {
		names[i] = byName[n]
	}
	return names
}

// readEnvironmentD reads the files of dirs into KEY=VALUE, each key once. A
// value may refer to the variables set before it, and to those of getenv. A
// file that cannot be read is left out.
func readEnvironmentD(dirs []string, getenv func(string) string, warn func(format string, args ...any)) map[string]string {
	env := map[string]string{}
	get := func(name string) string {
		if v, ok := env[name]; ok {
			return v
		}
		return getenv(name)
	}
	for _, path := range environmentFiles(dirs, warn) {
		b, err := readEnvironmentFile(path)
		if err != nil {
			warn("environment.d: %v", err)
			continue
		}
		for _, kv := range envfile.Parse(b) {
			k, v, _ := strings.Cut(kv, "=")
			if v == "" {
				continue // as in systemd: what k was set to before stays
			}
			v = expandEnvironment(v, get)
			if len(k)+len(v)+2 > maxEnvironmentValue {
				warn("environment.d: %s: the value of %s is too long", path, k)
			} else if strings.IndexByte(v, 0) < 0 {
				env[k] = v
			}
		}
	}
	return env
}

func readEnvironmentFile(path string) ([]byte, error) {
	// A fifo must not hold the instance up.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxEnvironmentFile+1))
	if err == nil && len(b) > maxEnvironmentFile {
		return nil, fmt.Errorf("%s is larger than %d KiB", path, maxEnvironmentFile>>10)
	}
	return b, err
}

// expandEnvironment expands $NAME, ${NAME}, ${NAME:-default} (NAME is unset
// or empty) and ${NAME:+other} (it is neither) in s; default and other are
// expanded too. $$ is a dollar sign. A name that is none is empty, and what
// does not end is left as it is.
func expandEnvironment(s string, get func(string) string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '$')
		if i < 0 || i+1 == len(s) || b.Len() > maxEnvironmentValue {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		s = s[i:]
		switch c := s[1]; {
		case c == '$':
			b.WriteByte('$')
			s = s[2:]
		case c == '{':
			v, n := expandBraces(s, get)
			b.WriteString(v)
			s = s[n:]
		case nameByte(c):
			n := 2
			for n < len(s) && nameByte(s[n]) {
				n++
			}
			b.WriteString(get(s[1:n]))
			s = s[n:]
		default:
			b.WriteByte('$')
			s = s[1:]
		}
	}
}

// expandBraces expands the ${...} s begins with, and returns how much of s
// that is.
func expandBraces(s string, get func(string) string) (value string, n int) {
	end := strings.IndexAny(s, "}:")
	if end < 0 {
		return s[:2], 2
	}
	name := s[2:end]
	if s[end] == '}' {
		return get(name), end + 1
	}
	if end+1 == len(s) || s[end+1] != '-' && s[end+1] != '+' {
		return s[:2], 2
	}
	word := end + 2
	for i, depth := word, 1; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth > 0 {
				continue
			}
			v := get(name)
			if s[end+1] == '-' && v == "" || s[end+1] == '+' && v != "" {
				v = expandEnvironment(s[word:i], get)
			} else if s[end+1] == '+' {
				v = ""
			}
			return v, i + 1
		}
	}
	return s[:2], 2
}

func nameByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
