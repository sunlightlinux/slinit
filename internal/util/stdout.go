package util

import (
	"fmt"
	"os"
)

// Stdout is os.Stdout for output that is a command's result, which a
// script saves: it keeps the first error of a write, and Exit fails the
// command for it (a full disk). A closed pipe ends the program with
// SIGPIPE at the write itself, as before.
type Stdout struct{ Err error }

func (o *Stdout) Write(p []byte) (int, error) {
	n, err := os.Stdout.Write(p)
	if o.Err == nil {
		o.Err = err
	}
	return n, err
}

// Fd is os.Stdout's, to ask whether it is a terminal.
func (o *Stdout) Fd() uintptr { return os.Stdout.Fd() }

// Exit ends the program prog with the status rc, or with 1 and the
// reason when rc is 0 and output was lost.
func (o *Stdout) Exit(prog string, rc int) {
	if rc == 0 && o.Err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, o.Err)
		rc = 1
	}
	os.Exit(rc)
}
