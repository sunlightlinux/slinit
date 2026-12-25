package main

import (
	"os"
	"os/exec"

	"github.com/sunlightlinux/slinit/internal/util"
)

// startLogger runs cmd as a subprocess with its stdin bound to the
// returned write end, as slinit-start-stop-daemon's stdio_logger.go does,
// and reaps it in the background.
func startLogger(command string) (*os.File, error) {
	fields, err := util.LoggerArgv(command)
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	c := exec.Command(fields[0], fields[1:]...)
	c.Stdin = r
	// Logger inherits our stderr so operators see its diagnostics.
	c.Stdout = os.Stderr
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	go func() {
		_ = c.Wait()
		r.Close()
	}()
	return w, nil
}
