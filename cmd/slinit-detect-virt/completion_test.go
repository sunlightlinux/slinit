package main

import (
	"bytes"
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option is not in them.
// Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-detect-virt
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	var buf bytes.Buffer
	usage(&buf)
	help := buf.String()
	spec := completion.Spec{
		Name: "slinit-detect-virt",
		Help: help,
	}
	completion.Check(t, spec)
	completion.CheckParsed(t, spec, ".")
}
