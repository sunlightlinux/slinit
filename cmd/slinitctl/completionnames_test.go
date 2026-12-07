package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hostileNames are names slinitctl list may print that a completion
// must offer as they are: shell syntax bash would expand or run, a
// space, a glob, a command separator, a leading dash.
var hostileNames = []string{"$(touch${IFS}PWNED1)", "`touch${IFS}PWNED2`", "$(touch PWNED3)", "a b", "*", ";reboot", "-x"}

// quotedNames is each of hostileNames as a completion inserts it: as
// bash's printf %q writes it.
var quotedNames = map[string]string{
	"$(touch${IFS}PWNED1)": `\$\(touch\$\{IFS\}PWNED1\)`,
	"`touch${IFS}PWNED2`":  "\\`touch\\$\\{IFS\\}PWNED2\\`",
	"$(touch PWNED3)":      `\$\(touch\ PWNED3\)`,
	"a b":                  `a\ b`,
	"*":                    `\*`,
	";reboot":              `\;reboot`,
	"-x":                   "-x",
}

// checkNameReply checks a completion of names: reply holds each of
// names shell-quoted, and each entry, put on a command line as bash
// inserts it, is its name as one word and runs nothing (bash, in dir).
func checkNameReply(t testing.TB, dir string, reply, names []string) {
	t.Helper()
	var want []string
	for _, n := range names {
		want = append(want, quotedNames[n])
	}
	got := slices.Sorted(slices.Values(reply))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("COMPREPLY %q, want %q", got, want)
	}
	for _, w := range reply {
		out, err := exec.Command("bash", "--norc", "--noprofile", "-c",
			`cd "$2" && eval "set -- cmd $1" && shift && printf '%s\0' "$@"`, "bash", w, dir).Output()
		if err != nil {
			t.Errorf("eval %q: %v", w, err)
			continue
		}
		args := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		if len(args) != 1 || !slices.Contains(names, args[0]) {
			t.Errorf("the line with %q has the words %q, want one of %q", w, args, names)
		}
	}
	if ents, _ := filepath.Glob(filepath.Join(dir, "PWNED*")); len(ents) > 0 {
		t.Errorf("a name ran: %v", ents)
	}
}

// bashComplete sources script in bash --norc, in dir, with env added,
// sets COMP_WORDS to words with the cursor on the last one, calls fn and
// returns COMPREPLY, one entry a line. It skips the test without bash.
func bashComplete(t testing.TB, script, fn, dir string, env []string, words ...string) []string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	file := filepath.Join(dir, "completion.bash")
	if err := os.WriteFile(file, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	const driver = `source "$1" || exit 1; fn=$2; shift 2
COMP_WORDS=("$@"); COMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))
"$fn"
for w in "${COMPREPLY[@]}"; do printf '%s\n' "$w"; done`
	cmd := exec.Command(bash, append([]string{"--norc", "--noprofile", "-c", driver, "bash", file, fn}, words...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bash %v: %v", words, err)
	}
	var reply []string
	for _, l := range strings.Split(string(out), "\n") {
		if l != "" {
			reply = append(reply, l)
		}
	}
	return reply
}

// A service name slinitctl list prints is offered as it is and never
// run: the bash script passed the list through compgen -W, which
// expands each word, so a service named $(cmd) ran cmd as whoever
// pressed Tab (root, completing against a user's own instance), and the
// name went onto the line unquoted. It is inserted shell-quoted now. The
// socket path given with --socket-path reaches slinitctl as one word.
//
// Both copies are checked: completions/slinitctl.bash, and the script
// slinitctl completion bash prints, which always lists --system.
func TestBashOffersServiceNamesAsTheyAre(t *testing.T) {
	file, err := os.ReadFile(filepath.Join("..", "..", "completions", "slinitctl.bash"))
	if err != nil {
		t.Fatal(err)
	}
	type tcase struct {
		words, want, args []string
	}
	common := []tcase{
		{[]string{"start", ""}, hostileNames, []string{"list"}},
		{[]string{"--from", ""}, hostileNames, []string{"list"}},
		{[]string{"signal", "HUP", ""}, hostileNames, []string{"list"}},
		{[]string{"add-dep", "a", "regular", "$("}, []string{"$(touch${IFS}PWNED1)", "$(touch PWNED3)"}, []string{"list"}},
		{[]string{"stop", "*"}, []string{"*"}, []string{"list"}},
		{[]string{"start", `a\ `}, []string{"a b"}, []string{"list"}},
		{[]string{"shutdown", "re"}, []string{"reboot"}, nil},
	}
	for _, s := range []struct {
		name, script string
		system       bool // the lister is always run with --system
		cases        []tcase
	}{
		{"file", string(file), false, append(slices.Clone(common),
			tcase{[]string{"--socket-path", "a b", "stop", "*"}, []string{"*"}, []string{"--socket-path", "a b", "list"}},
			tcase{[]string{"--user", "restart", "a"}, []string{"a b"}, []string{"--user", "list"}})},
		{"embedded", bashCompletion, true, common},
	} {
		for _, c := range s.cases {
			dir := t.TempDir()
			names := filepath.Join(dir, "names")
			if err := os.WriteFile(names, []byte(strings.Join(hostileNames, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			args := filepath.Join(dir, "args")
			fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + args + "\nwhile IFS= read -r n; do printf '[{+}     ] %s (pid 1)\\n' \"$n\"; done < " + names + "\n"
			if err := os.WriteFile(filepath.Join(dir, "slinitctl"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			words := append([]string{"slinitctl"}, c.words...)
			got := bashComplete(t, s.script, "_slinitctl", dir,
				[]string{"PATH=" + dir + ":" + os.Getenv("PATH")}, words...)
			if ents, _ := filepath.Glob(filepath.Join(dir, "PWNED*")); len(ents) > 0 {
				t.Errorf("%s %q: completing ran a name: %v", s.name, words, ents)
			}
			if c.args != nil { // names, from slinitctl list
				t.Run(s.name+" "+strings.Join(c.words, " "), func(t *testing.T) { checkNameReply(t, dir, got, c.want) })
			} else {
				slices.Sort(got)
				want := slices.Clone(c.want)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("%s %q: COMPREPLY %q, want %q", s.name, words, got, want)
				}
			}
			wantArgs := c.args
			if s.system && wantArgs != nil {
				wantArgs = append([]string{"--system"}, wantArgs...)
			}
			b, _ := os.ReadFile(args)
			var gotArgs []string
			if len(b) > 0 {
				gotArgs = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
			}
			if !slices.Equal(gotArgs, wantArgs) {
				t.Errorf("%s %q: slinitctl ran with %q, want %q", s.name, words, gotArgs, wantArgs)
			}
		}
	}
}
