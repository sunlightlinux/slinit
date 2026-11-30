package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Globs, for the types systemd-tmpfiles expands them on (needs_glob in
// tmpfiles.c): w e t T a A k K h H x X z Z (m, the legacy one, is not a
// type here). r and R are not among
// them here — a glob-looking path there stays a literal path, the
// deliberate difference nosystemd_checklist_test.go records (systemd's
// R! /dir/.* once removed the system) — and are warned about instead.
//
// The expansion is safe_glob's: POSIX glob(3) with GLOB_BRACE. A * or ?
// or [...] never matches a name's leading dot unless the pattern spells
// the dot (R /tmp/* leaves /tmp/.X11-unix alone), "." and ".." are never
// returned, and a match is only something that exists (lstat: a
// dangling symlink counts). Like systemd, a path is a glob only when it
// holds *, ? or [; braces alone are literal.

// globTypes are the types whose path is expanded.
var globTypes = map[string]bool{
	"w": true, "e": true, "t": true, "T": true, "a": true, "A": true,
	"k": true, "K": true, "h": true, "H": true, "x": true, "X": true,
	"z": true, "Z": true,
}

// isGlob is systemd's string_is_glob.
func isGlob(p string) bool { return strings.ContainsAny(p, "*?[") }

// expandGlob returns the existing paths p matches, sorted, or none.
func expandGlob(p string) []string {
	seen := map[string]bool{}
	var out []string
	pats := expandBraces(p)
	if len(pats) > maxBraceExpansions {
		fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s: braces expand to more than %d patterns; using none\n", p, maxBraceExpansions)
		return nil
	}
	for _, pat := range pats {
		for _, m := range globPOSIX(pat) {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	sort.Strings(out)
	return out
}

// expandBraces is glibc's GLOB_BRACE: a{b,c}d is abd and acd, nested
// braces expanded in turn, and any balanced pair expands, {b} to b and {}
// to nothing; an unbalanced brace is literal. A backslash quotes the next
// character. (Checked against glibc's glob(3).)
func expandBraces(p string) []string {
	return expandBracesN(p, 0)
}

// maxBraceExpansions bounds a line's brace expansion, which grows as the
// product of its alternatives: thirty {a,b} are a billion patterns, and
// a boot must not spend itself on one line.
const maxBraceExpansions = 4096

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
				if have+len(out) > maxBraceExpansions {
					return out // over the cap: the caller refuses the line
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

// globPOSIX expands one brace-free absolute pattern component by
// component.
func globPOSIX(pat string) []string {
	if !filepath.IsAbs(pat) {
		return nil
	}
	// A trailing slash matches directories only, as glob(3)'s does. A
	// tmpfiles line never brings one: apply strips it first, as
	// systemd-tmpfiles' path_simplify does.
	dirsOnly := len(pat) > 1 && strings.HasSuffix(pat, "/")
	comps := strings.Split(strings.Trim(pat, "/"), "/")
	dirs := []string{"/"}
	// join appends a name without cleaning: glob(3) leaves "lnk/.." as
	// it is, and through a symlink it is not where Clean would put it.
	join := func(d, n string) string {
		if d == "/" {
			return "/" + n
		}
		return d + "/" + n
	}
	for i, c := range comps {
		last := i == len(comps)-1
		var next []string
		for _, d := range dirs {
			if !isGlob(c) {
				p := join(d, unquoteGlob(c))
				if last {
					if _, err := os.Lstat(p); err == nil {
						next = append(next, p)
					}
				} else {
					next = append(next, p)
				}
				continue
			}
			names, err := readDirNames(d)
			if err != nil {
				continue
			}
			for _, n := range names {
				if n == "." || n == ".." {
					continue
				}
				if n[0] == '.' && !strings.HasPrefix(c, ".") && !strings.HasPrefix(c, `\.`) {
					continue // POSIX: a leading dot is matched only literally
				}
				if ok, err := filepath.Match(goPattern(c), n); err == nil && ok {
					next = append(next, join(d, n))
				}
			}
		}
		if !last || dirsOnly {
			// Only directories (through symlinks, as glob(3) opens them)
			// have components below them.
			kept := next[:0]
			for _, p := range next {
				if fi, err := os.Stat(p); err == nil && fi.IsDir() {
					kept = append(kept, p)
				}
			}
			next = kept
		}
		dirs = next
		if len(dirs) == 0 {
			return nil
		}
	}
	return dirs
}

func readDirNames(d string) ([]string, error) {
	f, err := os.Open(d)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// unquoteGlob drops the backslashes quoting characters in a literal
// component, as glob(3) does.
func unquoteGlob(c string) string {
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

// posixClasses are the bracket classes, as ASCII ranges (the C locale's).
var posixClasses = map[string]string{
	"alnum": "0-9A-Za-z", "alpha": "A-Za-z", "blank": " \t", "digit": "0-9",
	"lower": "a-z", "punct": "!-/:-@\\[-`{-~", "space": " \t\n\v\f\r",
	"upper": "A-Z", "xdigit": "0-9A-Fa-f",
}

// goPattern turns a POSIX glob component into filepath.Match's syntax,
// which differs in brackets: [!x] negates in POSIX (Go wants [^x]), a ]
// first in the set is a member, and [:class:] names a class. A pattern
// Go cannot read matches nothing (Match reports ErrBadPattern).
func goPattern(c string) string {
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

// globMatches reports whether path matches the brace-free absolute
// pattern pat component by component, as fnmatch(3) with FNM_PATHNAME
// and FNM_PERIOD, which systemd-tmpfiles' find_glob uses: a wildcard
// matches within one component, and a leading dot only literally.
func globMatches(pat, path string) bool {
	pc := strings.Split(strings.Trim(pat, "/"), "/")
	nc := strings.Split(strings.Trim(path, "/"), "/")
	if len(pc) != len(nc) {
		return false
	}
	for i, c := range pc {
		n := nc[i]
		if !isGlob(c) {
			if unquoteGlob(c) != n {
				return false
			}
			continue
		}
		if n == "" || n[0] == '.' && !strings.HasPrefix(c, ".") && !strings.HasPrefix(c, `\.`) {
			return false
		}
		if ok, err := filepath.Match(goPattern(c), n); err != nil || !ok {
			return false
		}
	}
	return true
}
