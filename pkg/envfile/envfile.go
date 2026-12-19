// Package envfile parses the shell-like assignment files systemd reads:
// EnvironmentFile=, environment.d, os-release, locale.conf and its own
// /run/systemd records. It is systemd's parse_env_file_internal().
package envfile

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

const blanks = " \t\n\r"

// Parse reads KEY=value assignments and returns them in order, as
// KEY=value strings; a later one of a key is meant to win. '#' and ';'
// start a comment line. A value that does not begin with a quote runs to the end of
// the line, its trailing blanks dropped; a backslash takes the next
// character as it is, and at the end of a line joins the next. In single
// quotes everything is literal. In double quotes a backslash quotes only
// ", \, ` and $ and joins lines. Quoted strings one after the other are
// joined, and newlines inside quotes are part of the value. Assignments
// to what is no variable name ([A-Za-z_][A-Za-z0-9_]*) are left out, and
// so are those that are not UTF-8.
func Parse(b []byte) []string {
	var out []string
	scan(b, false, func(_, _ int, k, v string) {
		if validName(k) && utf8.ValidString(v) {
			out = append(out, k+"="+v)
		}
	})
	return out
}

// Entry is a piece of a file: an assignment, which can be several lines,
// or with Key empty a line that is none.
type Entry struct {
	Raw        string // as written, without the newline that ends it
	Key, Value string // any key and value, also ones Parse leaves out
}

// Split reads a file as Parse does, for a program that rewrites some of its
// assignments and keeps the rest as it is: the Raw of the entries, a
// newline after each, are the file again. It differs from Parse in one
// thing, a blank and '#' after an unquoted value or the closing quote begin
// a comment, as in a shell. closed is false when the file ends within a
// quote or after a backslash, so that a line added to it would be taken for
// more of the last value.
func Split(b []byte) (entries []Entry, closed bool) {
	done := 0 // up to where b is in entries
	lines := func(end int) {
		for done < end {
			line, _, _ := bytes.Cut(b[done:end], []byte{'\n'})
			done += len(line) + 1
			entries = append(entries, Entry{Raw: string(bytes.TrimSuffix(line, []byte{'\r'}))})
		}
	}
	closed = scan(b, true, func(start, end int, k, v string) {
		for start > done && b[start-1] != '\n' && b[start-1] != '\r' {
			start-- // the blanks before the key are its line's
		}
		lines(start)
		entries = append(entries, Entry{Raw: string(b[start:end]), Key: k, Value: v})
		done = end
		if done < len(b) && b[done] == '\r' {
			done++
		}
		if done < len(b) && b[done] == '\n' {
			done++
		}
	})
	lines(len(b))
	return entries, closed
}

// scan is the parser. It calls assignment for each one, with where in b its
// key begins and where the newline after it is. tailComments is what Split
// adds. It returns false when b ends within a quote or after a backslash.
func scan(b []byte, tailComments bool, assignment func(start, end int, k, v string)) bool {
	const (
		preKey = iota
		inKey
		preValue
		inValue
		valueEscape
		sQuote
		dQuote
		dQuoteEscape
		comment
		commentEscape
		tailComment
	)
	var key, val strings.Builder
	tail := -1 // where the blanks that end an unquoted value begin
	start := 0
	assign := func(end int) {
		k, v := strings.TrimRight(key.String(), blanks), val.String()
		if tail >= 0 {
			v = v[:tail]
		}
		assignment(start, end, k, v)
	}
	newline := func(c byte) bool { return c == '\n' || c == '\r' }
	st := preKey
	for i, c := range b {
		if tailComments && c == '#' && (st == preValue || st == inValue) && (b[i-1] == ' ' || b[i-1] == '\t') {
			st = tailComment
		}
		switch st {
		case preKey:
			if c == '#' || c == ';' {
				st = comment
			} else if strings.IndexByte(blanks, c) < 0 {
				st = inKey
				start = i
				key.Reset()
				key.WriteByte(c)
			}
		case inKey:
			switch {
			case newline(c):
				st = preKey // no '=': not an assignment
			case c == '=':
				st = preValue
				val.Reset()
				tail = -1
			default:
				key.WriteByte(c)
			}
		case preValue:
			switch {
			case newline(c):
				assign(i)
				st = preKey
			case c == '\'':
				st = sQuote
			case c == '"':
				st = dQuote
			case c == '\\':
				st = valueEscape
			case strings.IndexByte(blanks, c) < 0:
				st = inValue
				val.WriteByte(c)
			}
		case inValue:
			switch {
			case newline(c):
				assign(i)
				st = preKey
				continue
			case c == '\\':
				st = valueEscape
				tail = -1
				continue
			case strings.IndexByte(blanks, c) < 0:
				tail = -1
			case tail < 0:
				tail = val.Len()
			}
			val.WriteByte(c)
		case valueEscape:
			st = inValue
			if !newline(c) {
				val.WriteByte(c)
			}
		case sQuote:
			if c == '\'' {
				st = preValue
			} else {
				val.WriteByte(c)
			}
		case dQuote:
			switch c {
			case '"':
				st = preValue
			case '\\':
				st = dQuoteEscape
			default:
				val.WriteByte(c)
			}
		case dQuoteEscape:
			st = dQuote
			if c == '\n' {
				break
			}
			if strings.IndexByte("\"\\`$", c) < 0 {
				val.WriteByte('\\')
			}
			val.WriteByte(c)
		case comment:
			if c == '\\' {
				st = commentEscape
			} else if newline(c) {
				st = preKey
			}
		case tailComment:
			if newline(c) {
				assign(i)
				st = preKey
			}
		case commentEscape:
			st = comment
			if newline(c) {
				st = preKey
			}
		}
	}
	switch st {
	case preValue, inValue, tailComment:
		assign(len(b))
	case valueEscape, sQuote, dQuote, dQuoteEscape:
		assign(len(b))
		return false
	}
	return true
}

// Map is Parse as a map, the last assignment of a key winning.
func Map(b []byte) map[string]string {
	m := map[string]string{}
	for _, kv := range Parse(b) {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func validName(s string) bool {
	if s == "" || s[0] >= '0' && s[0] <= '9' {
		return false
	}
	for _, c := range []byte(s) {
		if !(c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}
