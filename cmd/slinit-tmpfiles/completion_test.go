package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's flag registrations by
// internal/completion; this fails when a new option is not in them.
// Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-tmpfiles
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	completion.Check(t, completion.Spec{
		Name:   "slinit-tmpfiles",
		Source: ".",
		OptArgs: map[string]string{
			"--replace": "file",
		},
	})
}
