// Package sdwords splits a string into words as systemd does. It is for
// tests: the parsers of files that systemd's tools read too are compared
// with it.
package sdwords

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// Whitespace is systemd's WHITESPACE.
const Whitespace = " \t\n\r"

// ErrSyntax is systemd's -EINVAL.
var ErrSyntax = errors.New("invalid quoting or escape")

// Split is extract_many_words: up to n words of s, and what is left of it
// after the separators that follow them. With EXTRACT_UNQUOTE always;
// unescape is EXTRACT_CUNESCAPE. With n < 0 it takes all the words.
func Split(s, separators string, unescape bool, n int) (words []string, rest string, err error) {
	for n < 0 || len(words) < n {
		w, left, ok, err := first(s, separators, unescape)
		if err != nil {
			return nil, "", err
		}
		if !ok {
			return words, "", nil
		}
		words, s = append(words, w), left
	}
	return words, s, nil
}

// first is extract_first_word. A NUL ends a C string.
func first(s, separators string, unescape bool) (word, rest string, ok bool, err error) {
	s, _, _ = strings.Cut(s, "\x00")
	s = strings.TrimLeft(s, separators)
	if s == "" {
		return "", "", false, nil
	}
	var b []byte
	var quote byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
			if i == len(s) {
				return "", "", false, ErrSyntax
			}
			if !unescape {
				b = append(b, s[i])
				continue
			}
			v, size := unescapeOne(s[i:])
			if size == 0 {
				return "", "", false, ErrSyntax
			}
			b = append(b, v...)
			i += size - 1
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				b = append(b, c)
			}
		case c == '\'' || c == '"':
			quote = c
		case strings.IndexByte(separators, c) >= 0:
			return string(b), strings.TrimLeft(s[i:], separators), true, nil
		default:
			b = append(b, c)
		}
	}
	if quote != 0 {
		return "", "", false, ErrSyntax
	}
	return string(b), "", true, nil
}

// unescapeOne is cunescape_one without accept_nul: what the escape at the
// start of s, after its backslash, stands for, and its length; 0 for none.
func unescapeOne(s string) ([]byte, int) {
	if i := strings.IndexByte(`abfnrtv\"'s`, s[0]); i >= 0 {
		return []byte{"\a\b\f\n\r\t\v\\\"' "[i]}, 1
	}
	number := func(from, digits, base int) (v uint64, ok bool) {
		if len(s) < from+digits {
			return 0, false
		}
		for _, c := range []byte(s[from : from+digits]) {
			d := strings.IndexByte("0123456789abcdef", c|0x20)
			if c < '0' || d < 0 || d >= base {
				return 0, false
			}
			v = v*uint64(base) + uint64(d)
		}
		return v, v != 0
	}
	switch {
	case s[0] == 'x':
		if v, ok := number(1, 2, 16); ok {
			return []byte{byte(v)}, 3
		}
	case s[0] >= '0' && s[0] <= '7':
		if v, ok := number(0, 3, 8); ok && v <= 255 {
			return []byte{byte(v)}, 3
		}
	case s[0] == 'u' || s[0] == 'U':
		digits := 4
		if s[0] == 'U' {
			digits = 8
		}
		v, ok := number(1, digits, 16)
		if s[0] == 'U' && (v >= 0xFDD0 && v <= 0xFDEF || v&0xFFFE == 0xFFFE) {
			return nil, 0 // unichar_is_valid, which \u is not asked for
		}
		if ok && v <= utf8.MaxRune && utf8.ValidRune(rune(v)) {
			return utf8.AppendRune(nil, rune(v)), 1 + digits
		}
	}
	return nil, 0
}
