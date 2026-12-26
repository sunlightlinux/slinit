package completion

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Check is the guard every tool's test calls: the completion files in
// completions/ (two levels up from the tool's package) must be what
// Generate makes from the tool's current help, and the tool's man page
// must name every option and verb. It fails when an option
// or verb is added without the files being regenerated; with
// UPDATE_COMPLETIONS=1 in the environment it writes them instead.
func Check(t testing.TB, s Spec) {
	t.Helper()
	files, err := Generate(s)
	if err != nil {
		t.Fatal(err)
	}
	r, err := resolve(s)
	if err != nil {
		t.Fatal(err)
	}
	checkMan(t, s.Name, r.opts, r.verbs)
	for _, sh := range Shells {
		path := filepath.Join("..", "..", "completions", s.Name+"."+sh)
		if os.Getenv("UPDATE_COMPLETIONS") != "" {
			if err := os.WriteFile(path, []byte(files[sh]), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		have, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%v; regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/%s -run TestShippedCompletionsAreCurrent", err, s.Name)
		} else if string(have) != files[sh] {
			t.Errorf("completions/%s.%s is not what the tool's current help or flags produce; regenerate with UPDATE_COMPLETIONS=1 go test ./cmd/%s -run TestShippedCompletionsAreCurrent", s.Name, sh, s.Name)
		}
	}
}

// CaptureStdout is what f prints to os.Stdout, for a usage function that
// does not take a writer. Not for parallel tests.
func CaptureStdout(f func()) string {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	f()
	os.Stdout = old
	w.Close()
	return string(<-done)
}

// Hostile are names a list command may print that a completion must
// offer as names, never run or split: shell syntax bash would expand or run, a space, a
// glob, a command separator, a leading dash.
var Hostile = []string{"$(touch${IFS}PWNED1)", "`touch${IFS}PWNED2`", "$(touch PWNED3)", "a b", "*", ";reboot", "-x"}

// Quoted is each of Hostile as a completion inserts it: as bash's
// printf %q writes it.
var Quoted = map[string]string{
	"$(touch${IFS}PWNED1)": `\$\(touch\$\{IFS\}PWNED1\)`,
	"`touch${IFS}PWNED2`":  "\\`touch\\$\\{IFS\\}PWNED2\\`",
	"$(touch PWNED3)":      `\$\(touch\ PWNED3\)`,
	"a b":                  `a\ b`,
	"*":                    `\*`,
	";reboot":              `\;reboot`,
	"-x":                   "-x",
}

// CheckNameReply checks a completion of names: reply holds each of
// names shell-quoted, and each entry, put on a command line as bash
// inserts it, is its name as one word and runs nothing (bash, in dir).
func CheckNameReply(t testing.TB, dir string, reply, names []string) {
	t.Helper()
	var want []string
	for _, n := range names {
		want = append(want, Quoted[n])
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

// BashComplete sources script in bash --norc, in dir, with env added,
// sets COMP_WORDS to words with the cursor on the last one, calls fn and
// returns COMPREPLY, one entry a line. It skips the test without bash.
func BashComplete(t testing.TB, script, fn, dir string, env []string, words ...string) []string {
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
