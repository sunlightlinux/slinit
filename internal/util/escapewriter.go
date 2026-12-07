package util

import "io"

// EscapeWriter writes what it is given through EscapeControls, for a
// tool whose diagnostics quote text it did not write (a file's lines, a
// unit's values): its own line breaks and tabs stay, an escape sequence
// or a carriage return in what it quotes cannot act on the terminal.
// Each Write is escaped on its own, so a write should not end inside a
// UTF-8 sequence; one fmt.Fprintf call is one write.
type EscapeWriter struct{ W io.Writer }

func (e EscapeWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(e.W, EscapeControls(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
