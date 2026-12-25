package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/envfile"
)

// TestParseOnActive covers the accepted duration forms + the reject
// paths (empty, negative, garbage). Bare integer is interpreted as
// seconds so the "sleep 5" idiom works.
func TestParseOnActive(t *testing.T) {
	cases := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"5s", 5 * time.Second, false},
		{"200ms", 200 * time.Millisecond, false},
		{"1h", time.Hour, false},
		{"7", 7 * time.Second, false},
		{"", 0, true},
		{"-1", 0, true},
		{"garbage", 0, true},
	}
	for _, tc := range cases {
		got, err := parseOnActive(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%q: err=%v want=%v", tc.in, err, tc.wantErr)
		}
		if err == nil && got != tc.want {
			t.Errorf("%q = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestWrapWithSleep: --on-active wraps the argv in /bin/sh -c so the
// child sleeps N first, then execs the original argv. Verify the
// shape and that embedded single quotes in an argv token survive the
// escape round-trip.
func TestWrapWithSleep(t *testing.T) {
	wrapped := wrapWithSleep(5*time.Second, []string{"/bin/echo", "hello world", "it's fine"})
	if len(wrapped) != 3 {
		t.Fatalf("wrapper argv should be [sh, -c, script], got %v", wrapped)
	}
	if wrapped[0] != "/bin/sh" || wrapped[1] != "-c" {
		t.Errorf("wrapper prefix wrong: %v", wrapped[:2])
	}
	script := wrapped[2]
	if !strings.HasPrefix(script, "sleep 5 && exec ") {
		t.Errorf("script prefix wrong: %q", script)
	}
	// The 'it's fine' token has an embedded single quote; POSIX-quoting
	// closes-escapes-reopens: it'\''s fine
	if !strings.Contains(script, `'it'\''s fine'`) {
		t.Errorf("embedded quote escape missing: %q", script)
	}
}

// Every delay parseOnActive accepts must be one sleep takes. "200ms" and
// "1h30m" went to it as given: it refused them, and the command ran at
// once.
func TestWrapWithSleepDelays(t *testing.T) {
	for in, want := range map[string]string{
		"200ms": "0.2", "1h30m": "5400", "1.5s": "1.5", "1us": "0.000001", "90": "90", "0": "0", "1h": "3600",
	} {
		d, err := parseOnActive(in)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		script := wrapWithSleep(d, []string{"/bin/true"})[2]
		if want = "sleep " + want + " && exec '/bin/true'"; script != want {
			t.Errorf("%s: script %q, want %q", in, script, want)
		}
	}

	d, err := parseOnActive("20ms")
	if err != nil {
		t.Fatal(err)
	}
	argv := wrapWithSleep(d, []string{"/bin/echo", "ran"})
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil || string(out) != "ran\n" {
		t.Errorf("output %q, error %v; want the command's own line only", out, err)
	}
}

// TestWrapWithSleepParsesBack: the generated body containing the
// wrapped command must still parse cleanly through the config parser.
func TestWrapWithSleepParsesBack(t *testing.T) {
	wrapped := wrapWithSleep(5*time.Second, []string{"/bin/echo", "hi"})
	body := buildRunBody("process", "", wrapped, "", "", "", "", nil)
	desc, err := config.Parse(strings.NewReader(body), "svc", "test")
	if err != nil {
		t.Fatalf("wrapped body failed to parse: %v\n%s", err, body)
	}
	if len(desc.Command) != 3 || desc.Command[0] != "/bin/sh" {
		t.Errorf("command tokenisation: %v", desc.Command)
	}
}

// TestBuildRunBodyMinimal covers the shape a bare `slinitctl run --
// /bin/echo hello` produces: type, command with quoted tokens,
// restart = false.
func TestBuildRunBodyMinimal(t *testing.T) {
	body := buildRunBody("process", "", []string{"/bin/echo", "hello"}, "", "", "", "", nil)
	want := "type = process\ncommand = \"/bin/echo\" \"hello\"\nrestart = false\n"
	if body != want {
		t.Fatalf("body =\n%q\nwant\n%q", body, want)
	}
}

// TestBuildRunBodyFull exercises every new field. Order is fixed by
// buildRunBody so the golden compare is stable across runs.
func TestBuildRunBodyFull(t *testing.T) {
	body := buildRunBody(
		"scripted",
		"my transient",
		[]string{"/bin/sh", "-c", "echo hi"},
		"system.slice",
		"-5",
		"nobody:daemon",
		"/run/slinit.d/run-abcd.env",
		[]string{"cgroup=/x", "restart-delay=1"},
	)
	for _, needle := range []string{
		"type = scripted\n",
		"description = my transient\n",
		"restart = false\n",
		"slice = system.slice\n",
		"nice = -5\n",
		"run-as = nobody:daemon\n",
		"env-file = /run/slinit.d/run-abcd.env\n",
		"cgroup=/x\n",
		"restart-delay=1\n",
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("body missing %q:\n%s", needle, body)
		}
	}
}

// --setenv and -p EnvironmentFile= together: the property's file replaced
// the one with the --setenv values, which the service never got.
func TestRunSetenvWithEnvironmentFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f.env")
	if err := os.WriteFile(file, []byte("B=\"from file\"\nA=file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, prop := range []string{"EnvironmentFile=" + file, "env-file=" + file} {
		props, err := runProperties([]string{prop}, true, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		vals := []string{`C=x "y" $Z \n 'q' ` + "`w`", "A=setenv", "D="}
		set := filepath.Join(t.TempDir(), "set.env")
		if err := os.WriteFile(set, []byte(runEnvFile(vals, props)), 0o644); err != nil {
			t.Fatal(err)
		}
		body := buildRunBody("process", "", []string{"/bin/true"}, "", "", "", set, props)
		desc, err := config.Parse(strings.NewReader(body), "r", "r")
		if err != nil {
			t.Fatalf("%s:\n%s: %v", prop, body, err)
		}
		if !slices.Equal(desc.EnvFiles, []string{set, file}) {
			t.Errorf("%s: env files %q", prop, desc.EnvFiles)
		}
		if !desc.EnvFileSystemd {
			if got, _ := os.ReadFile(set); string(got) != strings.Join(vals, "\n")+"\n" {
				t.Errorf("%s: wrote %q", prop, got)
			}
			continue
		}
		b, _ := os.ReadFile(set)
		if got := envfile.Parse(b); !slices.Equal(got, vals) {
			t.Errorf("%s: read back %q, want %q", prop, got, vals)
		}
	}
}

// TestBuildRunBodyQuotesEmbeddedQuote: a command token with a "
// character round-trips through the double-quote escape and is
// re-split by the config parser back to the original argv.
func TestBuildRunBodyQuotesEmbeddedQuote(t *testing.T) {
	body := buildRunBody("process", "", []string{`arg"with"quote`}, "", "", "", "", nil)
	if !strings.Contains(body, `command = "arg\"with\"quote"`) {
		t.Errorf("embedded quote not escaped:\n%s", body)
	}
}

// TestBuildRunBodyParsesBack: the assembled body must parse cleanly
// through the config parser, so a transient unit is never rejected
// by the daemon due to a quoting bug in the CLI. The FULL directive
// set (slice, nice, setenv, property) round-trips.
func TestBuildRunBodyParsesBack(t *testing.T) {
	body := buildRunBody(
		"process",
		"round-trip",
		[]string{"/usr/bin/env", "sleep", "1"},
		"my.slice",
		"10",
		"",
		"",
		[]string{"restart-delay=1"},
	)
	desc, err := config.Parse(strings.NewReader(body), "svc", "test")
	if err != nil {
		t.Fatalf("generated body failed to parse: %v\nbody:\n%s", err, body)
	}
	if desc.Description != "round-trip" {
		t.Errorf("description round-trip failed: %q", desc.Description)
	}
	if len(desc.Command) != 3 || desc.Command[0] != "/usr/bin/env" {
		t.Errorf("command tokenisation failed: %v", desc.Command)
	}
	if desc.Slice != "my.slice" {
		t.Errorf("slice = %q", desc.Slice)
	}
}

// The service must get exactly the argv given to `run`: the description
// file's command line expands $ and takes a backslash as an escape, so
// `run -- showargs 'a\b' 'HOME=$HOME'` used to receive `ab` and the
// caller's home directory.
func TestBuildRunBodyArgvRoundTrips(t *testing.T) {
	argv := []string{"/bin/showargs", `a\b`, "HOME=$HOME", "${X:-y}", "$1", "$$", `q"q`, "it's", "a b", `\`, `end\`}
	body := buildRunBody("process", "", argv, "", "", "", "", nil)
	desc, err := config.Parse(strings.NewReader(body), "svc", "test")
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, body)
	}
	if !reflect.DeepEqual(desc.Command, argv) {
		t.Errorf("command = %q\nwant      %q\nbody:\n%s", desc.Command, argv, body)
	}
}

// systemd-run's CamelCase properties are mapped by the .service loader;
// slinit's own keys pass through; the body still parses back.
func TestRunProperties(t *testing.T) {
	var notes strings.Builder
	props, err := runProperties([]string{"restart=on-failure", "MemoryMax=1M", "NoExecPaths=/srv"}, false, &notes)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"restart=on-failure", "cgroup-memory-max = 1048576", "no-exec-paths = /srv"} {
		if !slices.Contains(props, want) {
			t.Errorf("properties %q lack %q", props, want)
		}
	}
	if !strings.Contains(notes.String(), "slice=") {
		t.Errorf("no cgroup note without --slice: %q", notes.String())
	}
	notes.Reset()
	if _, err := runProperties([]string{"MemoryMax=1M"}, true, &notes); err != nil || strings.Contains(notes.String(), "slice=") {
		t.Errorf("with --slice: %v %q", err, notes.String())
	}
	body := buildRunBody("process", "", []string{"/bin/true"}, "", "", "", "", props)
	if _, err := config.Parse(strings.NewReader(body), "t", "t"); err != nil {
		t.Errorf("the body does not parse back: %v\n%s", err, body)
	}
	if _, err := runProperties([]string{"ExecStart=/bin/sh"}, false, &notes); err == nil {
		t.Error("an Exec property was accepted")
	}
}

func TestRunPropertiesUnknownAndSlice(t *testing.T) {
	if _, err := runProperties([]string{"Bogsu=1"}, true, io.Discard); err == nil {
		t.Error("an unknown systemd property was accepted")
	}
	props, err := runProperties([]string{"MemoryMax=1M"}, true, io.Discard)
	if err != nil || !hasCgroupLine(props) {
		t.Errorf("MemoryMax gives no cgroup line: %q %v", props, err)
	}
	if hasCgroupLine([]string{"nice=5", "restart=always"}) {
		t.Error("a cgroup line found where there is none")
	}
}

// A filter property (IPAddressDeny=, DevicePolicy=) needs a cgroup of
// the service's own. The converter's own "slice = system.slice" came
// back among the property lines, which buildRunBody writes after
// --slice: the slice the operator asked for was replaced. Now the
// lines carry no slice, and run gives the service system.slice only
// when no --slice was given, as for a cgroup limit.
func TestRunFilterPropertyKeepsOperatorSlice(t *testing.T) {
	for _, p := range []string{"IPAddressDeny=any", "DevicePolicy=closed", "SocketBindDeny=any",
		"RestrictNetworkInterfaces=lo", "BindNetworkInterface=lo"} {
		props, err := runProperties([]string{p}, true, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		body := buildRunBody("process", "", []string{"/bin/true"}, "mine.slice", "", "", "", props)
		if n := strings.Count(body, "slice ="); n != 1 || !strings.Contains(body, "slice = mine.slice\n") {
			t.Errorf("%s with --slice mine.slice:\n%s", p, body)
		}
		if !hasCgroupLine(props) {
			t.Errorf("%s: run would give the service no slice of its own: %q", p, props)
		}
	}
	if hasCgroupLine([]string{"device-policy = auto"}) {
		t.Error("device-policy = auto alone attaches no filter and needs no slice")
	}
}
