package main

import (
	"bytes"
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// The completions in completions/ are made from this tool's help by
// internal/completion; this fails when a new option or verb is not in
// them. Regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/slinit-loginctl
// -run TestShippedCompletionsAreCurrent.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	var help bytes.Buffer
	printHelp(&help)
	completion.Check(t, completion.Spec{
		Name:    "slinit-loginctl",
		Aliases: []string{"loginctl"}, // doc/man/slinit-loginctl.1.md: usually installed as loginctl
		Help:    help.String(),
		VerbArgs: map[string]string{
			"session-status": "session", "show-session": "session", "activate": "session",
			"lock-session": "session", "unlock-session": "session",
			"terminate-session": "session", "kill-session": "session",
			"user-status": "user", "show-user": "user", "enable-linger": "user",
			"disable-linger": "user", "terminate-user": "user", "kill-user": "user",
			"seat-status": "seat", "show-seat": "seat", "terminate-seat": "seat",
		},
	})
}
