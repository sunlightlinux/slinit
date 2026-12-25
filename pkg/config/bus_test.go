package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// TestParseBusDirectives round-trips the three D-Bus config knobs.
func TestParseBusDirectives(t *testing.T) {
	input := `
type = process
command = /usr/libexec/my-dbus-service
bus-name = org.example.MyService
bus-policy = talk
bus-name-scope = session
`
	desc, err := Parse(strings.NewReader(input), "svc", "test-file")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if desc.BusName != "org.example.MyService" {
		t.Errorf("bus-name = %q", desc.BusName)
	}
	if desc.BusPolicy != "talk" {
		t.Errorf("bus-policy = %q (accepted-warned, not consumed at runtime)", desc.BusPolicy)
	}
	if desc.BusNameScope != "session" {
		t.Errorf("bus-name-scope = %q", desc.BusNameScope)
	}
}

// TestParseBusNameRejectsGarbage catches typos before they turn
// into confusing runtime failures. Whitespace, missing dots, empty
// segments all fail at parse.
func TestParseBusNameRejectsGarbage(t *testing.T) {
	cases := []struct{ name, body string }{
		{"whitespace", "type=process\ncommand=/bin/true\nbus-name = my service\n"},
		{"no-dot", "type=process\ncommand=/bin/true\nbus-name = MyService\n"},
		{"leading-dot", "type=process\ncommand=/bin/true\nbus-name = .foo.bar\n"},
		{"trailing-dot", "type=process\ncommand=/bin/true\nbus-name = foo.bar.\n"},
		{"empty-segment", "type=process\ncommand=/bin/true\nbus-name = foo..bar\n"},
		{"unique-name", "type=process\ncommand=/bin/true\nbus-name = :1.42\n"},
		{"scope-bogus", "type=process\ncommand=/bin/true\nbus-name-scope = wat\n"},
	}
	for _, tc := range cases {
		if _, err := Parse(strings.NewReader(tc.body), "svc", "test-file"); err == nil {
			t.Errorf("%s: expected parse error", tc.name)
		}
	}
}

// TestIsValidDBusName pins the well-known-name grammar directly so
// changes to the helper are visible in test output.
func TestIsValidDBusName(t *testing.T) {
	good := []string{
		"org.freedesktop.DBus",
		"org.example.MyService",
		"a.b",
		"_x._y",
		"org.example.svc-1",
		"org.example.-x",
		"-a.b",
	}
	for _, s := range good {
		if !IsValidDBusName(s) {
			t.Errorf("expected valid: %q", s)
		}
	}
	bad := []string{
		"",
		"noDots",
		".leadingDot",
		"trailing.",
		"empty..segment",
		"1starts.with.digit",
		":1.42",
		"has space",
		"has\ttab",
		strings.Repeat("a.b", 100), // 300 chars, over the 255 cap
	}
	for _, s := range bad {
		if IsValidDBusName(s) {
			t.Errorf("expected invalid: %q", s)
		}
	}
}

// TestDBusReadyCheckCommandShape verifies the auto-wired ready-check
// command polls the right D-Bus method. Uses dbusSendPath directly so
// the test doesn't depend on dbus-send actually being installed on
// the host running the tests.
func TestDBusReadyCheckCommandShape(t *testing.T) {
	orig := dbusSendPath
	dbusSendPath = "/usr/bin/dbus-send"
	defer func() { dbusSendPath = orig }()

	cmd := dbusReadyCheckCommand("org.example.Foo", "")
	if len(cmd) != 3 || cmd[0] != "/bin/sh" || cmd[1] != "-c" {
		t.Fatalf("shape: %v", cmd)
	}
	body := cmd[2]
	for _, needle := range []string{
		"/usr/bin/dbus-send",
		"--system",
		"NameHasOwner",
		"string:org.example.Foo",
		"boolean true",
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("body missing %q:\n%s", needle, body)
		}
	}

	// scope=session flips the flag.
	cmd = dbusReadyCheckCommand("org.example.Foo", "session")
	if !strings.Contains(cmd[2], "--session") {
		t.Errorf("session scope should switch flag: %s", cmd[2])
	}
}

// How the start of a service with bus-name is held: slinitctl waits where
// slinit found it, dbus-send is polled where only that is there, and a
// ready-check-command of the service's own goes before both.
func TestBusNameReadyCheck(t *testing.T) {
	orig := dbusSendPath
	defer func() { dbusSendPath = orig }()
	dbusSendPath = os.Args[0] // stands in for one that is installed
	const name = "bus-name = org.example.Foo\n"
	for _, tc := range []struct{ ctl, lines, want string }{
		{"/x/slinitctl", name, "/x/slinitctl --system wait-bus-name org.example.Foo"},
		{"/x/slinitctl", name + "bus-name-scope = session\nready-check-interval = 5s\n", "/x/slinitctl --user wait-bus-name org.example.Foo"},
		{"/x/slinitctl", name + "ready-check-command = /bin/mine\n", "/bin/mine"},
		{"/x/slinitctl", name + "bus-name =\n", ""},
		{"/x/slinitctl", "", ""},
		{"", name, "/bin/sh -c " + os.Args[0] + " --system --dest=org.freedesktop.DBus"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "s"), []byte("type = process\ncommand = /bin/true\n"+tc.lines), 0o644); err != nil {
			t.Fatal(err)
		}
		set := service.NewServiceSet(&testReloadLogger{})
		set.SetCtlPath(tc.ctl)
		svc, err := NewDirLoader(set, []string{dir}).LoadService("s")
		if err != nil {
			t.Fatal(err)
		}
		_, got, _ := strings.Cut(service.RenderShow(svc), "\nExecReadyCheck=")
		got, _, _ = strings.Cut(got, "\n")
		if got != tc.want && (tc.ctl != "" || !strings.HasPrefix(got, tc.want)) {
			t.Errorf("slinitctl %q, %q: ready check %q, want %q", tc.ctl, tc.lines, got, tc.want)
		}
	}
}
