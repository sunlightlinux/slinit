package main

import (
	"bytes"
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option or verb is not in
// them. Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-delta
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	var buf bytes.Buffer
	run([]string{"--help"}, &buf, &buf, false)
	help := buf.String()
	completion.Check(t, completion.Spec{
		Name: "slinit-delta",
		Help: help,
	})
}
