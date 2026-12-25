package util

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// QuoteEnvValue is value for a KEY=VALUE line. A value with a control
// character other than tab, or with bytes that are not UTF-8, is written
// as systemctl show-environment writes one, $'...' with C escapes: its
// newline would begin a line that reads as another variable. Any other
// value is written as it is, where systemctl also quotes spaces and what
// the shell reads, but for one that begins with $' itself, which would
// read as quoted.
func QuoteEnvValue(value string) string {
	quote := strings.HasPrefix(value, "$'") || !utf8.ValidString(value)
	for i := 0; i < len(value) && !quote; i++ {
		quote = isControl(value[i]) && value[i] != '\t'
	}
	if !quote {
		return value
	}
	return "$'" + escapeShell(value) + "'"
}

// QuoteEnvName is a variable's name for such a line: escaped the same way,
// without quotes, when it has a control character. No shell has such a
// name, but the environment can.
func QuoteEnvName(name string) string {
	for i := 0; i < len(name); i++ {
		if isControl(name[i]) {
			return escapeShell(name)
		}
	}
	return name
}

func isControl(c byte) bool { return c < ' ' || c == 0x7f }

// escapeShell escapes for the inside of $'...', as systemd's
// shell_escape does with SHELL_NEED_ESCAPE_POSIX.
func escapeShell(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		c := s[i]
		switch {
		case c == '\\' || c == '\'':
			b.WriteByte('\\')
			b.WriteByte(c)
		case isControl(c):
			if j := strings.IndexByte(cEscaped, c); j >= 0 {
				b.WriteByte('\\')
				b.WriteByte(cEscapes[j])
			} else {
				fmt.Fprintf(&b, "\\%03o", c)
			}
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}
