package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option or verb is not in
// them. Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-monitor
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	help := completion.CaptureStdout(printUsage)
	completion.Check(t, completion.Spec{
		Name:    "slinit-monitor",
		Help:    help,
		OptArgs: map[string]string{"--socket-path": "file"},
	})
}
