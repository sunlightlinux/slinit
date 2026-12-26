package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// --file may be given several times and be a pattern; the last one used to
// replace the others.
func TestSeveralFiles(t *testing.T) {
	for _, format := range []string{"binary", "jsonl"} {
		files := writeTwoBootJournal(t, format)
		if len(files) != 2 {
			t.Fatalf("%s: files %v", format, files)
		}
		dir := filepath.Dir(files[0])
		for name, args := range map[string][]string{
			"repeated": {"-i", files[1], "--file=" + files[0], "-i", files[0]},
			"pattern":  {"--file=" + dir + "/*"},
		} {
			opts, err := parseArgs(args)
			if err != nil {
				t.Fatal(err)
			}
			if got := opts.fileList(); !slices.Equal(got, files) {
				t.Errorf("%s %s: files %v, want %v", format, name, got, files)
			}
			var msgs []string
			if err := eachSelected(opts, func(e *journal.Event) { msgs = append(msgs, e.Msg) }); err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 10 || msgs[0] != "boot1 msg 0" || msgs[9] != "boot2 msg 4" {
				t.Errorf("%s %s: entries %q", format, name, msgs)
			}
			var out bytes.Buffer
			if err := runHeaderDumps(opts.fileList(), opts, &out); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(out.String(), "File: "); n != 2 {
				t.Errorf("%s %s: header of %d files, want 2", format, name, n)
			}
		}
	}
	missing := filepath.Join(t.TempDir(), "none-*.journal")
	opts, err := parseArgs([]string{"-i", missing})
	if err != nil || opts.sourceFile != missing {
		t.Fatalf("%q, %v", opts.sourceFile, err)
	}
	if err := eachSelected(opts, func(*journal.Event) {}); err == nil {
		t.Error("a pattern that matches nothing gave no error")
	}
}

// An empty --file sorted before the others and stood for "no file": the
// live journal was read and the files named were not.
func TestEmptyFileArgument(t *testing.T) {
	for _, args := range [][]string{
		{"--file=", "--file=x.journal"}, {"-i", "x.journal", "-i", ""},
	} {
		opts, err := parseArgs(args)
		if err != nil || opts.sourceFile != "x.journal" || !slices.Equal(opts.fileList(), []string{"x.journal"}) {
			t.Errorf("%q: %q, %q, %v", args, opts.sourceFile, opts.files, err)
		}
	}
	if opts, err := parseArgs([]string{"--file="}); err != nil || opts.sourceFile != "" || len(opts.files) != 0 {
		t.Errorf("only an empty one: %q, %q, %v", opts.sourceFile, opts.files, err)
	}
}
