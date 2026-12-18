// Package posixglob matches shell patterns as glob(3) and fnmatch(3) read
// them, which is what systemd's files and tools take. Go's path.Match
// and filepath.Glob differ in brackets: for them [!a] is "! or a", the
// opposite of what is meant.
package posixglob

import (
	"cmp"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
)

// posixClasses are the bracket classes, as ASCII ranges (the C locale's).
var posixClasses = map[string]string{
	"alnum": "0-9A-Za-z", "alpha": "A-Za-z", "blank": " \t", "digit": "0-9",
	"lower": "a-z", "punct": "!-/:-@\\[-`{-~", "space": " \t\n\v\f\r",
	"upper": "A-Z", "xdigit": "0-9A-Fa-f",
}

// Pattern turns a POSIX glob into the syntax of path.Match and
// filepath.Glob,
// which differs in brackets: [!x] negates in POSIX (Go wants [^x]), a ]
// first in the set is a member, and [:class:] names a class. A pattern
// Go cannot read matches nothing (Match reports ErrBadPattern).
func Pattern(c string) string {
	var b strings.Builder
	for i := 0; i < len(c); i++ {
		ch := c[i]
		if ch == '\\' && i+1 < len(c) {
			b.WriteByte(ch)
			b.WriteByte(c[i+1])
			i++
			continue
		}
		if ch != '[' {
			b.WriteByte(ch)
			continue
		}
		// A bracket expression: find its end as POSIX does.
		j := i + 1
		neg := j < len(c) && (c[j] == '!' || c[j] == '^')
		if neg {
			j++
		}
		var set strings.Builder
		first := true
		closed := false
		for ; j < len(c); j++ {
			switch {
			case c[j] == ']' && !first:
				closed = true
			case c[j] == '[' && j+1 < len(c) && c[j+1] == ':':
				if end := strings.Index(c[j+2:], ":]"); end >= 0 {
					if r, ok := posixClasses[c[j+2:j+2+end]]; ok {
						set.WriteString(r)
						j += end + 3
						first = false
						continue
					}
				}
				set.WriteString(`\[`)
			case c[j] == ']' || c[j] == '-' && (first || j+1 < len(c) && c[j+1] == ']'):
				set.WriteByte('\\')
				set.WriteByte(c[j])
			case c[j] == '\\' && j+1 < len(c):
				set.WriteByte(c[j])
				set.WriteByte(c[j+1])
				j++
			default:
				set.WriteByte(c[j])
			}
			if closed {
				break
			}
			first = false
		}
		if !closed {
			b.WriteString(`\[`) // no closing ]: a literal [, as POSIX
			continue
		}
		b.WriteByte('[')
		if neg {
			b.WriteByte('^')
		}
		b.WriteString(set.String())
		b.WriteByte(']')
		i = j
	}
	return b.String()
}

// Match reports whether name matches pattern, as fnmatch(3) with
// FNM_PATHNAME and FNM_NOESCAPE, the flags systemctl and journalctl
// match unit names with: a backslash is part of the name, so
// "dev-disk-by\x2dlabel*" needs no second one.
func Match(pattern, name string) bool {
	ok, err := path.Match(Pattern(strings.ReplaceAll(pattern, `\`, `\\`)), name)
	return err == nil && ok
}

// Glob is the paths pattern matches, sorted, as glob(3) finds them: a
// backslash quotes the character after it, a name with a leading dot is
// matched only by a pattern with one, and a pattern ending in a slash
// matches directories alone, the slash kept.
func Glob(pattern string) []string {
	if pattern == "" {
		return nil
	}
	dirsOnly := strings.HasSuffix(pattern, "/")
	root, rest := "", pattern
	if pattern[0] == '/' {
		root, rest = "/", strings.TrimLeft(pattern, "/")
	}
	comps := strings.Split(strings.TrimRight(rest, "/"), "/")
	// join appends a name without cleaning: glob(3) leaves "lnk/.." as
	// it is, and through a symlink it is not where Clean would put it.
	join := func(d, n string) string {
		if d == "" || strings.HasSuffix(d, "/") {
			return d + n
		}
		return d + "/" + n
	}
	found := []string{root}
	for i, c := range comps {
		last := i == len(comps)-1
		var next []string
		for _, d := range found {
			if c == "" {
				next = append(next, d) // a doubled slash
				continue
			}
			if !strings.ContainsAny(c, "*?[") {
				p := join(d, unquote(c))
				if last {
					if _, err := os.Lstat(p); err != nil {
						continue
					}
				}
				next = append(next, p)
				continue
			}
			for _, n := range dirNames(d) {
				if MatchName(c, n) {
					next = append(next, join(d, n))
				}
			}
		}
		if !last || dirsOnly {
			// Only directories (through symlinks, as glob(3) opens them)
			// have components below them.
			kept := next[:0]
			for _, p := range next {
				if fi, err := os.Stat(cmp.Or(p, ".")); err == nil && fi.IsDir() {
					kept = append(kept, p)
				}
			}
			next = kept
		}
		if found = next; len(found) == 0 {
			return nil
		}
	}
	if dirsOnly {
		for i, p := range found {
			found[i] = join(p, "")
		}
	}
	slices.Sort(found)
	return found
}

// MatchName reports whether name, one component of a path, matches the
// component c of a pattern, as fnmatch(3) with FNM_PERIOD: a leading dot
// is matched only literally.
func MatchName(c, name string) bool {
	if strings.HasPrefix(name, ".") && !strings.HasPrefix(c, ".") && !strings.HasPrefix(c, `\.`) {
		return false
	}
	ok, err := path.Match(Pattern(c), name)
	return err == nil && ok
}

func dirNames(d string) []string {
	// O_DIRECTORY: a FIFO put there since the stat would block the open.
	f, err := os.OpenFile(cmp.Or(d, "."), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	return names
}

// unquote drops the backslashes quoting characters in a component
// without wildcards.
func unquote(c string) string {
	if !strings.Contains(c, `\`) {
		return c
	}
	var b strings.Builder
	for i := 0; i < len(c); i++ {
		if c[i] == '\\' && i+1 < len(c) {
			i++
		}
		b.WriteByte(c[i])
	}
	return b.String()
}
