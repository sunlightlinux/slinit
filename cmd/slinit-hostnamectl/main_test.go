package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/hostname"
)

func TestParseArgs_Defaults(t *testing.T) {
	opts, err := parseArgs(nil)
	if err != nil {
		t.Fatalf("parseArgs(nil): %v", err)
	}
	if opts.cmd != "status" {
		t.Errorf("default cmd = %q, want status", opts.cmd)
	}
	if opts.scope != 0 || opts.jsonMode != "" {
		t.Errorf("unexpected non-zero scope=%d json=%q", opts.scope, opts.jsonMode)
	}
}

func TestParseArgs_Subcommand(t *testing.T) {
	cases := []struct {
		in  []string
		cmd string
		nar int
	}{
		{[]string{"status"}, "status", 0},
		{[]string{"hostname"}, "hostname", 0},
		{[]string{"hostname", "srv-01"}, "hostname", 1},
		{[]string{"icon-name", "computer-laptop"}, "icon-name", 1},
		{[]string{"chassis"}, "chassis", 0},
		{[]string{"deployment", "prod"}, "deployment", 1},
		{[]string{"location", "Bucharest, RO"}, "location", 1},
	}
	for _, c := range cases {
		opts, err := parseArgs(c.in)
		if err != nil {
			t.Fatalf("parseArgs(%v): %v", c.in, err)
		}
		if opts.cmd != c.cmd {
			t.Errorf("parseArgs(%v).cmd = %q, want %q", c.in, opts.cmd, c.cmd)
		}
		if len(opts.args) != c.nar {
			t.Errorf("parseArgs(%v).args len = %d, want %d", c.in, len(opts.args), c.nar)
		}
	}
}

func TestParseArgs_ScopeFlags(t *testing.T) {
	cases := []struct {
		in    []string
		want  scope
		which string
	}{
		{[]string{"--static", "hostname", "n"}, scopeStatic, "static"},
		{[]string{"--transient", "hostname", "n"}, scopeTransient, "transient"},
		{[]string{"--pretty", "hostname", "Foo"}, scopePretty, "pretty"},
		{[]string{"--static", "--pretty", "hostname", "n"}, scopeStatic | scopePretty, "static+pretty"},
	}
	for _, c := range cases {
		opts, err := parseArgs(c.in)
		if err != nil {
			t.Fatalf("[%s] parseArgs: %v", c.which, err)
		}
		if opts.scope != c.want {
			t.Errorf("[%s] scope = %b, want %b", c.which, opts.scope, c.want)
		}
	}
}

func TestParseArgs_JSON(t *testing.T) {
	cases := map[string]string{
		"--json=off":    "off",
		"--json=pretty": "pretty",
		"--json=short":  "short",
	}
	for in, want := range cases {
		opts, err := parseArgs([]string{in, "status"})
		if err != nil {
			t.Fatalf("parseArgs(%s): %v", in, err)
		}
		if opts.jsonMode != want {
			t.Errorf("%s → jsonMode=%q, want %q", in, opts.jsonMode, want)
		}
	}
	if _, err := parseArgs([]string{"--json=bogus"}); err == nil {
		t.Error("--json=bogus should error")
	}
}

func TestParseArgs_UnknownFlag(t *testing.T) {
	if _, err := parseArgs([]string{"--nope"}); err == nil {
		t.Error("expected error for --nope")
	}
}

func TestValidateHostname(t *testing.T) {
	ok := []string{"srv-01", "host.example.com", "a", "A1"}
	for _, n := range ok {
		if err := validateHostname(n); err != nil {
			t.Errorf("validateHostname(%q) = %v, want nil", n, err)
		}
	}
	bad := []string{"", "-nope", "nope-", ".nope", "no..pe", "local host", "localhost", strings.Repeat("a", 65)}
	for _, n := range bad {
		if err := validateHostname(n); err == nil {
			t.Errorf("validateHostname(%q) = nil, want error", n)
		}
	}
}

func TestTransientDisplay(t *testing.T) {
	cases := []struct {
		kernel, static, want string
		note                 string
	}{
		{"srv-01", "srv-01", "", "matches static → hide"},
		{"", "srv-01", "", "kernel empty → hide"},
		{"(none)", "localhost", "", "Linux placeholder → hide"},
		{"(none)", "srv-01", "", "placeholder even against real static"},
		{"localhost", "", "", "distro default → hide"},
		{"localhost.localdomain", "srv-01", "", "distro-fqdn default → hide"},
		{"srv-02", "srv-01", "srv-02", "real difference → show"},
		{"box", "", "box", "static missing, kernel real → show"},
	}
	for _, c := range cases {
		got := transientDisplay(c.kernel, c.static)
		if got != c.want {
			t.Errorf("[%s] transientDisplay(%q,%q) = %q, want %q",
				c.note, c.kernel, c.static, got, c.want)
		}
	}
}

func TestRunStatus_TextFromFixtures(t *testing.T) {
	dir := t.TempDir()
	seed := func(name, contents string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(contents), 0o644)
		return p
	}
	defer withPath(&hostname.HostnamePath, seed("hostname", "ceres\n"))()
	defer withPath(&hostname.MachineInfoPath, seed("machine-info",
		`PRETTY_HOSTNAME="Ceres VM"`+"\nCHASSIS=vm\n"))()
	defer withPath(&hostname.MachineIDPath, seed("machine-id", "abcdef1234567890abcdef1234567890\n"))()
	defer withPath(&hostname.BootIDPath, seed("boot-id", "11111111-2222-3333-4444-555555555555\n"))()
	defer withPath(&hostname.OSReleasePath, seed("os-release", `PRETTY_NAME="Sunlight OS 2.2"`+"\n"))()
	// Empty DMI dir → chassis auto-detect falls back to "" or VM.
	defer withPath(&hostname.DMIChassisTypePath, filepath.Join(dir, "missing"))()
	defer withPath(&hostname.DMISysVendorPath, filepath.Join(dir, "missing"))()
	defer withPath(&hostname.DMIProductNamePath, filepath.Join(dir, "missing"))()
	defer withPath(&hostname.DMIBiosVendorPath, filepath.Join(dir, "missing"))()
	defer withPath(&hostname.DMIBiosVersionPath, filepath.Join(dir, "missing"))()
	defer withPath(&hostname.DMIBiosDatePath, filepath.Join(dir, "missing"))()
	defer withPath(&hostname.Proc1EnvironPath, filepath.Join(dir, "missing"))()
	defer withPath(&hostname.Proc1CgroupPath, filepath.Join(dir, "missing"))()

	var buf bytes.Buffer
	if err := runStatus(&buf, options{cmd: "status"}); err != nil {
		t.Fatalf("runStatus: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Static hostname: ceres",
		"Pretty hostname: Ceres VM",
		"Machine ID: abcdef1234567890abcdef1234567890",
		"Boot ID: 11111111-2222-3333-4444-555555555555",
		"Operating System: Sunlight OS 2.2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q, got:\n%s", want, out)
		}
	}
}

// swapPath sets *p to v and returns a restore function; a small helper
// that keeps test bodies short.
func swapPath(p *string, v string) func() {
	old := *p
	*p = v
	return func() { *p = old }
}

// withPath is a synonym used in TestRunStatus_TextFromFixtures where
// the caller wants to daisy-chain many `defer withPath(...)()` calls.
func withPath(p *string, v string) func() {
	return swapPath(p, v)
}

// tags: print, replace, add with '+', remove with '-' (a glob on the tag).
func TestTags(t *testing.T) {
	old := hostname.MachineInfoPath
	hostname.MachineInfoPath = filepath.Join(t.TempDir(), "machine-info")
	t.Cleanup(func() { hostname.MachineInfoPath = old })
	run := func(args ...string) string {
		var out bytes.Buffer
		if err := dispatch(&out, options{cmd: "tags", args: args}); err != nil {
			t.Fatalf("tags %v: %v", args, err)
		}
		return strings.TrimSpace(out.String())
	}
	run("web", "env=prod:dc=1")
	if got := run(); got != "dc=1:env=prod:web" {
		t.Errorf("after set: %q", got)
	}
	run("+env=dev", "-dc=*")
	if got := run(); got != "env=dev:web" {
		t.Errorf("after +/-: %q", got)
	}
	if err := dispatch(io.Discard, options{cmd: "tags", args: []string{"a", "+b"}}); err == nil {
		t.Error("plain and prefixed tags mixed")
	}
	// A tag without a value is another one than that tag with a value.
	run("+env")
	if got := run(); got != "env:env=dev:web" {
		t.Errorf("after +env: %q", got)
	}
	run("-env:w*")
	if got := run(); got != "env=dev" {
		t.Errorf("after -env:w*: %q", got)
	}
	run("+a/b")
	run("-*")
	if got := run(); got != "" {
		t.Errorf("after -*: %q", got)
	}
	if err := dispatch(io.Discard, options{cmd: "tags", args: []string{"+foo*"}}); err == nil {
		t.Error("a glob added as a tag")
	}
	run("")
	if got := run(); got != "" {
		t.Errorf("after clearing: %q", got)
	}
}

// set-hostname and the other obsolete set-* verbs still work.
func TestObsoleteSetVerbs(t *testing.T) {
	old := hostname.MachineInfoPath
	hostname.MachineInfoPath = filepath.Join(t.TempDir(), "machine-info")
	t.Cleanup(func() { hostname.MachineInfoPath = old })
	if err := dispatch(io.Discard, options{cmd: "set-location", args: []string{"Rack 4"}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	_ = dispatch(&out, options{cmd: "location"})
	if strings.TrimSpace(out.String()) != "Rack 4" {
		t.Errorf("location after set-location: %q", out.String())
	}
	if err := dispatch(io.Discard, options{cmd: "set-chassis"}); err == nil {
		t.Error("set-chassis without an argument accepted")
	}
}

// "--" ends the options, so a tag to remove can start with '-'.
func TestDoubleDash(t *testing.T) {
	o, err := parseArgs([]string{"tags", "--", "-env", "+a"})
	if err != nil || o.cmd != "tags" || len(o.args) != 2 || o.args[0] != "-env" {
		t.Errorf("parsed %+v, %v", o, err)
	}
}

// systemd 263's tags --apply: the machine-tags.d files on top of the
// current tags. It was an unknown flag.
func TestTagsApply(t *testing.T) {
	dir := t.TempDir()
	oldMI, oldDirs := hostname.MachineInfoPath, hostname.MachineTagsDirs
	hostname.MachineInfoPath = filepath.Join(dir, "machine-info")
	etc, usr := filepath.Join(dir, "etc"), filepath.Join(dir, "usr")
	hostname.MachineTagsDirs = []string{etc, filepath.Join(dir, "absent"), usr}
	t.Cleanup(func() { hostname.MachineInfoPath, hostname.MachineTagsDirs = oldMI, oldDirs })
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(usr, "10-a.tags"), "# vendor\nrole=web env=prod\n; more\n+zone=eu -old*\nbad:tag\n")
	write(filepath.Join(usr, "20-b.tags"), "role=db\n")
	write(filepath.Join(etc, "20-b.tags"), "role=cache\n")
	write(filepath.Join(usr, "30-c.tags"), "masked\n")
	if err := os.Symlink(os.DevNull, filepath.Join(etc, "30-c.tags")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(usr, "40-d.conf"), "notread\n")
	apply := func() {
		t.Helper()
		opts, err := parseArgs([]string{"tags", "--apply"})
		if err == nil {
			err = dispatch(io.Discard, opts)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := dispatch(io.Discard, options{cmd: "tags", args: []string{"keep", "oldie", "env=dev"}}); err != nil {
		t.Fatal(err)
	}
	apply()
	var out bytes.Buffer
	if err := dispatch(&out, options{cmd: "tags"}); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(out.String()), "env=prod:keep:role=cache:zone=eu"; got != want {
		t.Errorf("after --apply: %q, want %q", got, want)
	}
	if _, err := parseArgs([]string{"status", "--apply"}); err == nil {
		t.Error("--apply taken by status")
	}
	if err := dispatch(io.Discard, options{cmd: "tags", apply: true, args: []string{"x"}}); err == nil {
		t.Error("--apply taken with tags")
	}
}
