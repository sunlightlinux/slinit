package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// completions/ is what `slinitctl completion SHELL` prints: regenerate
// with `for s in bash zsh fish; do go run ./cmd/slinitctl completion $s >
// completions/slinitctl.$s; done` after changing a command or a template.
func TestShippedCompletionsAreCurrent(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		want, err := os.ReadFile("../../completions/slinitctl." + sh)
		if err != nil {
			t.Fatal(err)
		}
		if got := completionScript(sh); got != string(want) {
			t.Errorf("completions/slinitctl.%s is stale; regenerate it with slinitctl completion %s", sh, sh)
		}
	}
}

// Every command completes, with today's (log-level, list-sockets,
// revert, run, edit) among them, and no placeholder is left.
func TestCompletionNamesEveryCommand(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		s := completionScript(sh)
		if s == "" || strings.Contains(s, "@@") {
			t.Fatalf("%s: empty or unexpanded", sh)
		}
		for c := range commands {
			if !strings.Contains(s, c) {
				t.Errorf("%s does not name %s", sh, c)
			}
		}
	}
	svc := serviceArgCommands()
	for _, c := range []string{"start", "stop", "edit", "revert", "freeze", "status"} {
		if !slices.Contains(svc, c) {
			t.Errorf("%s does not complete a service", c)
		}
	}
	for _, c := range []string{"setenv", "signal", "add-dep", "log-level", "list"} {
		if slices.Contains(svc, c) {
			t.Errorf("%s completes only services", c)
		}
	}
}

// The alias list matches systemctlAlias.
func TestAliasNamesComplete(t *testing.T) {
	for _, a := range systemctlAliasNames {
		if got, _ := systemctlAlias(a, nil); got == a {
			t.Errorf("%s is not an alias any more", a)
		}
	}
}
