package completion

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Check is the guard every tool's test calls: the completion files in
// completions/ (two levels up from the tool's package) must be what
// Generate makes from the tool's current help. It fails when an option
// or verb is added without the files being regenerated; with
// UPDATE_COMPLETIONS=1 in the environment it writes them instead.
func Check(t testing.TB, s Spec) {
	t.Helper()
	files, err := Generate(s)
	if err != nil {
		t.Fatal(err)
	}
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
// offer as they are: shell syntax bash would expand or run, a space, a
// glob, a command separator, a leading dash.
var Hostile = []string{"$(touch${IFS}PWNED1)", "`touch${IFS}PWNED2`", "$(touch PWNED3)", "a b", "*", ";reboot", "-x"}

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
