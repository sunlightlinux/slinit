package main

import (
	"slices"
	"strings"
	"unicode"
)

// listFilter is what --list keeps, as systemd-inhibit's print_inhibitors
// filters: only the options given on the command line filter (the
// defaults the lock-taking form fills in do not).
type listFilter struct {
	what          []string // every word must be in the lock's what
	who, why      string
	mode          string
	byWho, byWhy  bool
	byWhat, byMod bool
}

// keep reports whether the lock passes: --what by colon-separated word
// (string_contains_word), --who and --mode exactly, --why as a shell
// pattern ignoring case (fnmatch with FNM_CASEFOLD).
func (f listFilter) keep(in inhibitor) bool {
	if f.byWhat {
		words := strings.Split(in.What, ":")
		for _, op := range f.what {
			if !slices.Contains(words, op) {
				return false
			}
		}
	}
	if f.byWho && in.Who != f.who {
		return false
	}
	if f.byWhy && !fnmatchFold(f.why, in.Why) {
		return false
	}
	if f.byMod && in.Mode != f.mode {
		return false
	}
	return true
}

// filterAndSort is the list --list prints: filtered, and sorted by uid,
// who, what and why, bytewise, the original order breaking ties
// (systemd's table_set_sort(table, 1, 0, 5, 6)).
func filterAndSort(ins []inhibitor, f listFilter) []inhibitor {
	out := make([]inhibitor, 0, len(ins))
	for _, in := range ins {
		if f.keep(in) {
			out = append(out, in)
		}
	}
	slices.SortStableFunc(out, func(a, b inhibitor) int {
		switch {
		case a.UID != b.UID:
			if a.UID < b.UID {
				return -1
			}
			return 1
		case a.Who != b.Who:
			return strings.Compare(a.Who, b.Who)
		case a.What != b.What:
			return strings.Compare(a.What, b.What)
		}
		return strings.Compare(a.Why, b.Why)
	})
	return out
}

// splitWords is strv_split(s, ":"): the words, empty ones dropped.
func splitWords(s string) []string {
	var w []string
	for _, x := range strings.Split(s, ":") {
		if x != "" {
			w = append(w, x)
		}
	}
	return w
}

// fnmatchFold is fnmatch(pattern, s, FNM_CASEFOLD): '*' and '?' match
// any character, '/' and a leading '.' included (no FNM_PATHNAME or
// FNM_PERIOD); [...] with '!' or '^' negation, ranges and the POSIX
// classes; a backslash quotes the next character; a '[' with no closing
// ']' is a plain '['. Case is folded with Unicode's simple folding.
func fnmatchFold(pattern, s string) bool {
	return matchRunes([]rune(pattern), []rune(s))
}

func matchRunes(p, s []rune) bool {
	// Backtracking over the last '*' only: linear enough for a lock's
	// reason and a pattern from the command line.
	pi, si := 0, 0
	starP, starS := -1, 0
	for si < len(s) {
		if pi < len(p) {
			switch p[pi] {
			case '*':
				starP, starS = pi, si
				pi++
				continue
			case '?':
				pi++
				si++
				continue
			case '[':
				if ok, n, valid := matchBracket(p[pi:], s[si]); valid {
					if ok {
						pi += n
						si++
						continue
					}
				} else if foldEq('[', s[si]) {
					pi++
					si++
					continue
				}
			case '\\':
				if pi+1 < len(p) {
					if foldEq(p[pi+1], s[si]) {
						pi += 2
						si++
						continue
					}
					break
				}
				if foldEq('\\', s[si]) {
					pi++
					si++
					continue
				}
			default:
				if foldEq(p[pi], s[si]) {
					pi++
					si++
					continue
				}
			}
		}
		if starP < 0 {
			return false
		}
		starS++
		pi, si = starP+1, starS
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func foldEq(a, b rune) bool {
	return a == b || unicode.ToLower(a) == unicode.ToLower(b) || unicode.ToUpper(a) == unicode.ToUpper(b)
}

// matchBracket matches c against the bracket expression p starts with.
// n is its length; valid is false when there is no closing ']'.
func matchBracket(p []rune, c rune) (ok bool, n int, valid bool) {
	i := 1
	neg := false
	if i < len(p) && (p[i] == '!' || p[i] == '^') {
		neg = true
		i++
	}
	lc, uc := unicode.ToLower(c), unicode.ToUpper(c)
	matched := false
	first := true
	for i < len(p) {
		if p[i] == ']' && !first {
			if neg {
				matched = !matched
			}
			return matched, i + 1, true
		}
		first = false
		if p[i] == '[' && i+1 < len(p) && p[i+1] == ':' {
			end := -1
			for j := i + 2; j+1 < len(p); j++ {
				if p[j] == ':' && p[j+1] == ']' {
					end = j
					break
				}
			}
			if end >= 0 {
				if inClass(string(p[i+2:end]), c) {
					matched = true
				}
				i = end + 2
				continue
			}
		}
		lo := p[i]
		if lo == '\\' && i+1 < len(p) {
			i++
			lo = p[i]
		}
		i++
		hi := lo
		if i+1 < len(p) && p[i] == '-' && p[i+1] != ']' {
			hi = p[i+1]
			if hi == '\\' && i+2 < len(p) {
				hi = p[i+2]
				i++
			}
			i += 2
		}
		for _, x := range []rune{c, lc, uc} {
			if lo <= x && x <= hi {
				matched = true
			}
		}
	}
	return false, 0, false
}

func inClass(name string, c rune) bool {
	switch name {
	case "alpha":
		return unicode.IsLetter(c)
	case "digit":
		return c >= '0' && c <= '9'
	case "alnum":
		return unicode.IsLetter(c) || unicode.IsDigit(c)
	case "upper", "lower":
		return unicode.IsLetter(c) // case is folded
	case "space":
		return unicode.IsSpace(c)
	case "blank":
		return c == ' ' || c == '\t'
	case "punct":
		return unicode.IsPunct(c) || unicode.IsSymbol(c)
	case "xdigit":
		return strings.ContainsRune("0123456789abcdefABCDEF", c)
	case "print":
		return unicode.IsPrint(c)
	case "graph":
		return unicode.IsGraphic(c) && !unicode.IsSpace(c)
	case "cntrl":
		return unicode.IsControl(c)
	}
	return false
}
