package posixglob

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// Set is patterns to try on many names, read once. A name is matched
// against all of them in one pass: the time is the name's length times
// the patterns' (in machine words of 64 characters), whatever is in them.
type Set struct {
	words int
	// A state is "the first n elements of a pattern have matched", one bit
	// each, the patterns one after the other.
	start, stay, accept []uint64
	// from splits the characters into ranges no pattern tells apart; the
	// i-th has the states its characters lead to in step[i*words:].
	from  []rune
	step  []uint64
	ascii [utf8.RuneSelf]uint16
}

// element is one character of a pattern: a member of ranges, or not one.
type element struct {
	ranges [][2]rune
	not    bool
	star   bool // a * before it
}

func (e *element) has(r rune) bool {
	in := slices.ContainsFunc(e.ranges, func(x [2]rune) bool { return x[0] <= r && r <= x[1] })
	return in != e.not
}

// NewSet reads patterns as fnmatch(3) does with FNM_NOESCAPE alone: unlike
// in Match, a wildcard takes a slash.
func NewSet(patterns []string) *Set {
	s := &Set{from: []rune{0}}
	var steps [][]element
	states := 0
	for _, p := range patterns {
		if els, ok := elements(Pattern(strings.ReplaceAll(p, `\`, `\\`))); ok {
			steps = append(steps, els)
			states += len(els) // the last is the pattern's end
			for _, e := range els {
				for _, r := range e.ranges {
					s.from = append(s.from, r[0], r[1]+1)
				}
			}
		}
	}
	slices.Sort(s.from)
	s.from = slices.Compact(s.from)
	s.words = (states + 63) / 64
	s.start, s.stay, s.accept = make([]uint64, s.words), make([]uint64, s.words), make([]uint64, s.words)
	s.step = make([]uint64, len(s.from)*s.words)
	set := func(w []uint64, bit int) { w[bit/64] |= 1 << (bit % 64) }
	bit := 0
	for _, els := range steps {
		set(s.start, bit)
		for i := range els {
			if els[i].star {
				set(s.stay, bit)
			}
			if i == len(els)-1 {
				set(s.accept, bit)
			} else {
				for c, r := range s.from {
					if els[i].has(r) {
						set(s.step[c*s.words:], bit+1)
					}
				}
			}
			bit++
		}
	}
	for r := range s.ascii {
		s.ascii[r] = uint16(s.class(rune(r)))
	}
	return s
}

func (s *Set) class(r rune) int {
	i, found := slices.BinarySearch(s.from, r)
	if !found {
		i--
	}
	return i
}

// elements reads a pattern in path.Match's syntax. The element after the
// last stands for the end; false when Go cannot read the pattern.
func elements(p string) (els []element, ok bool) {
	var e element
	char := func() (rune, bool) { // in a set
		if p == "" || p[0] == '-' || p[0] == ']' {
			return 0, false
		}
		if p[0] == '\\' {
			p = p[1:]
		}
		r, n := utf8.DecodeRuneInString(p)
		p = p[n:]
		return r, n > 0 && !(r == utf8.RuneError && n == 1)
	}
	for p != "" {
		switch p[0] {
		case '*':
			e.star = true
			p = p[1:]
			continue
		case '?':
			e.not = true
			p = p[1:]
		case '[':
			p = p[1:]
			if strings.HasPrefix(p, "^") {
				e.not = true
				p = p[1:]
			}
			for n := 0; n == 0 || !strings.HasPrefix(p, "]"); n++ {
				lo, ok := char()
				hi := lo
				if ok && strings.HasPrefix(p, "-") {
					p = p[1:]
					hi, ok = char()
				}
				if !ok {
					return nil, false
				}
				if lo <= hi {
					e.ranges = append(e.ranges, [2]rune{lo, hi})
				}
			}
			p = p[1:]
		default:
			if p[0] == '\\' {
				if p = p[1:]; p == "" {
					return nil, false
				}
			}
			r, n := utf8.DecodeRuneInString(p)
			p = p[n:]
			e.ranges = [][2]rune{{r, r}}
		}
		els = append(els, e)
		e = element{}
	}
	return append(els, e), true
}

// Match reports whether name matches one of the patterns.
func (s *Set) Match(name string) bool {
	if s.words == 0 {
		return false
	}
	at := slices.Clone(s.start)
	for _, r := range name {
		c := 0
		if r < utf8.RuneSelf {
			c = int(s.ascii[r])
		} else {
			c = s.class(r)
		}
		step := s.step[c*s.words:][:s.words]
		var carry, any uint64
		for i, w := range at {
			next := (w<<1|carry)&step[i] | w&s.stay[i]
			carry = w >> 63
			at[i] = next
			any |= next
		}
		if any == 0 {
			return false
		}
	}
	for i, w := range at {
		if w&s.accept[i] != 0 {
			return true
		}
	}
	return false
}
