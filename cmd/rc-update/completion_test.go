package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option or verb is not in
// them. Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/rc-update
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	help := helpText
	completion.Check(t, completion.Spec{
		Name:     "rc-update",
		Help:     help,
		VerbArgs: map[string]string{"add": "service", "del": "service"},
	})
}
