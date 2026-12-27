package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option is not in them.
// Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-notify
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	var buf bytes.Buffer
	usage(&buf)
	help := buf.String()
	spec := completion.Spec{
		Name: "slinit-notify",
		Help: help,
	}
	completion.Check(t, spec)
	// The parser's own table: each option of it must be in the help.
	files, err := completion.Generate(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range notifyOptions {
		if !strings.Contains(files["bash"], "'--"+o.Long) {
			t.Errorf("--%s is taken and not in the completion: list it in the help", o.Long)
		}
	}
}
