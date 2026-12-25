package main

import "os"

// stdout is os.Stdout for output that is the command's result, which a
// script saves: main fails when it could not be written, on a full disk.
var stdout checkedStdout

type checkedStdout struct{ err error } // the first

func (o *checkedStdout) Write(p []byte) (int, error) {
	n, err := os.Stdout.Write(p)
	if o.err == nil {
		o.err = err
	}
	return n, err
}
