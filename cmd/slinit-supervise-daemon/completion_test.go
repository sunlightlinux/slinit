package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option is not in them.
// Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-supervise-daemon
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	help := completion.CaptureStdout(printUsage)
	spec := completion.Spec{
		Name: "slinit-supervise-daemon",
		Help: help,
		OptArgs: map[string]string{
			"--exec":    "file",
			"--pidfile": "file",
			"--chdir":   "file",
			"--chroot":  "file",
			"--stdin":   "file",
			"--stdout":  "file",
			"--stderr":  "file",
		},
	}
	completion.Check(t, spec)
	completion.CheckParsed(t, spec, ".")
}
