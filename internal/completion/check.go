package completion

import (
	"io"
	"os"
	"path/filepath"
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
