// Package posixglob matches shell patterns as glob(3) and fnmatch(3) read
// them, which is what systemd's files and tools take. Go's path.Match
// and filepath.Glob differ in brackets: for them [!a] is "! or a", the
// opposite of what is meant.
package posixglob

import (
	"path"
	"path/filepath"
	"strings"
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

// Glob is filepath.Glob for a POSIX pattern; a backslash quotes the
// character after it.
func Glob(pattern string) []string {
	m, _ := filepath.Glob(Pattern(pattern)) // Pattern writes no bad pattern but [b-a], which matches nothing
	return m
}
