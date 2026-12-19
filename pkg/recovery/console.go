package recovery

import (
	"io"
	"os"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// menuConsole is what a menu writes to: the console through a descriptor
// of its own that cannot hold its writer up (logging.Console). Written to
// with the blocking one the keys are read from, a console that had stopped
// (Ctrl-S, Scroll Lock, XOFF on a serial line) kept PID 1 in the middle of
// the menu, and the automatic reboot after the timeout never came.
type menuConsole struct {
	*logging.Console
	tty *os.File // the same console, for its size and kind
}

// openMenuConsole opens path for the output of a menu that reads its keys
// from tty. close must be called when the menu is gone.
func openMenuConsole(tty *os.File, path string) (w io.Writer, close func()) {
	c, err := logging.OpenConsole(path)
	if err != nil {
		return tty, func() {}
	}
	return menuConsole{c, tty}, func() { c.Close() }
}

// consoleFile is the terminal behind w, nil when there is none.
func consoleFile(w io.Writer) *os.File {
	switch w := w.(type) {
	case *os.File:
		return w
	case menuConsole:
		return w.tty
	}
	return nil
}
