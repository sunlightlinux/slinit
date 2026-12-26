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
func Glob(pattern string) []string { return glob(pattern, dirNames) }

// glob is Glob with names for the listing of a directory.
func glob(pattern string, names func(dir string) []string) []string {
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
		pat := Pattern(c)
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
			for _, n := range names(d) {
				if matchName(c, pat, n) {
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
func MatchName(c, name string) bool { return matchName(c, Pattern(c), name) }

// matchName is MatchName with pat, Pattern(c), for one tried on many names.
func matchName(c, pat, name string) bool {
	if strings.HasPrefix(name, ".") && !strings.HasPrefix(c, ".") && !strings.HasPrefix(c, `\.`) {
		return false
	}
	ok, err := path.Match(pat, name)
	return err == nil && ok
}

// dirNames lists a directory; a var for the tests.
var dirNames = func(d string) []string {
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

// GlobBrace is Glob with glibc's GLOB_BRACE, as systemd reads
// ConditionPathExistsGlob= and PathExistsGlob=. A pattern of more than
// MaxBraceExpansions alternatives matches nothing.
func GlobBrace(pattern string) []string {
	pats := ExpandBraces(pattern)
	switch {
	case len(pats) == 1:
		return Glob(pats[0])
	case len(pats) > MaxBraceExpansions:
		return nil
	}
	// The alternatives mostly look in the same directories: each is listed
	// once for all of them.
	listed := map[string][]string{}
	names := func(d string) []string {
		l, ok := listed[d]
		if !ok {
			l = dirNames(d)
			listed[d] = l
		}
		return l
	}
	var out []string
	for _, p := range pats {
		out = append(out, glob(p, names)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ExpandBraces is glibc's GLOB_BRACE: a{b,c}d is abd and acd, nested
// braces expanded in turn, and any balanced pair expands, {b} to b and {}
// to nothing; an unbalanced brace is literal. A backslash quotes the next
// character. (Checked against glibc's glob(3).)
func ExpandBraces(p string) []string {
	return expandBracesN(p, 0)
}

// MaxBraceExpansions bounds a pattern's brace expansion, which grows as the
// product of its alternatives: thirty {a,b} are a billion patterns, and
// a boot must not spend itself on one. ExpandBraces stops a little past it.
const MaxBraceExpansions = 4096

func expandBracesN(p string, have int) []string {
	open := -1
	depth := 0
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '\\':
			i++
		case '{':
			if depth == 0 {
				open = i
			}
			depth++
		case '}':
			if depth == 0 {
				continue
			}
			depth--
			if depth != 0 {
				continue
			}
			var out []string
			for _, a := range splitTopCommas(p[open+1 : i]) {
				out = append(out, expandBracesN(p[:open]+a+p[i+1:], have+len(out))...)
				if have+len(out) > MaxBraceExpansions {
					return out // over the cap: the caller refuses the pattern
				}
			}
			return out
		}
	}
	return []string{p}
}

// splitTopCommas splits s on the commas outside nested braces.
func splitTopCommas(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// Base splits an absolute pattern at its first component with a wildcard,
// or its last one when it has none: the directory that component is looked
// for in, and the component as the pattern has it. A brace counts as a
// wildcard, and one that spans a slash ({a/b,c}) ends the component with
// everything after it.
func Base(pattern string) (dir, first string) {
	dir = "/"
	rest := strings.Trim(pattern, "/")
	for {
		c, after, more := strings.Cut(rest, "/")
		if strings.Contains(c, "{") {
			// Up to a slash outside the braces.
			depth, end := 0, len(rest)
			for i := 0; i < len(rest) && end == len(rest); i++ {
				switch rest[i] {
				case '\\':
					i++
				case '{':
					depth++
				case '}':
					depth--
				case '/':
					if depth <= 0 {
						end = i
					}
				}
			}
			return dir, rest[:end]
		}
		if !more || strings.ContainsAny(c, "*?[") {
			return dir, c
		}
		if c != "" {
			dir = strings.TrimSuffix(dir, "/") + "/" + unquote(c)
		}
		rest = after
	}
}

// MatchBrace is MatchName for a component as Base gives it: name matches
// one of its alternatives, or the part of it before a slash.
func MatchBrace(c, name string) bool {
	for _, p := range ExpandBraces(c) {
		p, _, _ = strings.Cut(strings.TrimLeft(p, "/"), "/")
		if MatchName(p, name) {
			return true
		}
	}
	return false
}
