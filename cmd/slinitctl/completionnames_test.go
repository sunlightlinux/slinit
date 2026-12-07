package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/completion"
)

// A service name slinitctl list prints is offered as it is and never
// run: the bash script passed the list through compgen -W, which
// expands each word, so a service named $(cmd) ran cmd as whoever
// pressed Tab (root, completing against a user's own instance), and the
// name went onto the line unquoted. It is inserted shell-quoted now. The
// socket path given with --socket-path reaches slinitctl as one word.
func TestBashOffersServiceNamesAsTheyAre(t *testing.T) {
	for _, c := range []struct {
		words, want, args []string
	}{
		{[]string{"start", ""}, completion.Hostile, []string{"list"}},
		{[]string{"--from", ""}, completion.Hostile, []string{"list"}},
		{[]string{"signal", "HUP", ""}, completion.Hostile, []string{"list"}},
		{[]string{"add-dep", "a", "regular", "$("}, []string{"$(touch${IFS}PWNED1)", "$(touch PWNED3)"}, []string{"list"}},
		{[]string{"--socket-path", "a b", "stop", "*"}, []string{"*"}, []string{"--socket-path", "a b", "list"}},
		{[]string{"--user", "restart", "a"}, []string{"a b"}, []string{"--user", "list"}},
		{[]string{"start", `a\ `}, []string{"a b"}, []string{"list"}},
		{[]string{"shutdown", "re"}, []string{"reboot"}, nil},
		{[]string{"reboot", "--fi"}, []string{"--firmware-setup"}, nil},
	} {
		dir := t.TempDir()
		names := filepath.Join(dir, "names")
		if err := os.WriteFile(names, []byte(strings.Join(completion.Hostile, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		args := filepath.Join(dir, "args")
		fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + args + "\nwhile IFS= read -r n; do printf '[{+}     ] %s (pid 1)\\n' \"$n\"; done < " + names + "\n"
		if err := os.WriteFile(filepath.Join(dir, "slinitctl"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		words := append([]string{"slinitctl"}, c.words...)
		got := completion.BashComplete(t, completionScript("bash"), "_slinitctl", dir,
			[]string{"PATH=" + dir + ":" + os.Getenv("PATH")}, words...)
		if ents, _ := filepath.Glob(filepath.Join(dir, "PWNED*")); len(ents) > 0 {
			t.Errorf("%q: completing ran a name: %v", words, ents)
		}
		if c.args != nil { // names, from slinitctl list
			t.Run(strings.Join(c.words, " "), func(t *testing.T) { completion.CheckNameReply(t, dir, got, c.want) })
		} else {
			slices.Sort(got)
			want := slices.Clone(c.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%q: COMPREPLY %q, want %q", words, got, want)
			}
		}
		b, _ := os.ReadFile(args)
		var gotArgs []string
		if len(b) > 0 {
			gotArgs = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		}
		if !slices.Equal(gotArgs, c.args) {
			t.Errorf("%q: slinitctl ran with %q, want %q", words, gotArgs, c.args)
		}
	}
}
