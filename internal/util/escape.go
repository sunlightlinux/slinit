package util

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// EscapeControls writes the C0 and C1 control characters but tab and
// newline, and bytes that are not UTF-8, as \xHH, so text another user
// chose (a journal message, an inhibitor's who and why) cannot act on
// the terminal it is printed to. Plain ASCII text, the common case, is
// returned as is. Moved from slinit-journalctl, which uses it for
// messages.
func EscapeControls(s string) string {
	plain := true
	for i := 0; i < len(s) && plain; i++ {
		c := s[i]
		plain = (c >= 0x20 && c < 0x7f) || c == '\t' || c == '\n'
	}
	if plain {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r < 0x20 && r != '\t' && r != '\n') || (r >= 0x7f && r <= 0x9f) ||
			(r == utf8.RuneError && size == 1) {
			for _, c := range []byte(s[i : i+size]) {
				fmt.Fprintf(&b, "\\x%02x", c)
			}
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// EscapeLine is EscapeControls for text shown on a line with other text,
// a table cell or a "Label: value": tab and newline, which would break
// the row or write one of their own, are escaped too.
func EscapeLine(s string) string {
	s = EscapeControls(s)
	if strings.ContainsAny(s, "\t\n") {
		s = strings.NewReplacer("\t", `\x09`, "\n", `\x0a`).Replace(s)
	}
	return s
}
