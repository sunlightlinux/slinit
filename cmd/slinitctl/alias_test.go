package main

import (
	"strings"
	"testing"
)

// systemctl verbs with an exact slinitctl equivalent are rewritten to it,
// and every target is a known command.
func TestSystemctlAlias(t *testing.T) {
	for in, want := range map[string]string{
		"daemon-reload":    "reload-all",
		"show-environment": "getallenv-global",
		"hibernate":        "suspend disk",
		"hybrid-sleep":     "suspend hybrid",
		"force-reload":     "try-reload-or-restart sshd",
		"restart":          "restart sshd",
	} {
		var args []string
		if in == "force-reload" || in == "restart" {
			args = []string{"sshd"}
		}
		cmd, rest := systemctlAlias(in, args)
		if got := strings.TrimSpace(cmd + " " + strings.Join(rest, " ")); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
		if _, ok := commands[cmd]; !ok {
			t.Errorf("%s maps to %q, not a command", in, cmd)
		}
	}
	for _, c := range []string{"reload-or-restart", "try-reload-or-restart", "set-environment", "unset-environment"} {
		if _, ok := commands[c]; !ok {
			t.Errorf("%s is not a command", c)
		}
	}
	if msg := arityError("set-environment", nil); msg == "" {
		t.Error("set-environment without arguments accepted")
	}
}
