// Reading the /run/systemd records back: the hotplug helper (uaccess.go)
// reads the seat and session records this daemon writes, as sd-login
// does, so a value is unquoted the way systemd's parse_env_file() and
// libslinit-login's parser unquote it. envFileValue (createargs.go) is
// the writer it has to agree with.
package main

import "strings"

// parseEnvFile reads KEY=value lines: '#' and ';' start a comment line;
// a value may be unquoted (trailing blanks dropped, '\' quotes the next
// byte, '\' at the end of a line joins the next), in single quotes
// (literal) or in double quotes ('\' quotes only ", \, ` and $, and a
// newline inside is part of the value). A later assignment of a key wins.
// Keys that are not valid shell variable names are skipped.
func parseEnvFile(b []byte) map[string]string {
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
	)
	const blanks = " \t\n\r"
	out := map[string]string{}
	var key, val strings.Builder
	keep := 0 // the length of val up to its last significant byte
	assign := func() {
		k := strings.TrimRight(key.String(), blanks)
		v := val.String()[:keep]
		if envNameValid(k) {
			out[k] = v
		}
	}
	st := preKey
	for _, c := range b {
		switch st {
		case preKey:
			if c == '#' || c == ';' {
				st = comment
			} else if strings.IndexByte(blanks, c) < 0 {
				st = inKey
				key.Reset()
				key.WriteByte(c)
			}
		case inKey:
			switch c {
			case '\n', '\r':
				st = preKey // no '=': not an assignment
			case '=':
				st = preValue
				val.Reset()
				keep = 0
			default:
				key.WriteByte(c)
			}
		case preValue, inValue:
			switch {
			case c == '\n' || c == '\r':
				assign()
				st = preKey
			case c == '\'':
				st = sQuote
			case c == '"':
				st = dQuote
			case c == '\\':
				st = valueEscape
			case st == preValue && strings.IndexByte(blanks, c) >= 0:
			default:
				st = inValue
				val.WriteByte(c)
				if strings.IndexByte(blanks, c) < 0 {
					keep = val.Len()
				}
			}
		case valueEscape:
			st = inValue
			if c != '\n' {
				val.WriteByte(c)
				keep = val.Len()
			}
		case sQuote:
			if c == '\'' {
				st = inValue
				keep = val.Len()
			} else {
				val.WriteByte(c)
			}
		case dQuote:
			switch c {
			case '"':
				st = inValue
				keep = val.Len()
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
			} else if c == '\n' || c == '\r' {
				st = preKey
			}
		case commentEscape:
			st = comment
		}
	}
	switch st {
	case sQuote, dQuote, dQuoteEscape:
		keep = val.Len()
		assign()
	case preValue, inValue, valueEscape:
		assign()
	}
	return out
}

// envNameValid is a shell variable name: letters, digits and '_', not
// starting with a digit.
func envNameValid(s string) bool {
	if s == "" || s[0] >= '0' && s[0] <= '9' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}
