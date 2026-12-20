package util

import (
	"fmt"
	"strings"
)

const (
	cEscaped = "\a\b\f\n\r\t\v\\\"'"
	cEscapes = `abfnrtv\"'`
)

// CEscape is systemd's cescape(): C escapes for control characters,
// quotes and the backslash, and octal for the rest outside printable
// ASCII. The result has no newline and no NUL.
func CEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if j := strings.IndexByte(cEscaped, c); j >= 0 {
			b.WriteByte('\\')
			b.WriteByte(cEscapes[j])
		} else if c < ' ' || c >= 127 {
			fmt.Fprintf(&b, "\\%03o", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// CUnescape undoes CEscape; false for what CEscape does not write.
func CUnescape(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		rest := s[i+1:]
		if rest == "" {
			return "", false
		}
		if j := strings.IndexByte(cEscapes, rest[0]); j >= 0 {
			b.WriteByte(cEscaped[j])
			i++
			continue
		}
		if len(rest) < 3 || rest[0] > '3' {
			return "", false
		}
		n := 0
		for _, c := range []byte(rest[:3]) {
			if c < '0' || c > '7' {
				return "", false
			}
			n = n<<3 | int(c-'0')
		}
		b.WriteByte(byte(n))
		i += 3
	}
	out := b.String()
	return out, CEscape(out) == s
}
