package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/posixglob"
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
		if !filepath.IsAbs(pat) {
			continue
		}
		for _, m := range posixglob.Glob(pat) {
			if len(m) > 1 {
				m = strings.TrimSuffix(m, "/")
			}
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
		if n == "" || !posixglob.MatchName(c, n) {
			return false
		}
	}
	return true
}
