package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/features"
)

// An installed slinit-supports has no source tree around it. It used
// to discover directives from ./pkg/config/parser.go relative to the
// working directory, so `cd / && slinit-supports capabilities` said
// "No" (exit 1) where the same build in the repo said "Yes", and
// --list-all printed 198 lines instead of 387. Run from an empty
// directory and compare with discovery against the real source.
func TestAnswersDoNotDependOnWorkingDirectory(t *testing.T) {
	opcodes, directives, err := features.DiscoverAll("../..")
	if err != nil {
		t.Fatal(err)
	}
	fromSource, _ := features.Load(opcodes, directives)
	var want bytes.Buffer
	if err := run(&want, fromSource, options{listMode: "all", format: "text"}); err != nil {
		t.Fatal(err)
	}

	t.Chdir(t.TempDir())
	reg, _ := loadRegistry()

	var out bytes.Buffer
	if err := run(&out, reg, options{name: "capabilities", format: "text"}); err != nil {
		t.Fatalf("capabilities from an empty cwd: %v\n%s", err, out.String())
	}
	if !strings.HasPrefix(out.String(), "Yes  capabilities (directive)") {
		t.Fatalf("capabilities from an empty cwd:\n%s", out.String())
	}

	var got bytes.Buffer
	if err := run(&got, reg, options{listMode: "all", format: "text"}); err != nil {
		t.Fatal(err)
	}
	gl, wl := strings.Count(got.String(), "\n"), strings.Count(want.String(), "\n")
	if gl != wl {
		t.Fatalf("--list-all from an empty cwd: %d lines, from source %d", gl, wl)
	}
	if got.String() != want.String() {
		t.Fatal("--list-all from an empty cwd differs from discovery against the source")
	}
}

// TestOptionByItsBareName: a service file says "options = runs-on-console",
// and "slinit-supports runs-on-console" answered No, the option being
// registered as "option:runs-on-console".
func TestOptionByItsBareName(t *testing.T) {
	reg, _ := loadRegistry()
	n := 0
	for _, f := range reg.All() {
		bare, ok := strings.CutPrefix(f.Name, "option:")
		if !ok || f.Kind != features.KindOption {
			continue
		}
		n++
		for _, name := range []string{bare, f.Name} {
			var out bytes.Buffer
			if err := run(&out, reg, options{name: name, format: "text"}); err != nil {
				t.Errorf("%s: %v: %s", name, err, out.String())
				continue
			}
			if !strings.HasPrefix(out.String(), "Yes  ") {
				t.Errorf("%s: %s", name, out.String())
			}
		}
	}
	if n == 0 {
		t.Fatal("no options in the registry")
	}
}

// TestLookupJSON: the form scripts read, for both answers.
func TestLookupJSON(t *testing.T) {
	reg, _ := loadRegistry()
	for name, want := range map[string]bool{"command": true, "runs-on-console": true, "no-such-thing": false} {
		var out bytes.Buffer
		err := run(&out, reg, options{name: name, format: "json"})
		var got struct {
			Supported bool `json:"supported"`
		}
		if jerr := json.Unmarshal(out.Bytes(), &got); jerr != nil {
			t.Fatalf("%s: %v: %q", name, jerr, out.String())
		}
		if got.Supported != want || (err == nil) != want {
			t.Errorf("%s: supported %v, error %v; want supported %v", name, got.Supported, err, want)
		}
	}
}

// TestFeaturesDocIsCurrent: doc/features.md says it is this command's
// output, and nothing held it to that.
func TestFeaturesDocIsCurrent(t *testing.T) {
	want, err := os.ReadFile("../../doc/features.md")
	if err != nil {
		t.Fatal(err)
	}
	opts, err := parseArgs([]string{"--format=markdown", "--list-all", "--group-by=source"})
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	var out bytes.Buffer
	if err := run(&out, reg, opts); err != nil {
		t.Fatal(err)
	}
	if out.String() != string(want) {
		t.Errorf("doc/features.md is stale; regenerate it with:\n" +
			"  go run ./cmd/slinit-supports --format=markdown --list-all --group-by=source > doc/features.md")
	}
}

func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want options
		err  string
	}{
		{args: []string{"restart"}, want: options{name: "restart", format: "text"}},
		{args: []string{"--list-opcodes", "--format", "json"}, want: options{listMode: "opcodes", format: "json"}},
		{args: []string{"--group-by", "kind", "--list-options"}, want: options{listMode: "options", groupBy: "kind", format: "text"}},
		{args: []string{"--list-all", "--group-by=category"}, want: options{listMode: "all", groupBy: "category", format: "text"}},
		{args: []string{"--list-directives", "-h"}, want: options{listMode: "directives", format: "text", showHelp: true}},
		{args: []string{"--version"}, want: options{format: "text", showVersion: true}},
		{args: []string{"--format"}, err: "requires an argument"},
		{args: []string{"--group-by"}, err: "requires an argument"},
		{args: []string{"--format=yaml"}, err: "--format must be"},
		{args: []string{"--group-by=name"}, err: "--group-by must be"},
		{args: []string{"--nope"}, err: "unknown flag"},
		{args: []string{"a", "b"}, err: "multiple positional"},
	} {
		got, err := parseArgs(slices.Clone(tc.args))
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: error %v, want one saying %q", tc.args, err, tc.err)
			}
		case err != nil:
			t.Errorf("%q: %v", tc.args, err)
		case got != tc.want:
			t.Errorf("%q: %+v, want %+v", tc.args, got, tc.want)
		}
	}
}
