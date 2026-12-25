package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/sunlightlinux/slinit/internal/util"
)

// startLogger fires up a background process that reads from the
// returned *os.File (write end of a pipe). The caller wires that
// write end into cmd.Stdout or cmd.Stderr. The logger is orphaned to
// slinit-managed reaping — it exits when the child closes the write
// end and it reads EOF.
//
// The logger's own output goes nowhere, as in OpenRC. It lives as long as
// the daemon: with the caller's stdout, a caller that reads our output,
// $(start-stop-daemon ...), waited until the daemon ended.
func startLogger(spec string) (*os.File, error) {
	parts, err := util.LoggerArgv(spec)
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	logger := exec.Command(parts[0], parts[1:]...)
	logger.Stdin = r
	if err := logger.Start(); err != nil {
		r.Close()
		w.Close()
		return nil, fmt.Errorf("start logger %q: %w", parts[0], err)
	}
	// Close our copy of the read end so the logger's EOF is delivered
	// when the child closes the write end.
	r.Close()
	// Reap so we do not leave a zombie when the write side closes.
	go func() { _ = logger.Wait() }()
	return w, nil
}
