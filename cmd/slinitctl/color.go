package main

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Colour in the state column of list and status, as systemctl colours
// its output: green for started, yellow while starting or stopping; the
// names list --failed prints are red. Only on a terminal, and never when NO_COLOR is set
// (https://no-color.org) or TERM is dumb: a script reading the output,
// or a pipe into grep, sees exactly the bytes it always has.

var useColor = func() bool {
	if _, ok := os.LookupEnv("NO_COLOR"); ok || os.Getenv("TERM") == "dumb" {
		return false
	}
	_, err := unix.IoctlGetTermios(int(os.Stdout.Fd()), unix.TCGETS)
	return err == nil
}()

const (
	colorGreen  = "\x1b[32m"
	colorYellow = "\x1b[33m"
	colorRed    = "\x1b[31m"
	colorReset  = "\x1b[0m"
)

// paint wraps s in the colour when colour is on.
func paint(color, s string) string {
	if !useColor || color == "" {
		return s
	}
	return color + s + colorReset
}

// stateColor is the colour of a state.
func stateColor(st service.ServiceState) string {
	switch st {
	case service.StateStarted:
		return colorGreen
	case service.StateStarting, service.StateStopping:
		return colorYellow
	}
	return ""
}
