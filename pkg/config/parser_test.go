package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestParseBasicService(t *testing.T) {
	input := `
# This is a comment
type = internal
description = A test service
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.Name != "test" {
		t.Errorf("expected name 'test', got '%s'", desc.Name)
	}
	if desc.Type != service.TypeInternal {
		t.Errorf("expected type Internal, got %v", desc.Type)
	}
	if desc.Description != "A test service" {
		t.Errorf("expected description 'A test service', got '%s'", desc.Description)
	}
}

func TestParseProcessService(t *testing.T) {
	input := `
type = process
command = /usr/bin/myservice --flag
stop-command = /usr/bin/myservice --stop
working-dir = /var/lib/myservice
restart = on-failure
stop-timeout = 30
start-timeout = 60
term-signal = SIGTERM
`
	desc, err := Parse(strings.NewReader(input), "myservice", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if desc.Type != service.TypeProcess {
		t.Errorf("expected type Process, got %v", desc.Type)
	}
	if len(desc.Command) != 2 {
		t.Fatalf("expected 2 command parts, got %d: %v", len(desc.Command), desc.Command)
	}
	if desc.Command[0] != "/usr/bin/myservice" {
		t.Errorf("expected command[0] '/usr/bin/myservice', got '%s'", desc.Command[0])
	}
	if desc.Command[1] != "--flag" {
		t.Errorf("expected command[1] '--flag', got '%s'", desc.Command[1])
	}
	if desc.AutoRestart != service.RestartOnFailure {
		t.Errorf("expected RestartOnFailure, got %v", desc.AutoRestart)
	}
	if desc.StopTimeout.Seconds() != 30 {
		t.Errorf("expected stop timeout 30s, got %v", desc.StopTimeout)
	}
	if desc.StartTimeout.Seconds() != 60 {
		t.Errorf("expected start timeout 60s, got %v", desc.StartTimeout)
	}
	if desc.WorkingDir != "/var/lib/myservice" {
		t.Errorf("expected working dir '/var/lib/myservice', got '%s'", desc.WorkingDir)
	}
}

func TestParseDependencies(t *testing.T) {
	input := `
type = process
command = /usr/bin/myservice
depends-on: network
depends-on: syslog
waits-for: dbus
depends-ms: mount-fs
prepared-by: preflight
before: shutdown
after: early-boot
`
	desc, err := Parse(strings.NewReader(input), "myservice", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(desc.DependsOn) != 2 {
		t.Errorf("expected 2 depends-on, got %d", len(desc.DependsOn))
	}
	if desc.DependsOn[0] != "network" {
		t.Errorf("expected depends-on[0] 'network', got '%s'", desc.DependsOn[0])
	}
	if desc.DependsOn[1] != "syslog" {
		t.Errorf("expected depends-on[1] 'syslog', got '%s'", desc.DependsOn[1])
	}
	if len(desc.WaitsFor) != 1 || desc.WaitsFor[0] != "dbus" {
		t.Errorf("expected waits-for ['dbus'], got %v", desc.WaitsFor)
	}
	if len(desc.DependsMS) != 1 || desc.DependsMS[0] != "mount-fs" {
		t.Errorf("expected depends-ms ['mount-fs'], got %v", desc.DependsMS)
	}
	if len(desc.PreparedBy) != 1 || desc.PreparedBy[0] != "preflight" {
		t.Errorf("expected prepared-by ['preflight'], got %v", desc.PreparedBy)
	}
	if len(desc.Before) != 1 || desc.Before[0] != "shutdown" {
		t.Errorf("expected before ['shutdown'], got %v", desc.Before)
	}
	if len(desc.After) != 1 || desc.After[0] != "early-boot" {
		t.Errorf("expected after ['early-boot'], got %v", desc.After)
	}
}

func TestParseOptions(t *testing.T) {
	input := `
type = process
command = /usr/bin/myservice
options = runs-on-console signal-process-only
`
	desc, err := Parse(strings.NewReader(input), "myservice", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !desc.Flags.RunsOnConsole {
		t.Error("expected RunsOnConsole to be true")
	}
	if !desc.Flags.SignalProcessOnly {
		t.Error("expected SignalProcessOnly to be true")
	}
	if desc.Flags.AlwaysChain {
		t.Error("expected AlwaysChain to be false")
	}
}

func TestParseOptionsAppend(t *testing.T) {
	input := `
type = process
command = /usr/bin/myservice
options = runs-on-console
options += always-chain
`
	desc, err := Parse(strings.NewReader(input), "myservice", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !desc.Flags.RunsOnConsole {
		t.Error("expected RunsOnConsole to be true")
	}
	if !desc.Flags.AlwaysChain {
		t.Error("expected AlwaysChain to be true")
	}
}

func TestParseUnknownSetting(t *testing.T) {
	input := `
type = process
command = /usr/bin/myservice
unknown-setting = value
`
	_, err := Parse(strings.NewReader(input), "myservice", "test-file")
	if err == nil {
		t.Fatal("expected error for unknown setting")
	}
	if !strings.Contains(err.Error(), "unknown setting") {
		t.Errorf("expected 'unknown setting' error, got: %v", err)
	}
}

// '=' and ':' are interchangeable on every setting, as in dinit, whose own
// test files write `waits-for = consumer`. Only '+=' is checked.
func TestParseAssignOperatorsInterchangeable(t *testing.T) {
	colon, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\ndepends-on: syslog\nwaits-for: net\n"), "a", "f")
	if err != nil {
		t.Fatal(err)
	}
	equals, err := Parse(strings.NewReader("type: process\ncommand: /bin/true\ndepends-on = syslog\nwaits-for = net\n"), "a", "f")
	if err != nil {
		t.Fatalf("dinit-style '=' on a dependency or ':' on a value was refused: %v", err)
	}
	if !reflect.DeepEqual(colon.DependsOn, equals.DependsOn) || !reflect.DeepEqual(colon.WaitsFor, equals.WaitsFor) ||
		colon.Type != equals.Type || !reflect.DeepEqual(colon.Command, equals.Command) {
		t.Errorf("'=' and ':' parsed differently:\n%+v\n%+v", colon, equals)
	}
	// Repeated '=' on a dependency adds, as repeated ':' does.
	two, err := Parse(strings.NewReader("type = internal\ndepends-on = a\ndepends-on = b\n"), "a", "f")
	if err != nil || len(two.DependsOn) != 2 {
		t.Errorf("repeated depends-on = : %v %v", two.DependsOn, err)
	}
}

func TestParseInvalidOperator(t *testing.T) {
	_, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\ntype += internal\n"), "myservice", "test-file")
	if err == nil || !strings.Contains(err.Error(), "invalid operator") {
		t.Fatalf("'+=' on a single-valued setting: %v", err)
	}
}

func TestParseQuotedCommand(t *testing.T) {
	input := `
type = process
command = /usr/bin/myservice "hello world" --flag
`
	desc, err := Parse(strings.NewReader(input), "myservice", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(desc.Command) != 3 {
		t.Fatalf("expected 3 parts, got %d: %v", len(desc.Command), desc.Command)
	}
	if desc.Command[1] != "hello world" {
		t.Errorf("expected command[1] 'hello world', got '%s'", desc.Command[1])
	}
}

// TestParseByteSizeOverflow: 8388608T is 2^63 bytes, and n * mult wrapped
// it negative instead of failing.
func TestParseByteSizeOverflow(t *testing.T) {
	if n, err := parseByteSize("8388607T"); err != nil || n != 8388607<<40 {
		t.Errorf("parseByteSize(8388607T) = %d, %v", n, err)
	}
	for _, s := range []string{"8388608T", "9223372036854775807K", "9007199254740992M"} {
		if n, err := parseByteSize(s); err == nil {
			t.Errorf("parseByteSize(%s) = %d, want an overflow error", s, n)
		}
	}
}

func TestParseSignal(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{`type = process
command = /bin/true
term-signal = SIGTERM`, ""},
		{`type = process
command = /bin/true
term-signal = HUP`, ""},
		{`type = process
command = /bin/true
term-signal = 15`, ""},
	}

	for _, tt := range tests {
		_, err := Parse(strings.NewReader(tt.input), "test", "test-file")
		if tt.expected == "" && err != nil {
			t.Errorf("unexpected error for input %q: %v", tt.input, err)
		}
	}
}

// TestParseSignalNamesAndRange: the name table held 9 signals, so SIGABRT
// (watchdog-signal's documented default), SIGWINCH and SIGPWR were refused,
// while any integer was taken as a signal, -9 and 4096 included.
func TestParseSignalNamesAndRange(t *testing.T) {
	for in, want := range map[string]syscall.Signal{
		"SIGABRT": syscall.SIGABRT, "abrt": syscall.SIGABRT,
		"SIGWINCH": syscall.SIGWINCH, "winch": syscall.SIGWINCH,
		"SIGPWR": syscall.SIGPWR, "sigterm": syscall.SIGTERM,
		"HUP": syscall.SIGHUP, "15": syscall.SIGTERM, "64": 64,
		"none": 0, "0": 0,
	} {
		if got, err := parseSignal(in); err != nil || got != want {
			t.Errorf("parseSignal(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"-9", "65", "4096", "SIGBOGUS", "SIG", ""} {
		if got, err := parseSignal(in); err == nil {
			t.Errorf("parseSignal(%q) = %v, want an error", in, got)
		}
	}
}

// TestParseStopsigAlias verifies that the OpenRC-flavoured "stopsig" name
// and the dinit-flavoured "termsignal" name both resolve to TermSignal,
// alongside the canonical "term-signal". Callers migrating from OpenRC
// should not have to rename this field.
func TestParseStopsigAlias(t *testing.T) {
	cases := map[string]string{
		"canonical": `type = process
command = /bin/true
term-signal = SIGUSR2`,
		"dinit-alias": `type = process
command = /bin/true
termsignal = SIGUSR2`,
		"openrc-alias": `type = process
command = /bin/true
stopsig = SIGUSR2`,
	}
	for name, input := range cases {
		desc, err := Parse(strings.NewReader(input), "test", "test-file")
		if err != nil {
			t.Errorf("%s: parse: %v", name, err)
			continue
		}
		if desc.TermSignal != syscall.SIGUSR2 {
			t.Errorf("%s: TermSignal = %v, want SIGUSR2", name, desc.TermSignal)
		}
	}
}

func TestParseBoolValues(t *testing.T) {
	tests := []struct {
		input   string
		wantErr bool
	}{
		{`type = process
command = /bin/true
smooth-recovery = yes`, false},
		{`type = process
command = /bin/true
smooth-recovery = true`, false},
		{`type = process
command = /bin/true
smooth-recovery = no`, false},
		{`type = process
command = /bin/true
smooth-recovery = invalid`, true},

		// manual stanza shares the parseBool path with smooth-recovery.
		{`type = process
command = /bin/true
manual = yes`, false},
		{`type = process
command = /bin/true
manual = no`, false},
		{`type = process
command = /bin/true
manual = invalid`, true},
	}

	for _, tt := range tests {
		_, err := Parse(strings.NewReader(tt.input), "test", "test-file")
		if (err != nil) != tt.wantErr {
			t.Errorf("Parse(%q): error = %v, wantErr = %v", tt.input, err, tt.wantErr)
		}
	}
}

// TestParseNormalExit covers the upstart-style `normal exit` parser:
// space-separated mix of decimal exit codes (0–255) and signal names.
func TestParseNormalExit(t *testing.T) {
	cases := []struct {
		input     string
		wantCodes []int
		wantSigs  []syscall.Signal
		wantErr   bool
	}{
		{"0 2 SIGTERM", []int{0, 2}, []syscall.Signal{syscall.SIGTERM}, false},
		{"SIGUSR1", nil, []syscall.Signal{syscall.SIGUSR1}, false},
		{"42", []int{42}, nil, false},
		{"0 SIGTERM TERM", []int{0}, []syscall.Signal{syscall.SIGTERM, syscall.SIGTERM}, false},
		{"", nil, nil, false},      // empty → reset
		{"256", nil, nil, true},    // out of range
		{"-1", nil, nil, true},     // out of range
		{"SIGFOO", nil, nil, true}, // unknown signal
		{"0   2 \t SIGTERM", []int{0, 2}, []syscall.Signal{syscall.SIGTERM}, false}, // whitespace OK
	}
	for _, c := range cases {
		codes, sigs, err := parseNormalExit(c.input)
		if (err != nil) != c.wantErr {
			t.Errorf("parseNormalExit(%q): err=%v wantErr=%v", c.input, err, c.wantErr)
			continue
		}
		if c.wantErr {
			continue
		}
		if !equalIntSlice(codes, c.wantCodes) {
			t.Errorf("parseNormalExit(%q): codes=%v want %v", c.input, codes, c.wantCodes)
		}
		if !equalSigSlice(sigs, c.wantSigs) {
			t.Errorf("parseNormalExit(%q): sigs=%v want %v", c.input, sigs, c.wantSigs)
		}
	}
}

func equalIntSlice(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalSigSlice(a, b []syscall.Signal) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestReloadSignalPropagates parses reload-signal in the various
// accepted forms (named, SIG-prefixed, numeric) and confirms the
// parsed value reaches ServiceDescription.ReloadSignal.
func TestReloadSignalPropagates(t *testing.T) {
	cases := []struct {
		input string
		want  syscall.Signal
	}{
		{`type = process
command = /bin/true
reload-signal = SIGHUP`, syscall.SIGHUP},
		{`type = process
command = /bin/true
reload-signal = HUP`, syscall.SIGHUP},
		{`type = process
command = /bin/true
reload-signal = USR1`, syscall.SIGUSR1},
		{`type = process
command = /bin/true
reload-signal = none`, 0},
		{`type = process
command = /bin/true`, 0}, // default unset
	}
	for _, c := range cases {
		desc, err := Parse(strings.NewReader(c.input), "test", "test-file")
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.input, err)
		}
		if desc.ReloadSignal != c.want {
			t.Errorf("Parse(%q): ReloadSignal=%v, want %v",
				c.input, desc.ReloadSignal, c.want)
		}
	}
}

// TestReloadSignalRejectsBogus: unknown signal name fails parse.
func TestReloadSignalRejectsBogus(t *testing.T) {
	bad := `type = process
command = /bin/true
reload-signal = SIGFOO`
	if _, err := Parse(strings.NewReader(bad), "test", "test-file"); err == nil {
		t.Error("expected error for unknown signal SIGFOO")
	}
}

// TestNormalExitPropagates verifies the parser → ServiceDescription
// path, including the += accumulator semantics declared in
// settings.go.
func TestNormalExitPropagates(t *testing.T) {
	// Plain assignment.
	desc, err := Parse(strings.NewReader(`type = process
command = /bin/true
normal-exit = 0 2 SIGTERM`), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !equalIntSlice(desc.NormalExitCodes, []int{0, 2}) {
		t.Errorf("codes=%v, want [0 2]", desc.NormalExitCodes)
	}
	if !equalSigSlice(desc.NormalExitSignals, []syscall.Signal{syscall.SIGTERM}) {
		t.Errorf("sigs=%v, want [SIGTERM]", desc.NormalExitSignals)
	}

	// += extends; = resets.
	desc, err = Parse(strings.NewReader(`type = process
command = /bin/true
normal-exit = 0
normal-exit += SIGUSR1`), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !equalIntSlice(desc.NormalExitCodes, []int{0}) {
		t.Errorf("after +=: codes=%v, want [0]", desc.NormalExitCodes)
	}
	if !equalSigSlice(desc.NormalExitSignals, []syscall.Signal{syscall.SIGUSR1}) {
		t.Errorf("after +=: sigs=%v, want [SIGUSR1]", desc.NormalExitSignals)
	}
}

// TestManualStanzaPropagates verifies the parsed value reaches
// ServiceDescription.ManualStart for the loader to wire onto the
// ServiceRecord.
func TestManualStanzaPropagates(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{`type = internal
manual = yes`, true},
		{`type = internal
manual = no`, false},
		{`type = internal`, false}, // default
	}
	for _, c := range cases {
		desc, err := Parse(strings.NewReader(c.input), "test", "test-file")
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if desc.ManualStart != c.want {
			t.Errorf("Parse(%q): ManualStart=%v, want %v", c.input, desc.ManualStart, c.want)
		}
	}
}

func TestSplitCommand(t *testing.T) {
	tests := []struct {
		input    string
		expected []string
	}{
		{"/usr/bin/foo", []string{"/usr/bin/foo"}},
		{"/usr/bin/foo bar baz", []string{"/usr/bin/foo", "bar", "baz"}},
		{`/usr/bin/foo "hello world"`, []string{"/usr/bin/foo", "hello world"}},
		{`/usr/bin/foo 'hello world'`, []string{"/usr/bin/foo", "hello world"}},
		{`/usr/bin/foo hello\ world`, []string{"/usr/bin/foo", "hello world"}},
		{"", nil},
		// An empty quote is an empty argument, as in dinit.
		{`/usr/bin/foo "" bar`, []string{"/usr/bin/foo", "", "bar"}},
		{`/usr/bin/foo '' ""`, []string{"/usr/bin/foo", "", ""}},
		{`/usr/bin/foo a"" ""b`, []string{"/usr/bin/foo", "a", "b"}},
		{`/usr/bin/foo  "\\" "\""`, []string{"/usr/bin/foo", `\`, `"`}},
	}

	for _, tt := range tests {
		result := splitCommand(tt.input)
		if len(result) != len(tt.expected) {
			t.Errorf("splitCommand(%q): got %v, expected %v", tt.input, result, tt.expected)
			continue
		}
		for i := range result {
			if result[i] != tt.expected[i] {
				t.Errorf("splitCommand(%q)[%d]: got %q, expected %q", tt.input, i, result[i], tt.expected[i])
			}
		}
	}
}

func TestParseNice(t *testing.T) {
	input := `type = process
command = /bin/true
nice = 10
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.Nice == nil || *desc.Nice != 10 {
		t.Errorf("Nice: got %v, expected 10", desc.Nice)
	}
}

func TestParseNiceInvalid(t *testing.T) {
	input := `type = process
command = /bin/true
nice = 25
`
	_, err := Parse(strings.NewReader(input), "test", "test-file")
	if err == nil {
		t.Fatal("expected error for nice=25")
	}
}

func TestParseUmask(t *testing.T) {
	cases := []struct {
		in   string
		want uint32
	}{
		{"077", 0o077},
		{"0022", 0o022},
		{"027", 0o027},
		{"0", 0},
		{"777", 0o777},
	}
	for _, c := range cases {
		input := "type = process\ncommand = /bin/true\numask = " + c.in + "\n"
		desc, err := Parse(strings.NewReader(input), "test", "test-file")
		if err != nil {
			t.Fatalf("umask=%s: Parse failed: %v", c.in, err)
		}
		if desc.Umask == nil || *desc.Umask != c.want {
			t.Errorf("umask=%s: got %v, want %#o", c.in, desc.Umask, c.want)
		}
	}
}

func TestParseUmaskInvalid(t *testing.T) {
	for _, bad := range []string{"abc", "999", "1777", "-1", "0o22", ""} {
		input := "type = process\ncommand = /bin/true\numask = " + bad + "\n"
		if _, err := Parse(strings.NewReader(input), "test", "test-file"); err == nil {
			t.Errorf("umask=%q: expected parse error", bad)
		}
	}
}

func TestParseStartOnPath(t *testing.T) {
	cases := []struct {
		stanza      string
		wantTrigger int
	}{
		{"start-on-path-exists", 1},
		{"start-on-path-changed", 2},
		{"start-on-path-modified", 3},
		{"start-on-directory-not-empty", 4},
	}
	for _, c := range cases {
		input := "type = process\ncommand = /bin/true\n" + c.stanza + " = /var/lib/foo\n"
		desc, err := Parse(strings.NewReader(input), "test", "test-file")
		if err != nil {
			t.Fatalf("%s: Parse failed: %v", c.stanza, err)
		}
		want := []service.StartOnPathSpec{{Path: "/var/lib/foo", Trigger: c.wantTrigger}}
		if !reflect.DeepEqual(desc.StartOnPaths, want) {
			t.Errorf("%s: got %v, want %v", c.stanza, desc.StartOnPaths, want)
		}
	}
}

func TestParseStartOnPathRelative(t *testing.T) {
	for _, stanza := range []string{
		"start-on-path-exists",
		"start-on-path-changed",
		"start-on-path-modified",
		"start-on-directory-not-empty",
	} {
		input := "type = process\ncommand = /bin/true\n" + stanza + " = relative/path\n"
		if _, err := Parse(strings.NewReader(input), "test", "test-file"); err == nil {
			t.Errorf("%s: relative path must be rejected", stanza)
		}
	}
}

// TestParseStartOnPathLists: the four directives were mutually
// exclusive and took one path each, so a service could not wait on two
// paths (ca-certificates.path names four). Each is a list now: "+="
// adds a path, "=" replaces that directive's paths and leaves the
// others', and the four mix, in file order.
func TestParseStartOnPathLists(t *testing.T) {
	type sp = service.StartOnPathSpec
	for _, tc := range []struct {
		name, body string
		want       []sp
	}{
		{"mixed kinds", "start-on-path-exists = /tmp/a\nstart-on-path-modified = /tmp/b\n",
			[]sp{{Path: "/tmp/a", Trigger: 1}, {Path: "/tmp/b", Trigger: 3}}},
		{"+= adds", "start-on-path-changed = /a\nstart-on-path-changed += /b\nstart-on-directory-not-empty += /q\n",
			[]sp{{Path: "/a", Trigger: 2}, {Path: "/b", Trigger: 2}, {Path: "/q", Trigger: 4}}},
		{"= replaces its own kind only",
			"start-on-path-changed = /a\nstart-on-path-exists = /e\nstart-on-path-changed += /b\nstart-on-path-changed = /c\n",
			[]sp{{Path: "/e", Trigger: 1}, {Path: "/c", Trigger: 2}}},
		{"ca-certificates", "start-on-path-exists = /etc/pki/trust/.updated\n" +
			"start-on-path-changed = /etc/pki/trust\nstart-on-path-changed += /etc/pki/trust/anchors\n",
			[]sp{{Path: "/etc/pki/trust/.updated", Trigger: 1}, {Path: "/etc/pki/trust", Trigger: 2}, {Path: "/etc/pki/trust/anchors", Trigger: 2}}},
	} {
		input := "type = process\ncommand = /bin/true\n" + tc.body
		desc, err := Parse(strings.NewReader(input), "test", "test-file")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(desc.StartOnPaths, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, desc.StartOnPaths, tc.want)
		}
	}
	// "+=" keeps the absolute-path check.
	input := "type = process\ncommand = /bin/true\nstart-on-path-exists = /a\nstart-on-path-exists += rel\n"
	if _, err := Parse(strings.NewReader(input), "test", "test-file"); err == nil {
		t.Error("a relative path after += was accepted")
	}
}

func TestParseCPUAffinity(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []uint
	}{
		{"single", "cpu-affinity = 0\n", []uint{0}},
		{"list spaces", "cpu-affinity = 0 1 2 3\n", []uint{0, 1, 2, 3}},
		{"list commas", "cpu-affinity = 0,2,4\n", []uint{0, 2, 4}},
		{"range", "cpu-affinity = 0-3\n", []uint{0, 1, 2, 3}},
		{"mixed", "cpu-affinity = 0-2 8-9\n", []uint{0, 1, 2, 8, 9}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := "type = process\ncommand = /bin/true\n" + tt.input
			desc, err := Parse(strings.NewReader(input), "test", "test-file")
			if err != nil {
				t.Fatalf("Parse failed: %v", err)
			}
			if len(desc.CPUAffinity) != len(tt.want) {
				t.Fatalf("CPUAffinity: got %v, want %v", desc.CPUAffinity, tt.want)
			}
			for i, c := range desc.CPUAffinity {
				if c != tt.want[i] {
					t.Errorf("CPUAffinity[%d]: got %d, want %d", i, c, tt.want[i])
				}
			}
		})
	}
}

func TestParseCPUAffinityInvalid(t *testing.T) {
	input := "type = process\ncommand = /bin/true\ncpu-affinity = abc\n"
	_, err := Parse(strings.NewReader(input), "test", "test-file")
	if err == nil {
		t.Fatal("expected error for invalid cpu-affinity")
	}
}

func TestParseOOMScoreAdj(t *testing.T) {
	input := `type = process
command = /bin/true
oom-score-adj = -500
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.OOMScoreAdj == nil || *desc.OOMScoreAdj != -500 {
		t.Errorf("OOMScoreAdj: got %v, expected -500", desc.OOMScoreAdj)
	}
}

func TestParseIOPrioConfig(t *testing.T) {
	input := `type = process
command = /bin/true
ioprio = be:4
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.IOPrio != "be:4" {
		t.Errorf("IOPrio: got %q, expected \"be:4\"", desc.IOPrio)
	}
}

func TestParseCgroup(t *testing.T) {
	input := `type = process
command = /bin/true
cgroup = /sys/fs/cgroup/myservice
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.CgroupPath != "/sys/fs/cgroup/myservice" {
		t.Errorf("CgroupPath: got %q, expected \"/sys/fs/cgroup/myservice\"", desc.CgroupPath)
	}
}

func TestParseRlimit(t *testing.T) {
	input := `type = process
command = /bin/true
rlimit-nofile = 1024:4096
rlimit-core = unlimited
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.RlimitNofile == nil || desc.RlimitNofile[0] != 1024 || desc.RlimitNofile[1] != 4096 {
		t.Errorf("RlimitNofile: got %v, expected [1024, 4096]", desc.RlimitNofile)
	}
	maxVal := uint64(^uint64(0))
	if desc.RlimitCore == nil || desc.RlimitCore[0] != maxVal || desc.RlimitCore[1] != maxVal {
		t.Errorf("RlimitCore: got %v, expected [unlimited, unlimited]", desc.RlimitCore)
	}
}

func TestParseNoNewPrivs(t *testing.T) {
	input := `type = process
command = /bin/true
options = no-new-privs
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !desc.NoNewPrivs {
		t.Error("NoNewPrivs: expected true")
	}
}

func TestParseUnmaskIntr(t *testing.T) {
	input := `type = process
command = /bin/sh
options = runs-on-console unmask-intr
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !desc.Flags.RunsOnConsole {
		t.Error("RunsOnConsole: expected true")
	}
	if !desc.Flags.UnmaskIntr {
		t.Error("UnmaskIntr: expected true")
	}
}

func TestParseStartsRWFS(t *testing.T) {
	input := `type = scripted
command = /bin/mount-rw
options = starts-rwfs
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !desc.Flags.RWReady {
		t.Error("RWReady: expected true")
	}
}

func TestParseStartsLog(t *testing.T) {
	input := `type = process
command = /usr/sbin/syslogd
options = starts-log
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !desc.Flags.LogReady {
		t.Error("LogReady: expected true")
	}
}

func TestParseCapabilities(t *testing.T) {
	input := `type = process
command = /bin/true
capabilities = cap_net_bind_service,cap_sys_admin
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.Capabilities != "cap_net_bind_service,cap_sys_admin" {
		t.Errorf("Capabilities: got %q", desc.Capabilities)
	}
}

func TestParseSecurebits(t *testing.T) {
	input := `type = process
command = /bin/true
securebits = noroot keep-caps
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.Securebits != "noroot keep-caps" {
		t.Errorf("Securebits: got %q", desc.Securebits)
	}
}

func TestExpandEnvVars(t *testing.T) {
	// Set test environment variables
	os.Setenv("SLINIT_TEST_VAR", "hello")
	os.Setenv("SLINIT_TEST_DIR", "/opt/myapp")
	defer os.Unsetenv("SLINIT_TEST_VAR")
	defer os.Unsetenv("SLINIT_TEST_DIR")

	tests := []struct {
		input    string
		expected string
	}{
		// No variables
		{"no vars here", "no vars here"},
		{"", ""},

		// Simple $VAR
		{"$SLINIT_TEST_VAR", "hello"},
		{"prefix-$SLINIT_TEST_VAR-suffix", "prefix-hello-suffix"},
		{"$SLINIT_TEST_DIR/bin/app", "/opt/myapp/bin/app"},

		// Braced ${VAR}
		{"${SLINIT_TEST_VAR}", "hello"},
		{"${SLINIT_TEST_VAR}World", "helloWorld"},
		{"${SLINIT_TEST_DIR}/bin", "/opt/myapp/bin"},

		// Escaped $$
		{"$$", "$"},
		{"cost: $$5", "cost: $5"},
		{"$$SLINIT_TEST_VAR", "$SLINIT_TEST_VAR"},

		// Unset variable → empty
		{"$SLINIT_UNSET_VAR", ""},
		{"${SLINIT_UNSET_VAR}", ""},

		// Multiple variables
		{"$SLINIT_TEST_DIR/$SLINIT_TEST_VAR", "/opt/myapp/hello"},

		// Trailing dollar
		{"path$", "path$"},

		// Dollar followed by non-var char
		{"$!foo", "$!foo"},

		// Unclosed brace
		{"${SLINIT_TEST_VAR", "${SLINIT_TEST_VAR"},
	}

	for _, tt := range tests {
		got := expandEnvVars(tt.input, nil)
		if got != tt.expected {
			t.Errorf("expandEnvVars(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

func TestExpandEnvVarsInParsedFields(t *testing.T) {
	os.Setenv("SLINIT_APP_DIR", "/opt/myapp")
	os.Setenv("SLINIT_LOG_DIR", "/var/log")
	defer os.Unsetenv("SLINIT_APP_DIR")
	defer os.Unsetenv("SLINIT_LOG_DIR")

	input := `type = process
command = $SLINIT_APP_DIR/bin/server --port 8080
stop-command = $SLINIT_APP_DIR/bin/server --stop
working-dir = ${SLINIT_APP_DIR}
logfile = $SLINIT_LOG_DIR/myapp.log
pid-file = $SLINIT_APP_DIR/run/app.pid
socket-listen = $SLINIT_APP_DIR/run/app.sock
env-file = ${SLINIT_APP_DIR}/env
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if desc.Command[0] != "/opt/myapp/bin/server" {
		t.Errorf("Command[0]: got %q, want %q", desc.Command[0], "/opt/myapp/bin/server")
	}
	if desc.StopCommand[0] != "/opt/myapp/bin/server" {
		t.Errorf("StopCommand[0]: got %q, want %q", desc.StopCommand[0], "/opt/myapp/bin/server")
	}
	if desc.WorkingDir != "/opt/myapp" {
		t.Errorf("WorkingDir: got %q, want %q", desc.WorkingDir, "/opt/myapp")
	}
	if desc.LogFile != "/var/log/myapp.log" {
		t.Errorf("LogFile: got %q, want %q", desc.LogFile, "/var/log/myapp.log")
	}
	if desc.PIDFile != "/opt/myapp/run/app.pid" {
		t.Errorf("PIDFile: got %q, want %q", desc.PIDFile, "/opt/myapp/run/app.pid")
	}
	if desc.SocketPath != "/opt/myapp/run/app.sock" {
		t.Errorf("SocketPath: got %q, want %q", desc.SocketPath, "/opt/myapp/run/app.sock")
	}
	if len(desc.EnvFiles) != 1 || desc.EnvFiles[0] != "/opt/myapp/env" {
		t.Errorf("EnvFiles: got %q, want %q", desc.EnvFiles, "/opt/myapp/env")
	}
}

func TestExpandEnvVarsDefault(t *testing.T) {
	// Test ${VAR:-default} and ${VAR:+alt} operators
	os.Setenv("SLINIT_TEST_SET", "value123")
	os.Unsetenv("SLINIT_TEST_UNSET")
	os.Setenv("SLINIT_TEST_EMPTY", "")
	defer os.Unsetenv("SLINIT_TEST_SET")
	defer os.Unsetenv("SLINIT_TEST_EMPTY")

	tests := []struct {
		input    string
		expected string
	}{
		// ${VAR:-default} — use default if unset or empty
		{"${SLINIT_TEST_SET:-fallback}", "value123"},
		{"${SLINIT_TEST_UNSET:-fallback}", "fallback"},
		{"${SLINIT_TEST_EMPTY:-fallback}", "fallback"},
		{"prefix-${SLINIT_TEST_UNSET:-/default/path}-suffix", "prefix-/default/path-suffix"},

		// ${VAR:+alt} — use alt if set and non-empty
		{"${SLINIT_TEST_SET:+alt}", "alt"},
		{"${SLINIT_TEST_UNSET:+alt}", ""},
		{"${SLINIT_TEST_EMPTY:+alt}", ""},
		{"pre-${SLINIT_TEST_SET:+YES}-post", "pre-YES-post"},
		{"pre-${SLINIT_TEST_UNSET:+YES}-post", "pre--post"},

		// Combined with plain vars
		{"$SLINIT_TEST_SET-${SLINIT_TEST_UNSET:-default}", "value123-default"},
	}

	for _, tt := range tests {
		got := expandEnvVars(tt.input, nil)
		if got != tt.expected {
			t.Errorf("expandEnvVars(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

func TestExpandEnvVarsNonColonOp(t *testing.T) {
	// Test ${VAR-default} and ${VAR+alt} (without colon) — check unset only, not empty
	os.Setenv("SLINIT_TEST_SET", "value123")
	os.Unsetenv("SLINIT_TEST_UNSET")
	os.Setenv("SLINIT_TEST_EMPTY", "")
	defer os.Unsetenv("SLINIT_TEST_SET")
	defer os.Unsetenv("SLINIT_TEST_EMPTY")

	tests := []struct {
		input    string
		expected string
	}{
		// ${VAR-default} — use default only if unset (empty is OK)
		{"${SLINIT_TEST_SET-fallback}", "value123"},
		{"${SLINIT_TEST_UNSET-fallback}", "fallback"},
		{"${SLINIT_TEST_EMPTY-fallback}", ""}, // empty is set, so no fallback
		{"pre-${SLINIT_TEST_UNSET-/path}-suf", "pre-/path-suf"},

		// ${VAR+alt} — use alt if set (even if empty)
		{"${SLINIT_TEST_SET+alt}", "alt"},
		{"${SLINIT_TEST_UNSET+alt}", ""},    // unset → no alt
		{"${SLINIT_TEST_EMPTY+alt}", "alt"}, // empty but set → alt
		{"pre-${SLINIT_TEST_EMPTY+YES}-post", "pre-YES-post"},
		{"pre-${SLINIT_TEST_UNSET+YES}-post", "pre--post"},

		// Mix colon and non-colon in same string
		{"${SLINIT_TEST_EMPTY:-C}/${SLINIT_TEST_EMPTY-N}", "C/"},
		{"${SLINIT_TEST_EMPTY:+C}/${SLINIT_TEST_EMPTY+N}", "/N"},
	}

	for _, tt := range tests {
		got := expandEnvVars(tt.input, nil)
		if got != tt.expected {
			t.Errorf("expandEnvVars(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

func TestExpandEnvVarsNonColonServiceArg(t *testing.T) {
	// Test ${1-default} and ${1+alt} with service argument
	arg := "myarg"

	tests := []struct {
		input    string
		arg      *string
		expected string
	}{
		{"${1-fallback}", &arg, "myarg"},
		{"${1-fallback}", nil, "fallback"},
		{"${1+alt}", &arg, "alt"},
		{"${1+alt}", nil, ""},
	}

	for _, tt := range tests {
		got := expandEnvVars(tt.input, tt.arg)
		if got != tt.expected {
			t.Errorf("expandEnvVars(%q, arg=%v) = %q, want %q", tt.input, tt.arg, got, tt.expected)
		}
	}
}

func TestCommandPlusEqual(t *testing.T) {
	input := `type = process
command = /usr/bin/myapp
command += --verbose
command += --config /etc/myapp.conf
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	expected := []string{"/usr/bin/myapp", "--verbose", "--config", "/etc/myapp.conf"}
	if len(desc.Command) != len(expected) {
		t.Fatalf("Command length: got %d, want %d; command=%v", len(desc.Command), len(expected), desc.Command)
	}
	for i, want := range expected {
		if desc.Command[i] != want {
			t.Errorf("Command[%d]: got %q, want %q", i, desc.Command[i], want)
		}
	}
}

func TestStopCommandPlusEqual(t *testing.T) {
	input := `type = process
command = /usr/bin/myapp
stop-command = /usr/bin/myapp --stop
stop-command += --graceful
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	expected := []string{"/usr/bin/myapp", "--stop", "--graceful"}
	if len(desc.StopCommand) != len(expected) {
		t.Fatalf("StopCommand length: got %d, want %d; cmd=%v", len(desc.StopCommand), len(expected), desc.StopCommand)
	}
	for i, want := range expected {
		if desc.StopCommand[i] != want {
			t.Errorf("StopCommand[%d]: got %q, want %q", i, desc.StopCommand[i], want)
		}
	}
}

func TestCommandPlusEqualReplace(t *testing.T) {
	// Verify that = after += replaces everything
	input := `type = process
command = /usr/bin/old
command += --flag
command = /usr/bin/new
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if len(desc.Command) != 1 || desc.Command[0] != "/usr/bin/new" {
		t.Errorf("Command after replace: got %v, want [/usr/bin/new]", desc.Command)
	}
}

func TestLoadOptionsExportPasswdVars(t *testing.T) {
	input := `type = process
command = /usr/bin/app
load-options = export-passwd-vars
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !desc.ExportPasswdVars {
		t.Error("ExportPasswdVars should be true")
	}
	if desc.ExportServiceName {
		t.Error("ExportServiceName should be false")
	}
}

func TestLoadOptionsExportServiceName(t *testing.T) {
	input := `type = process
command = /usr/bin/app
load-options = export-service-name
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !desc.ExportServiceName {
		t.Error("ExportServiceName should be true")
	}
	if desc.ExportPasswdVars {
		t.Error("ExportPasswdVars should be false")
	}
}

func TestLoadOptionsMultiple(t *testing.T) {
	input := `type = process
command = /usr/bin/app
load-options = export-passwd-vars export-service-name sub-vars
`
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !desc.ExportPasswdVars {
		t.Error("ExportPasswdVars should be true")
	}
	if !desc.ExportServiceName {
		t.Error("ExportServiceName should be true")
	}
}

func TestParseInittabSettings(t *testing.T) {
	input := `type = process
command = /sbin/getty 38400 tty1
inittab-id = 1
inittab-line = tty1
`
	desc, err := Parse(strings.NewReader(input), "getty", "test-file")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.InittabID != "1" {
		t.Errorf("InittabID: got %q, want %q", desc.InittabID, "1")
	}
	if desc.InittabLine != "tty1" {
		t.Errorf("InittabLine: got %q, want %q", desc.InittabLine, "tty1")
	}
}

// --- @include / @include-opt tests ---

func TestIncludeBasic(t *testing.T) {
	dir := t.TempDir()

	// Write included fragment
	fragPath := dir + "/common.conf"
	os.WriteFile(fragPath, []byte("description = included desc\n"), 0644)

	// Write main service file
	mainPath := dir + "/test-svc"
	mainContent := "type = internal\n@include " + fragPath + "\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	desc, err := Parse(f, "test-svc", mainPath)
	if err != nil {
		t.Fatalf("parse with include failed: %v", err)
	}
	if desc.Type != service.TypeInternal {
		t.Errorf("expected type Internal, got %v", desc.Type)
	}
	if desc.Description != "included desc" {
		t.Errorf("expected description 'included desc', got %q", desc.Description)
	}
}

func TestIncludeRelativePath(t *testing.T) {
	dir := t.TempDir()

	// Write fragment in same directory
	os.WriteFile(dir+"/extra.conf", []byte("description = relative include\n"), 0644)

	mainPath := dir + "/test-svc"
	mainContent := "type = internal\n@include extra.conf\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	desc, err := Parse(f, "test-svc", mainPath)
	if err != nil {
		t.Fatalf("parse with relative include failed: %v", err)
	}
	if desc.Description != "relative include" {
		t.Errorf("expected 'relative include', got %q", desc.Description)
	}
}

func TestIncludeOptMissing(t *testing.T) {
	dir := t.TempDir()

	mainPath := dir + "/test-svc"
	mainContent := "type = internal\n@include-opt /nonexistent/file.conf\ndescription = still works\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	desc, err := Parse(f, "test-svc", mainPath)
	if err != nil {
		t.Fatalf("parse with include-opt of missing file should not fail: %v", err)
	}
	if desc.Description != "still works" {
		t.Errorf("expected 'still works', got %q", desc.Description)
	}
}

func TestIncludeMissingFails(t *testing.T) {
	dir := t.TempDir()

	mainPath := dir + "/test-svc"
	mainContent := "type = internal\n@include /nonexistent/file.conf\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	_, err := Parse(f, "test-svc", mainPath)
	if err == nil {
		t.Fatal("expected error for missing include file, got nil")
	}
}

func TestIncludeNested(t *testing.T) {
	dir := t.TempDir()

	os.WriteFile(dir+"/level2.conf", []byte("description = deep\n"), 0644)
	os.WriteFile(dir+"/level1.conf", []byte("@include "+dir+"/level2.conf\n"), 0644)

	mainPath := dir + "/test-svc"
	mainContent := "type = internal\n@include " + dir + "/level1.conf\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	desc, err := Parse(f, "test-svc", mainPath)
	if err != nil {
		t.Fatalf("nested include failed: %v", err)
	}
	if desc.Description != "deep" {
		t.Errorf("expected 'deep', got %q", desc.Description)
	}
}

// TestIncludeFileBudget: depth is capped, but each file may include the
// next several times, so the work grows as k^depth (k=4 took about a
// second, under the loader lock). The total number of includes is capped.
func TestIncludeFileBudget(t *testing.T) {
	dir := t.TempDir()
	// Level i includes level i+1 three times: 3+9+...+729 = 1092 includes.
	os.WriteFile(filepath.Join(dir, "l6.conf"), []byte("description = leaf\n"), 0644)
	for i := 5; i >= 0; i-- {
		next := fmt.Sprintf("@include l%d.conf\n", i+1)
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("l%d.conf", i)), []byte(strings.Repeat(next, 3)), 0644)
	}
	mainPath := filepath.Join(dir, "svc")
	parse := func(content string) error {
		os.WriteFile(mainPath, []byte(content), 0644)
		f, err := os.Open(mainPath)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		_, err = Parse(f, "svc", mainPath)
		return err
	}

	if err := parse("type = internal\n@include l0.conf\n"); err == nil || !strings.Contains(err.Error(), "includes") {
		t.Fatalf("1092 includes: err = %v, want the include budget error", err)
	}
	// 1 + 3 + 9 + 27 + 81 = 121 includes stays within it.
	if err := parse("type = internal\n@include l2.conf\n"); err != nil {
		t.Fatalf("121 includes: %v", err)
	}
}

func TestIncludeDepthLimit(t *testing.T) {
	dir := t.TempDir()

	// Create chain: file0 -> file1 -> ... -> file11 (exceeds maxIncludeDepth=10)
	for i := 11; i > 0; i-- {
		next := dir + "/" + strings.Replace("fileN", "N", string(rune('a'+i)), 1) + ".conf"
		content := "@include " + next + "\n"
		if i == 11 {
			content = "description = unreachable\n"
		}
		os.WriteFile(dir+"/"+strings.Replace("fileN", "N", string(rune('a'+i-1)), 1)+".conf", []byte(content), 0644)
	}
	os.WriteFile(dir+"/filel.conf", []byte("description = unreachable\n"), 0644)

	// Simpler approach: create a circular include
	os.WriteFile(dir+"/circ-a.conf", []byte("@include "+dir+"/circ-b.conf\n"), 0644)
	os.WriteFile(dir+"/circ-b.conf", []byte("@include "+dir+"/circ-a.conf\n"), 0644)

	mainPath := dir + "/test-svc"
	mainContent := "type = internal\n@include " + dir + "/circ-a.conf\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	_, err := Parse(f, "test-svc", mainPath)
	if err == nil {
		t.Fatal("expected error for circular include, got nil")
	}
	if !strings.Contains(err.Error(), "nesting depth") {
		t.Errorf("expected depth limit error, got: %v", err)
	}
}

func TestIncludeOverride(t *testing.T) {
	dir := t.TempDir()

	os.WriteFile(dir+"/override.conf", []byte("description = overridden\n"), 0644)

	mainPath := dir + "/test-svc"
	mainContent := "type = internal\ndescription = original\n@include " + dir + "/override.conf\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	desc, err := Parse(f, "test-svc", mainPath)
	if err != nil {
		t.Fatalf("include override failed: %v", err)
	}
	if desc.Description != "overridden" {
		t.Errorf("expected 'overridden', got %q", desc.Description)
	}
}

func TestIncludeAdditive(t *testing.T) {
	dir := t.TempDir()

	os.WriteFile(dir+"/deps.conf", []byte("depends-on: extra-dep\n"), 0644)

	mainPath := dir + "/test-svc"
	mainContent := "type = internal\ndepends-on: main-dep\n@include " + dir + "/deps.conf\n"
	os.WriteFile(mainPath, []byte(mainContent), 0644)

	f, _ := os.Open(mainPath)
	defer f.Close()

	desc, err := Parse(f, "test-svc", mainPath)
	if err != nil {
		t.Fatalf("include additive failed: %v", err)
	}
	if len(desc.DependsOn) != 2 {
		t.Fatalf("expected 2 deps, got %d: %v", len(desc.DependsOn), desc.DependsOn)
	}
	if desc.DependsOn[0] != "main-dep" || desc.DependsOn[1] != "extra-dep" {
		t.Errorf("unexpected deps: %v", desc.DependsOn)
	}
}

func TestUnknownDirective(t *testing.T) {
	input := "type = internal\n@unknown stuff\n"
	_, err := Parse(strings.NewReader(input), "test", "test-file")
	if err == nil {
		t.Fatal("expected error for unknown directive")
	}
}

func TestWordSplitExpansion(t *testing.T) {
	os.Setenv("WSPLIT_ARGS", "arg1 arg2  arg3")
	os.Setenv("WSPLIT_EMPTY", "")
	os.Setenv("WSPLIT_SINGLE", "one")
	defer os.Unsetenv("WSPLIT_ARGS")
	defer os.Unsetenv("WSPLIT_EMPTY")
	defer os.Unsetenv("WSPLIT_SINGLE")

	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			"basic word-split",
			"type = process\ncommand = /bin/test $/WSPLIT_ARGS\n",
			[]string{"/bin/test", "arg1", "arg2", "arg3"},
		},
		{
			"word-split with braces",
			"type = process\ncommand = /bin/test $/{WSPLIT_ARGS}\n",
			[]string{"/bin/test", "arg1", "arg2", "arg3"},
		},
		{
			"word-split empty collapses",
			"type = process\ncommand = /bin/test $/WSPLIT_EMPTY foo\n",
			[]string{"/bin/test", "foo"},
		},
		{
			"word-split single value",
			"type = process\ncommand = /bin/test $/WSPLIT_SINGLE\n",
			[]string{"/bin/test", "one"},
		},
		{
			"non-split preserves spaces as one arg",
			"type = process\ncommand = /bin/test \"$WSPLIT_ARGS\"\n",
			[]string{"/bin/test", "arg1 arg2  arg3"},
		},
		{
			"mixed split and non-split",
			"type = process\ncommand = /bin/test prefix$/WSPLIT_ARGS suffix\n",
			[]string{"/bin/test", "prefixarg1", "arg2", "arg3", "suffix"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desc, err := Parse(strings.NewReader(tt.input), "test", "test-file")
			if err != nil {
				t.Fatalf("parse error: %v", err)
			}
			if len(desc.Command) != len(tt.expected) {
				t.Fatalf("command args: got %v, want %v", desc.Command, tt.expected)
			}
			for i, want := range tt.expected {
				if desc.Command[i] != want {
					t.Errorf("arg[%d]: got %q, want %q", i, desc.Command[i], want)
				}
			}
		})
	}
}

func TestMetaDirectiveIgnored(t *testing.T) {
	input := "type = internal\n@meta enable-via foo\n@meta\ncommand = /bin/true\n"
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("@meta should be silently ignored: %v", err)
	}
	if desc.Type != service.TypeInternal {
		t.Fatalf("expected internal, got %v", desc.Type)
	}
	// enable-via should be parsed
	if desc.EnableVia != "foo" {
		t.Fatalf("expected EnableVia='foo', got %q", desc.EnableVia)
	}
}

func TestMetaEnableViaEmpty(t *testing.T) {
	input := "type = internal\n@meta unknown-directive bar\ncommand = /bin/true\n"
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("unknown @meta should be silently ignored: %v", err)
	}
	if desc.EnableVia != "" {
		t.Fatalf("expected empty EnableVia, got %q", desc.EnableVia)
	}
}

func TestServiceArgSubstitution(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		arg      string
		expected []string // expected Command
	}{
		{
			"basic $1 substitution",
			"type = process\ncommand = /bin/echo $1\n",
			"hello",
			[]string{"/bin/echo", "hello"},
		},
		{
			"${1} substitution",
			"type = process\ncommand = /bin/echo ${1}\n",
			"world",
			[]string{"/bin/echo", "world"},
		},
		{
			"$1 in middle of word",
			"type = process\ncommand = /bin/test prefix$1suffix\n",
			"mid",
			[]string{"/bin/test", "prefixmidsuffix"},
		},
		{
			"${1:-default} with arg",
			"type = process\ncommand = /bin/echo ${1:-fallback}\n",
			"actual",
			[]string{"/bin/echo", "actual"},
		},
		{
			"${1:-default} without arg value (empty)",
			"type = process\ncommand = /bin/echo ${1:-fallback}\n",
			"",
			[]string{"/bin/echo", "fallback"},
		},
		{
			"${1:+alt} with arg",
			"type = process\ncommand = /bin/echo ${1:+present}\n",
			"something",
			[]string{"/bin/echo", "present"},
		},
		{
			"${1:+alt} with empty arg",
			"type = process\ncommand = /bin/echo ${1:+present}\n",
			"",
			[]string{"/bin/echo"},
		},
		{
			"$/1 word-split",
			"type = process\ncommand = /bin/test $/1\n",
			"arg1 arg2 arg3",
			[]string{"/bin/test", "arg1", "arg2", "arg3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desc, err := ParseWithArg(strings.NewReader(tt.input), "test@"+tt.arg, "test-file", tt.arg)
			if err != nil {
				t.Fatalf("parse error: %v", err)
			}
			if len(desc.Command) != len(tt.expected) {
				t.Fatalf("command: got %v, want %v", desc.Command, tt.expected)
			}
			for i, want := range tt.expected {
				if desc.Command[i] != want {
					t.Errorf("arg[%d]: got %q, want %q", i, desc.Command[i], want)
				}
			}
		})
	}
}

func TestServiceArgInDependencies(t *testing.T) {
	input := "type = process\ncommand = /bin/true\ndepends-on : base-$1\nwaits-for : opt-${1}\n"
	desc, err := ParseWithArg(strings.NewReader(input), "svc@myarg", "test-file", "myarg")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if len(desc.DependsOn) != 1 || desc.DependsOn[0] != "base-myarg" {
		t.Errorf("depends-on: got %v, want [base-myarg]", desc.DependsOn)
	}
	if len(desc.WaitsFor) != 1 || desc.WaitsFor[0] != "opt-myarg" {
		t.Errorf("waits-for: got %v, want [opt-myarg]", desc.WaitsFor)
	}
}

func TestServiceArgNoArgNil(t *testing.T) {
	// Without arg, $1 expands to empty string
	input := "type = process\ncommand = /bin/echo $1\n"
	desc, err := Parse(strings.NewReader(input), "test", "test-file")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if len(desc.Command) != 1 || desc.Command[0] != "/bin/echo" {
		t.Errorf("command: got %v, want [/bin/echo]", desc.Command)
	}
}

func TestTemplateLoaderNameSplit(t *testing.T) {
	// Test that findAndParse splits name@arg and looks for base name file
	dir := t.TempDir()
	// Create a template service file with base name "mysvc"
	content := "type = process\ncommand = /bin/run $1\n"
	if err := os.WriteFile(dir+"/mysvc", []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	set := service.NewServiceSet(nil)
	loader := NewDirLoader(set, []string{dir})

	desc, _, err := loader.findAndParse("mysvc@instance1")
	if err != nil {
		t.Fatalf("findAndParse failed: %v", err)
	}
	if desc.Name != "mysvc@instance1" {
		t.Errorf("name: got %q, want 'mysvc@instance1'", desc.Name)
	}
	if len(desc.Command) != 2 || desc.Command[1] != "instance1" {
		t.Errorf("command: got %v, want [/bin/run instance1]", desc.Command)
	}
}

func TestParseCronSettings(t *testing.T) {
	input := `
type = process
command = /bin/mydaemon
cron-command = /usr/bin/cleanup --all
cron-interval = 5m
cron-delay = 30s
cron-on-error = stop
`
	desc, err := Parse(strings.NewReader(input), "cron-svc", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(desc.CronCommand) != 2 || desc.CronCommand[0] != "/usr/bin/cleanup" {
		t.Errorf("CronCommand = %v, want [/usr/bin/cleanup --all]", desc.CronCommand)
	}
	if desc.CronInterval.Minutes() != 5 {
		t.Errorf("CronInterval = %v, want 5m", desc.CronInterval)
	}
	if desc.CronDelay.Seconds() != 30 {
		t.Errorf("CronDelay = %v, want 30s", desc.CronDelay)
	}
	if desc.CronOnError != "stop" {
		t.Errorf("CronOnError = %q, want %q", desc.CronOnError, "stop")
	}
}

func TestParseCronIntervalSeconds(t *testing.T) {
	input := `
type = process
command = /bin/mydaemon
cron-command = /usr/bin/task
cron-interval = 300
`
	desc, err := Parse(strings.NewReader(input), "cron-sec", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.CronInterval.Seconds() != 300 {
		t.Errorf("CronInterval = %v, want 300s", desc.CronInterval)
	}
}

func TestParseCronOnErrorInvalid(t *testing.T) {
	input := `
type = process
command = /bin/mydaemon
cron-on-error = restart
`
	_, err := Parse(strings.NewReader(input), "bad-cron", "test-file")
	if err == nil {
		t.Fatal("expected error for invalid cron-on-error")
	}
}

func TestParseCronCommandAppend(t *testing.T) {
	input := `
type = process
command = /bin/mydaemon
cron-command = /usr/bin/task
cron-command += --verbose
`
	desc, err := Parse(strings.NewReader(input), "append-cron", "test-file")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(desc.CronCommand) != 2 || desc.CronCommand[1] != "--verbose" {
		t.Errorf("CronCommand = %v, want [/usr/bin/task --verbose]", desc.CronCommand)
	}
}

func TestParseVTTYSettings(t *testing.T) {
	input := `type = process
command = /bin/myapp
vtty = true
vtty-scrollback = 131072
`
	desc, err := Parse(strings.NewReader(input), "vtty-svc", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if !desc.VTTYEnabled {
		t.Error("expected VTTYEnabled = true")
	}
	if desc.VTTYScrollback != 131072 {
		t.Errorf("expected VTTYScrollback = 131072, got %d", desc.VTTYScrollback)
	}
}

func TestParseVTTYDefault(t *testing.T) {
	input := `type = process
command = /bin/myapp
vtty = true
`
	desc, err := Parse(strings.NewReader(input), "vtty-def", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if !desc.VTTYEnabled {
		t.Error("expected VTTYEnabled = true")
	}
	if desc.VTTYScrollback != 0 {
		t.Errorf("expected default VTTYScrollback = 0 (uses built-in default), got %d", desc.VTTYScrollback)
	}
}

func TestParseNamespaceAll(t *testing.T) {
	input := `type = process
command = /bin/isolated
namespace-pid = true
namespace-mount = yes
namespace-net = true
namespace-uts = yes
namespace-ipc = true
namespace-user = yes
namespace-cgroup = true
`
	desc, err := Parse(strings.NewReader(input), "ns-all", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	checks := []struct {
		name string
		got  bool
	}{
		{"NamespacePID", desc.NamespacePID},
		{"NamespaceMount", desc.NamespaceMount},
		{"NamespaceNet", desc.NamespaceNet},
		{"NamespaceUTS", desc.NamespaceUTS},
		{"NamespaceIPC", desc.NamespaceIPC},
		{"NamespaceUser", desc.NamespaceUser},
		{"NamespaceCgroup", desc.NamespaceCgroup},
	}
	for _, c := range checks {
		if !c.got {
			t.Errorf("expected %s = true", c.name)
		}
	}
}

func TestParseNamespacePartial(t *testing.T) {
	input := `type = process
command = /bin/app
namespace-pid = true
namespace-mount = true
`
	desc, err := Parse(strings.NewReader(input), "ns-partial", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if !desc.NamespacePID {
		t.Error("expected NamespacePID = true")
	}
	if !desc.NamespaceMount {
		t.Error("expected NamespaceMount = true")
	}
	if desc.NamespaceNet {
		t.Error("expected NamespaceNet = false")
	}
	if desc.NamespaceUser {
		t.Error("expected NamespaceUser = false")
	}
}

func TestParseNamespaceDisabled(t *testing.T) {
	input := `type = process
command = /bin/app
namespace-pid = false
`
	desc, err := Parse(strings.NewReader(input), "ns-off", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if desc.NamespacePID {
		t.Error("expected NamespacePID = false")
	}
}

func TestParseIDMappingValid(t *testing.T) {
	m, err := ParseIDMapping("0:1000:65536")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.ContainerID != 0 || m.HostID != 1000 || m.Size != 65536 {
		t.Errorf("got %+v, want {0 1000 65536}", m)
	}
}

func TestParseIDMappingHighest(t *testing.T) {
	for _, s := range []string{"0:0:4294967295", "0:4294967294:1", "4294967294:0:1"} {
		if _, err := ParseIDMapping(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

func TestParseIDMappingSpaces(t *testing.T) {
	m, err := ParseIDMapping(" 0 : 500 : 1 ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.ContainerID != 0 || m.HostID != 500 || m.Size != 1 {
		t.Errorf("got %+v", m)
	}
}

func TestParseIDMappingInvalid(t *testing.T) {
	tests := []string{
		"",
		"0:1000",
		"0:1000:0",                 // size must be > 0
		"-1:1000:1",                // negative container id
		"abc:1000:1",               // non-numeric
		"0:4294967296:1",           // the kernel's 0
		"0:4294967295:1",           // -1
		"4294967296:1000:1",        // inside as well
		"0:1000:4294967295",        // past the end, outside
		"1:0:4294967295",           // past the end, inside
		"0:0:18446744073709551615", // no number here
		"0:1:9223372036854775807",  // start + size overflows
		"0:1000:1:extra",           // too many parts (SplitN limits to 3, so "1:extra" fails Atoi)
	}
	for _, s := range tests {
		if _, err := ParseIDMapping(s); err == nil {
			t.Errorf("ParseIDMapping(%q) should fail", s)
		}
	}
}

func TestParseNamespaceUidGidMap(t *testing.T) {
	input := `type = process
command = /bin/app
namespace-user = true
namespace-uid-map = 0:1000:65536
namespace-gid-map = 0:1000:65536
`
	desc, err := Parse(strings.NewReader(input), "ns-map", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(desc.NamespaceUidMap) != 1 {
		t.Fatalf("expected 1 uid map, got %d", len(desc.NamespaceUidMap))
	}
	if desc.NamespaceUidMap[0].HostID != 1000 {
		t.Errorf("uid map host id = %d, want 1000", desc.NamespaceUidMap[0].HostID)
	}
	if len(desc.NamespaceGidMap) != 1 {
		t.Fatalf("expected 1 gid map, got %d", len(desc.NamespaceGidMap))
	}
	if desc.NamespaceGidMap[0].Size != 65536 {
		t.Errorf("gid map size = %d, want 65536", desc.NamespaceGidMap[0].Size)
	}
}

func TestParseNamespaceUidMapAppend(t *testing.T) {
	input := `type = process
command = /bin/app
namespace-user = true
namespace-uid-map = 0:1000:1
namespace-uid-map += 1:2000:100
`
	desc, err := Parse(strings.NewReader(input), "ns-map-multi", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(desc.NamespaceUidMap) != 2 {
		t.Fatalf("expected 2 uid maps, got %d", len(desc.NamespaceUidMap))
	}
	if desc.NamespaceUidMap[0].ContainerID != 0 || desc.NamespaceUidMap[0].HostID != 1000 {
		t.Errorf("first map: %+v", desc.NamespaceUidMap[0])
	}
	if desc.NamespaceUidMap[1].ContainerID != 1 || desc.NamespaceUidMap[1].HostID != 2000 {
		t.Errorf("second map: %+v", desc.NamespaceUidMap[1])
	}
}

func TestParseKeyword(t *testing.T) {
	input := `type = process
command = /bin/app
keyword -docker -lxc -podman
`
	desc, err := Parse(strings.NewReader(input), "kw-svc", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(desc.Keywords) != 3 {
		t.Fatalf("expected 3 keywords, got %d: %v", len(desc.Keywords), desc.Keywords)
	}
	want := []string{"-docker", "-lxc", "-podman"}
	for i, kw := range want {
		if desc.Keywords[i] != kw {
			t.Errorf("keyword[%d] = %q, want %q", i, desc.Keywords[i], kw)
		}
	}
}

func TestParseKeywordMultipleLines(t *testing.T) {
	input := `type = process
command = /bin/app
keyword -docker -lxc
keyword -wsl -xenu
`
	desc, err := Parse(strings.NewReader(input), "kw-multi", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(desc.Keywords) != 4 {
		t.Fatalf("expected 4 keywords, got %d: %v", len(desc.Keywords), desc.Keywords)
	}
}

func TestParseKeywordWithEquals(t *testing.T) {
	input := `type = process
command = /bin/app
keyword = -docker -wsl
`
	desc, err := Parse(strings.NewReader(input), "kw-eq", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(desc.Keywords) != 2 {
		t.Fatalf("expected 2 keywords, got %d: %v", len(desc.Keywords), desc.Keywords)
	}
	if desc.Keywords[0] != "-docker" || desc.Keywords[1] != "-wsl" {
		t.Errorf("unexpected keywords: %v", desc.Keywords)
	}
}

func TestParseKeywordEmpty(t *testing.T) {
	input := `type = process
command = /bin/app
`
	desc, err := Parse(strings.NewReader(input), "no-kw", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(desc.Keywords) != 0 {
		t.Errorf("expected 0 keywords, got %d", len(desc.Keywords))
	}
}

func TestParseHealthCheckSettings(t *testing.T) {
	input := `type = process
command = /usr/bin/myapp
healthcheck-command = /usr/bin/curl -sf http://localhost:8080/health
healthcheck-interval = 30
healthcheck-delay = 10
healthcheck-max-failures = 5
unhealthy-command = /usr/local/bin/notify-unhealthy
`
	desc, err := Parse(strings.NewReader(input), "hc-svc", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(desc.HealthCheckCommand) == 0 {
		t.Fatal("expected healthcheck-command to be set")
	}
	if desc.HealthCheckCommand[0] != "/usr/bin/curl" {
		t.Errorf("healthcheck-command[0] = %q, want /usr/bin/curl", desc.HealthCheckCommand[0])
	}
	if desc.HealthCheckInterval != 30*time.Second {
		t.Errorf("healthcheck-interval = %v, want 30s", desc.HealthCheckInterval)
	}
	if desc.HealthCheckDelay != 10*time.Second {
		t.Errorf("healthcheck-delay = %v, want 10s", desc.HealthCheckDelay)
	}
	if desc.HealthCheckMaxFail != 5 {
		t.Errorf("healthcheck-max-failures = %d, want 5", desc.HealthCheckMaxFail)
	}
	if len(desc.UnhealthyCommand) == 0 || desc.UnhealthyCommand[0] != "/usr/local/bin/notify-unhealthy" {
		t.Errorf("unhealthy-command = %v", desc.UnhealthyCommand)
	}
}

func TestParseHealthCheckDuration(t *testing.T) {
	input := `type = process
command = /bin/app
healthcheck-command = /bin/true
healthcheck-interval = 5s
healthcheck-delay = 1m
`
	desc, err := Parse(strings.NewReader(input), "hc-dur", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if desc.HealthCheckInterval != 5*time.Second {
		t.Errorf("interval = %v, want 5s", desc.HealthCheckInterval)
	}
	if desc.HealthCheckDelay != time.Minute {
		t.Errorf("delay = %v, want 1m", desc.HealthCheckDelay)
	}
}

func TestParseRestartBackoff(t *testing.T) {
	input := `type = process
command = /bin/app
restart-delay = 500
restart-delay-step = 2s
restart-delay-cap = 30s
`
	desc, err := Parse(strings.NewReader(input), "bo-svc", "test")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if desc.RestartDelay != 500*time.Second {
		t.Errorf("restart-delay = %v, want 500s", desc.RestartDelay)
	}
	if desc.RestartDelayStep != 2*time.Second {
		t.Errorf("restart-delay-step = %v, want 2s", desc.RestartDelayStep)
	}
	if desc.RestartDelayCap != 30*time.Second {
		t.Errorf("restart-delay-cap = %v, want 30s", desc.RestartDelayCap)
	}
}

func TestParseRestartBackoffNegativeRejected(t *testing.T) {
	input := `type = process
command = /bin/app
restart-delay-step = -1
`
	_, err := Parse(strings.NewReader(input), "bo-neg", "test")
	if err == nil {
		t.Fatal("expected error for negative restart-delay-step, got nil")
	}
}

// TestParseUpstartMetadata exercises author/version/usage stanzas.
// They are informational only — must round-trip through the parser
// onto ServiceDescription and not affect any other field.
func TestParseUpstartMetadata(t *testing.T) {
	input := `
type = internal
description = stub
author = Jane Doe <jane@example.com>
version = 1.2.3-rc1
usage = mysvc [--flag]
`
	desc, err := Parse(strings.NewReader(input), "meta", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.Author != "Jane Doe <jane@example.com>" {
		t.Errorf("Author = %q", desc.Author)
	}
	if desc.Version != "1.2.3-rc1" {
		t.Errorf("Version = %q", desc.Version)
	}
	if desc.Usage != "mysvc [--flag]" {
		t.Errorf("Usage = %q", desc.Usage)
	}
}

// TestParseLogMaxLineLength exercises the svlogd -l analogue: a
// positive integer round-trips, and a value below the safety floor
// (16 bytes) is rejected at parse time.
func TestParseLogMaxLineLength(t *testing.T) {
	input := `
type = process
command = /bin/true
log-max-line-length = 256
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.LogMaxLineLength != 256 {
		t.Errorf("LogMaxLineLength = %d, want 256", desc.LogMaxLineLength)
	}
}

// TestParseLogMaxLineLengthRejectsInvalid guards against zero,
// negative, sub-16 (mostly-marker lines), and non-numeric values.
func TestParseLogMaxLineLengthRejectsInvalid(t *testing.T) {
	for _, val := range []string{"0", "-1", "10", "abc"} {
		input := "type = process\ncommand = /bin/true\nlog-max-line-length = " + val + "\n"
		_, err := Parse(strings.NewReader(input), "svc", "test")
		if err == nil {
			t.Errorf("log-max-line-length=%q: expected error, got nil", val)
		}
	}
}

// TestParseLogReadBufferSize covers svlogd -b: positive int inside
// the [512..1MB] envelope round-trips through ServiceDescription.
func TestParseLogReadBufferSize(t *testing.T) {
	input := `
type = process
command = /bin/true
log-read-buffer-size = 16384
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.LogReadBufferSize != 16384 {
		t.Errorf("LogReadBufferSize = %d, want 16384", desc.LogReadBufferSize)
	}
}

// TestParseLogReadBufferSizeRejectsInvalid enforces the safety
// envelope at load time — non-positive values, values below 512, and
// values above 1 MB all must fail.
func TestParseLogReadBufferSizeRejectsInvalid(t *testing.T) {
	cases := []struct {
		name, val string
	}{
		{"zero", "0"},
		{"negative", "-1"},
		{"below-floor", "128"},
		{"above-cap", "2097152"},
		{"non-numeric", "big"},
	}
	for _, c := range cases {
		input := "type = process\ncommand = /bin/true\nlog-read-buffer-size = " + c.val + "\n"
		_, err := Parse(strings.NewReader(input), "svc", "test")
		if err == nil {
			t.Errorf("%s (%s): expected error, got nil", c.name, c.val)
		}
	}
}

// TestParseLogForwardUDP round-trips the svlogd u/U analogue: a
// valid host:port destination plus format/facility/tag knobs.
func TestParseLogForwardUDP(t *testing.T) {
	input := `
type = process
command = /bin/true
log-forward-udp = 10.0.0.5:514
log-forward-format = rfc5424
log-forward-facility = local2
log-forward-tag = myapp
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.LogForwardUDP != "10.0.0.5:514" {
		t.Errorf("LogForwardUDP = %q", desc.LogForwardUDP)
	}
	if desc.LogForwardFormat != "rfc5424" {
		t.Errorf("LogForwardFormat = %q", desc.LogForwardFormat)
	}
	if desc.LogForwardFacility != "local2" {
		t.Errorf("LogForwardFacility = %q", desc.LogForwardFacility)
	}
	if desc.LogForwardTag != "myapp" {
		t.Errorf("LogForwardTag = %q", desc.LogForwardTag)
	}
	if SyslogFacilityCode("local2") != 18 {
		t.Errorf("facility lookup broken; local2 → %d, want 18", SyslogFacilityCode("local2"))
	}
}

// TestParseLogForwardUDPRejectsInvalid catches operator mistakes at
// load time: unparseable host:port, unknown format, unknown facility.
func TestParseLogForwardUDPRejectsInvalid(t *testing.T) {
	cases := []struct {
		name, snippet string
	}{
		{"bad-host-port", "log-forward-udp = not-a-thing\n"},
		{"unknown-format", "log-forward-format = rfc1234\n"},
		{"unknown-facility", "log-forward-facility = pretend0\n"},
		{"empty-tag", "log-forward-tag = \n"},
	}
	for _, c := range cases {
		input := "type = process\ncommand = /bin/true\n" + c.snippet
		if _, err := Parse(strings.NewReader(input), "svc", "test"); err == nil {
			t.Errorf("%s: expected error, got nil", c.name)
		}
	}
}

// TestParseProfileCSV covers the "profile = a,b,c" form: a single-
// line list of comma-separated tags round-trips into ServiceDescription
// with whitespace preserved trimmed.
func TestParseProfileCSV(t *testing.T) {
	input := `
type = process
command = /bin/true
profile = prod, rescue,  batch
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"prod", "rescue", "batch"}
	if len(desc.Profiles) != len(want) {
		t.Fatalf("Profiles = %v, want %v", desc.Profiles, want)
	}
	for i, w := range want {
		if desc.Profiles[i] != w {
			t.Errorf("Profiles[%d] = %q, want %q", i, desc.Profiles[i], w)
		}
	}
}

// TestParseProfileAppend covers the "profile += X" form which lets
// overlay files add profile tags without overwriting the base list.
func TestParseProfileAppend(t *testing.T) {
	input := `
type = process
command = /bin/true
profile = prod
profile += rescue
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"prod", "rescue"}
	if len(desc.Profiles) != len(want) {
		t.Fatalf("Profiles = %v, want %v", desc.Profiles, want)
	}
}

// TestParseLogMinFiles verifies svlogd Nmin round-trip and the
// min < max invariant enforced at parse time.
func TestParseLogMinFiles(t *testing.T) {
	input := `
type = process
command = /bin/true
logfile = /var/log/svc.log
logfile-max-files = 20
logfile-min-files = 5
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.LogMinFiles != 5 {
		t.Errorf("LogMinFiles = %d, want 5", desc.LogMinFiles)
	}
}

// TestParseLogMinFilesRejectsInvalid covers zero / negative /
// non-numeric values plus the min >= max misconfiguration.
func TestParseLogMinFilesRejectsInvalid(t *testing.T) {
	cases := []struct {
		name, input string
	}{
		{"zero", "type = process\ncommand = /bin/true\nlogfile-min-files = 0\n"},
		{"negative", "type = process\ncommand = /bin/true\nlogfile-min-files = -3\n"},
		{"non-numeric", "type = process\ncommand = /bin/true\nlogfile-min-files = many\n"},
		{"min>=max", "type = process\ncommand = /bin/true\nlogfile-max-files = 5\nlogfile-min-files = 5\n"},
		{"min>max", "type = process\ncommand = /bin/true\nlogfile-max-files = 5\nlogfile-min-files = 8\n"},
	}
	for _, c := range cases {
		_, err := Parse(strings.NewReader(c.input), "svc", "test")
		if err == nil {
			t.Errorf("%s: expected error, got nil", c.name)
		}
	}
}

// TestParseLogTimestamp covers svlogd -t/-tt/-ttt: three named modes
// plus an explicit-off value all round-trip through ServiceDescription.
func TestParseLogTimestamp(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"tai64n", "tai64n"},
		{"human", "human"},
		{"iso8601", "iso8601"},
		{"off", ""},
	}
	for _, c := range cases {
		input := "type = process\ncommand = /bin/true\nlog-timestamp = " + c.in + "\n"
		desc, err := Parse(strings.NewReader(input), "svc", "test")
		if err != nil {
			t.Errorf("log-timestamp=%q: unexpected error: %v", c.in, err)
			continue
		}
		if desc.LogTimestamp != c.want {
			t.Errorf("log-timestamp=%q: LogTimestamp = %q, want %q", c.in, desc.LogTimestamp, c.want)
		}
	}
}

// TestParseLogTimestampRejectsUnknown guards against silent no-ops if
// the operator misspells a mode.
func TestParseLogTimestampRejectsUnknown(t *testing.T) {
	input := "type = process\ncommand = /bin/true\nlog-timestamp = rfc3339\n"
	_, err := Parse(strings.NewReader(input), "svc", "test")
	if err == nil {
		t.Fatal("expected error for unknown timestamp mode, got nil")
	}
}

// TestParseLogLinePrefix round-trips the p<prefix> analogue.
func TestParseLogLinePrefix(t *testing.T) {
	input := "type = process\ncommand = /bin/true\nlog-line-prefix = tenant42\n"
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.LogLinePrefix != "tenant42" {
		t.Errorf("LogLinePrefix = %q, want %q", desc.LogLinePrefix, "tenant42")
	}
}

// TestParseSharedLoggerLossy exercises the svlogd -L analogue on a
// logger sink: shared-logger-lossy is a bool; shared-logger-queue-size
// is a positive int; both round-trip through ServiceDescription.
func TestParseSharedLoggerLossy(t *testing.T) {
	input := `
type = process
command = /usr/bin/svlogd /var/log/mux
shared-logger-lossy = yes
shared-logger-queue-size = 256
`
	desc, err := Parse(strings.NewReader(input), "logger", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !desc.SharedLoggerLossy {
		t.Errorf("SharedLoggerLossy = false, want true")
	}
	if desc.SharedLoggerQueueSize != 256 {
		t.Errorf("SharedLoggerQueueSize = %d, want 256", desc.SharedLoggerQueueSize)
	}
}

// TestParseSharedLoggerLossyRejectsInvalid guards against negative or
// zero queue sizes — a 0-sized channel would be unbuffered and defeat
// the lossy design (every write would block).
func TestParseSharedLoggerLossyRejectsInvalid(t *testing.T) {
	for _, val := range []string{"0", "-1", "abc"} {
		input := "type = process\ncommand = /bin/true\nshared-logger-queue-size = " + val + "\n"
		_, err := Parse(strings.NewReader(input), "svc", "test")
		if err == nil {
			t.Errorf("shared-logger-queue-size=%q: expected error, got nil", val)
		}
	}
}

// TestParseLogBufferSizesBounded: both sizes are allocated up front at
// service start (make([]byte, 0, n) and make(chan []byte, n)). A huge value
// loaded fine and then panicked PID 1 with "makeslice: cap out of range"
// when the service started.
func TestParseLogBufferSizesBounded(t *testing.T) {
	for _, tc := range []struct {
		line string
		ok   bool
	}{
		{"log-buffer-size = 67108864", true},
		{"log-buffer-size = 67108865", false},
		{"log-buffer-size = 4611686018427387904", false},
		{"shared-logger-queue-size = 1048576", true},
		{"shared-logger-queue-size = 1048577", false},
		{"shared-logger-queue-size = 4611686018427387904", false},
	} {
		input := "type = process\ncommand = /bin/true\n" + tc.line + "\n"
		_, err := Parse(strings.NewReader(input), "svc", "test")
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", tc.line, err, tc.ok)
		}
	}
}

// TestParseLogSanitize exercises the svlogd -r / -R analogues.
// log-sanitize sets the replacement char; log-sanitize-extra adds
// bytes on top of the default control-char set. Both single-config
// and combined forms must round-trip through ServiceDescription.
func TestParseLogSanitize(t *testing.T) {
	input := `
type = process
command = /bin/true
log-sanitize = .
log-sanitize-extra = |;
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.LogSanitizeChar != '.' {
		t.Errorf("LogSanitizeChar = %q, want '.'", desc.LogSanitizeChar)
	}
	if string(desc.LogSanitizeExtra) != "|;" {
		t.Errorf("LogSanitizeExtra = %q, want %q", desc.LogSanitizeExtra, "|;")
	}
}

// TestParseLogSanitizeRejectsMultibyte guards against operators
// supplying a UTF-8 codepoint that would blow up the byte-level
// replacement. Must reject at parse time.
func TestParseLogSanitizeRejectsMultibyte(t *testing.T) {
	input := `
type = process
command = /bin/true
log-sanitize = é
`
	_, err := Parse(strings.NewReader(input), "svc", "test")
	if err == nil {
		t.Fatal("expected error for multibyte replacement, got nil")
	}
}

// TestParseLogSanitizeRejectsEmpty covers the whitespace-only value
// path: parseLine strips the value so `log-sanitize = \t` reduces to
// the empty string, which must fail rather than silently disable
// sanitization or crash the byte-level path.
func TestParseLogSanitizeRejectsEmpty(t *testing.T) {
	input := "type = process\ncommand = /bin/true\nlog-sanitize = \t\n"
	_, err := Parse(strings.NewReader(input), "svc", "test")
	if err == nil {
		t.Fatal("expected error for empty replacement value, got nil")
	}
}

// TestParseCommandArgv0 exercises the runit chpst -b analogue —
// command-argv0 lets the child see a distinct argv[0] while the kernel
// still exec's Command[0].
func TestParseCommandArgv0(t *testing.T) {
	input := `
type = process
command = /usr/sbin/sshd -D
command-argv0 = sshd: main
`
	desc, err := Parse(strings.NewReader(input), "sshd", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if desc.Argv0 != "sshd: main" {
		t.Errorf("Argv0 = %q, want %q", desc.Argv0, "sshd: main")
	}
	if len(desc.Command) == 0 || desc.Command[0] != "/usr/sbin/sshd" {
		t.Errorf("Command = %v, want first element /usr/sbin/sshd", desc.Command)
	}
}

// TestParseBundleOf covers the s6-rc-style bundle grouping directive.
// The parser must accept comma-, space- and repeated-line forms; the
// loader adds each member as a `depends-on:` and forces type=internal
// so stopping the bundle propagates a stop to its members.
func TestParseBundleOf(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name: "comma-separated single line",
			input: `
bundle-of = alpha, beta, gamma
`,
			want: []string{"alpha", "beta", "gamma"},
		},
		{
			name: "space-separated single line",
			input: `
bundle-of = alpha beta gamma
`,
			want: []string{"alpha", "beta", "gamma"},
		},
		{
			name: "repeated colon-form",
			input: `
bundle-of: alpha
bundle-of: beta
bundle-of: gamma
`,
			want: []string{"alpha", "beta", "gamma"},
		},
		{
			name: "mixed comma + space",
			input: `
bundle-of = alpha,beta gamma
`,
			want: []string{"alpha", "beta", "gamma"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			desc, err := Parse(strings.NewReader(tc.input), "grp", "test")
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if len(desc.BundleMembers) != len(tc.want) {
				t.Fatalf("BundleMembers len = %d, want %d (%v)",
					len(desc.BundleMembers), len(tc.want),
					desc.BundleMembers)
			}
			for i, m := range tc.want {
				if desc.BundleMembers[i] != m {
					t.Errorf("BundleMembers[%d] = %q, want %q",
						i, desc.BundleMembers[i], m)
				}
			}
		})
	}
}

// TestParseBundleOfRejectsBadNames guards the validator: an obviously
// bad member name must fail parse rather than land in the description
// and blow up at load time.
func TestParseBundleOfRejectsBadNames(t *testing.T) {
	input := `
bundle-of = .startswithdot
`
	_, err := Parse(strings.NewReader(input), "grp", "test")
	if err == nil {
		t.Fatal("expected parse error for '.'-prefix member name, got nil")
	}
}

// TestParseAlertFileAndLevel exercises the s6-log-style priority alert
// channel: both directives round-trip through ServiceDescription, and
// alert-level accepts symbolic + numeric syslog levels.
func TestParseAlertFileAndLevel(t *testing.T) {
	input := `
type = process
command = /bin/true
logfile = /var/log/svc.log
alert-file = /var/log/svc-alerts.log
alert-level = warn
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if desc.AlertFile != "/var/log/svc-alerts.log" {
		t.Errorf("AlertFile = %q, want /var/log/svc-alerts.log", desc.AlertFile)
	}
	if desc.AlertLevel != 4 {
		t.Errorf("AlertLevel = %d, want 4 (warn)", desc.AlertLevel)
	}

	// Numeric form.
	input2 := `
type = process
command = /bin/true
logfile = /var/log/svc.log
alert-file = /var/log/svc-alerts.log
alert-level = 3
`
	desc2, err := Parse(strings.NewReader(input2), "svc", "test")
	if err != nil {
		t.Fatalf("parse numeric: %v", err)
	}
	if desc2.AlertLevel != 3 {
		t.Errorf("numeric AlertLevel = %d, want 3", desc2.AlertLevel)
	}
}

// TestParseAlertLevelUnknown rejects garbage severity names before
// they reach the loader — same policy as log-level-max.
func TestParseAlertLevelUnknown(t *testing.T) {
	input := `
type = process
command = /bin/true
alert-file = /var/log/x.log
alert-level = urgent
`
	_, err := Parse(strings.NewReader(input), "svc", "test")
	if err == nil {
		t.Fatal("expected error on unknown alert-level, got nil")
	}
}

// TestParseAlertFileDefault confirms the "-1 = disabled" default when
// neither directive appears: NewServiceDescription must not
// accidentally opt every service into an alert channel.
// TestParseRestartLimitCountZero locks in the "explicit 0 means
// unlimited" semantic so the loader can distinguish it from the
// zero-value "operator never wrote the directive" state via the
// RestartLimitCountSet flag.
func TestParseRestartLimitCountZero(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		wantCount int
		wantSet   bool
	}{
		{"explicit zero", `
type = process
command = /bin/true
restart-limit-count = 0
`, 0, true},
		{"explicit non-zero", `
type = process
command = /bin/true
restart-limit-count = 42
`, 42, true},
		// Absent is the documented default (3), carried by the
		// description itself so the loader can apply it unconditionally;
		// it used to be 0 here and patched in by a guard in the loader.
		{"never set", `
type = process
command = /bin/true
`, service.DefaultMaxRestarts, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			desc, err := Parse(strings.NewReader(c.input), "svc", "test")
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if desc.RestartLimitCount != c.wantCount {
				t.Errorf("RestartLimitCount = %d, want %d", desc.RestartLimitCount, c.wantCount)
			}
			if desc.RestartLimitCountSet != c.wantSet {
				t.Errorf("RestartLimitCountSet = %v, want %v", desc.RestartLimitCountSet, c.wantSet)
			}
		})
	}
}

func TestParseRestartLimitCountRejectsNegative(t *testing.T) {
	input := `
type = process
command = /bin/true
restart-limit-count = -1
`
	if _, err := Parse(strings.NewReader(input), "svc", "test"); err == nil {
		t.Error("negative restart-limit-count should error")
	}
}

func TestParseAlertFileDefault(t *testing.T) {
	input := `
type = process
command = /bin/true
`
	desc, err := Parse(strings.NewReader(input), "svc", "test")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if desc.AlertFile != "" {
		t.Errorf("AlertFile default = %q, want empty", desc.AlertFile)
	}
	if desc.AlertLevel != -1 {
		t.Errorf("AlertLevel default = %d, want -1", desc.AlertLevel)
	}
}
