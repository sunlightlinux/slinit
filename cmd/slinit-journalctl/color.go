package main

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// Colours of the messages in the short, with-unit and cat formats, as
// journalctl has them: red for an error or worse, yellow for a warning,
// bold for a notice, grey for debug, and what --grep found lit. Only on a
// terminal: a script that reads the output, or a pipe into grep, sees
// exactly the bytes it always has.

const (
	colorErr     = "\x1b[1;31m"
	colorWarning = "\x1b[1;33m"
	colorBold    = "\x1b[1m"
	colorDebug   = "\x1b[90m"
	colorReset   = "\x1b[0m"
)

// colorWanted reports whether the environment lets a terminal be written
// to in colour: not with NO_COLOR (https://no-color.org), nor with a TERM
// that is dumb or not set, as on a console nobody set up.
func colorWanted(lookup func(string) (string, bool)) bool {
	if _, ok := lookup("NO_COLOR"); ok {
		return false
	}
	term, _ := lookup("TERM")
	return term != "" && term != "dumb"
}

func stdoutColor() bool {
	if !colorWanted(os.LookupEnv) {
		return false
	}
	_, err := unix.IoctlGetTermios(int(os.Stdout.Fd()), unix.TCGETS)
	return err == nil
}

// msgColors is the colour of a message of priority p, "" for none, and the
// one of what --grep found in it.
func msgColors(p journal.Priority) (on, found string) {
	switch {
	case p <= journal.PriorityError:
		return colorErr, colorBold
	case p == journal.PriorityWarning:
		return colorWarning, colorBold
	case p == journal.PriorityNotice:
		return colorBold, colorErr
	case p == journal.PriorityDebug:
		return colorDebug, colorErr
	}
	return "", colorErr
}

// paintMsg colours msg, as displayMsg made it for a prefix indent columns
// wide, one line at a time, so that no colour runs into the next prefix.
func (ro renderOpts) paintMsg(p journal.Priority, msg string, indent int) string {
	if !ro.color {
		return msg
	}
	on, found := msgColors(p)
	paint := func(b *strings.Builder, color, s string) {
		if s == "" || color == "" {
			b.WriteString(s)
			return
		}
		b.WriteString(color + s + colorReset)
	}
	var b strings.Builder
	re := ro.grepRE
	for i, line := range strings.Split(msg, "\n") {
		if i > 0 {
			b.WriteByte('\n')
			n := min(indent, len(line))
			b.WriteString(line[:n])
			line = line[n:]
		}
		if re != nil {
			if at := re.FindStringIndex(line); at != nil && at[1] > at[0] {
				paint(&b, on, line[:at[0]])
				paint(&b, found, line[at[0]:at[1]])
				line, re = line[at[1]:], nil // the first one only
			}
		}
		paint(&b, on, line)
	}
	return b.String()
}
