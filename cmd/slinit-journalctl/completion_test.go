package main

import (
	"bytes"
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option or verb is not in
// them. Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-journalctl
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	var buf bytes.Buffer
	printHelp(&buf)
	help := buf.String()
	completion.Check(t, completion.Spec{
		Name:    "slinit-journalctl",
		Aliases: []string{"journalctl"}, // doc/tools.md: packages install it as journalctl too
		Help:    help,
		OptArgs: map[string]string{"--unit": "service"},
	})
}
