package main

import (
	"io"
	"os"
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option is not in them.
// Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-shutdown
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	// The help goes to stderr, and shutdown's own options are in the
	// part it prints under that name.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	printUsage("slinit-shutdown")
	os.Stderr = old
	w.Close()
	help := string(<-done)
	spec := completion.Spec{
		Name: "slinit-shutdown",
		Help: help,
	}
	completion.Check(t, spec)
	// -c, -H and -P are taken under the name shutdown only.
	completion.CheckParsed(t, spec, ".", "-c", "-H", "-P")
}
