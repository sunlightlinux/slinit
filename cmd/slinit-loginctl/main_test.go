package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// fakeBus answers as slinit-logind would for two sessions: c2 (sluser on
// seat0, the caller's) and c10 (root over ssh).
type fakeBus struct {
	calls []string
	// noUser: the caller belongs to no user who is logged in.
	noUser bool
	props  map[dbus.ObjectPath]map[string]dbus.Variant
}

func newFakeBus() *fakeBus {
	v := dbus.MakeVariant
	return &fakeBus{props: map[dbus.ObjectPath]map[string]dbus.Variant{
		"/org/freedesktop/login1/session/c2": {
			"Id": v("c2"), "Name": v("sluser"), "User": v([]any{uint32(1000), dbus.ObjectPath("/org/freedesktop/login1/user/_1000")}),
			"Seat": v([]any{"seat0", dbus.ObjectPath("/org/freedesktop/login1/seat/seat0")}), "VTNr": v(uint32(3)),
			"TTY": v("tty3"), "Display": v(""), "Remote": v(false), "RemoteHost": v(""), "RemoteUser": v(""),
			"Service": v("sddm"), "Type": v("wayland"), "Class": v("user"), "Desktop": v("KDE"),
			"Leader": v(uint32(4242)), "State": v("active"), "Active": v(true), "IdleHint": v(false),
			"IdleSinceHint": v(uint64(0)), "Timestamp": v(uint64(1795899165000000)), "Scope": v("/sys/fs/cgroup/c2"),
		},
		"/org/freedesktop/login1/session/c10": {
			"Id": v("c10"), "Name": v("root"), "User": v([]any{uint32(0), dbus.ObjectPath("/org/freedesktop/login1/user/_0")}),
			"Seat": v([]any{"", dbus.ObjectPath("/")}), "VTNr": v(uint32(0)), "TTY": v(""), "Remote": v(true),
			"RemoteHost": v("192.168.0.1"), "RemoteUser": v(""), "Service": v("sshd"), "Type": v("tty"),
			"Class": v("user"), "Leader": v(uint32(77)), "State": v("online"), "IdleHint": v(false),
			"Timestamp": v(uint64(0)),
		},
		"/org/freedesktop/login1/user/_1000": {
			"UID": v(uint32(1000)), "Name": v("sluser"), "State": v("active"), "Linger": v(false),
			"Display":   v([]any{"c2", dbus.ObjectPath("/org/freedesktop/login1/session/c2")}),
			"Sessions":  v([][]any{{"c7", dbus.ObjectPath("/x")}, {"c2", dbus.ObjectPath("/y")}}),
			"Timestamp": v(uint64(0)), "RuntimePath": v("/run/user/1000"),
		},
		"/org/freedesktop/login1/seat/seat0": {
			"Id":            v("seat0"),
			"ActiveSession": v([]any{"c2", dbus.ObjectPath("/org/freedesktop/login1/session/c2")}),
			"Sessions":      v([][]any{{"c2", dbus.ObjectPath("/y")}, {"c5", dbus.ObjectPath("/z")}}),
			"CanTTY":        v(true),
		},
		"/org/freedesktop/login1": {
			"HoldoffTimeoutUSec": v(uint64(30000000)), "IdleActionUSec": v(uint64(1800000000)),
			"InhibitDelayMaxUSec": v(uint64(5000000)), "KillUserProcesses": v(false),
			"PreparingForShutdownWithMetadata": v(map[string]dbus.Variant{"preparing": v(false)}),
		},
	}}
}

func (f *fakeBus) Call(p dbus.ObjectPath, iface, method string, args ...any) ([]any, error) {
	f.calls = append(f.calls, strings.TrimSpace(fmt.Sprintln(append([]any{method}, args...)...)))
	switch method {
	case "ListSessions":
		return []any{[]sessionRow{
			{"c2", 1000, "sluser", "seat0", "/org/freedesktop/login1/session/c2"},
			{"c10", 0, "root", "", "/org/freedesktop/login1/session/c10"},
		}}, nil
	case "ListUsers":
		return []any{[]userRow{{1000, "sluser", "/org/freedesktop/login1/user/_1000"}}}, nil
	case "ListSeats":
		return []any{[]seatRow{{"seat0", "/org/freedesktop/login1/seat/seat0"}}}, nil
	case "GetSession":
		id := args[0].(string)
		if id == "auto" || id == "self" {
			id = "c2"
		}
		p := dbus.ObjectPath("/org/freedesktop/login1/session/" + id)
		if _, ok := f.props[p]; !ok {
			return nil, dbus.Error{Name: "org.freedesktop.login1.NoSuchSession", Body: []any{"No session '" + id + "' known"}}
		}
		return []any{p}, nil
	case "GetUser":
		return []any{dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/login1/user/_%d", args[0].(uint32)))}, nil
	case "GetSeat":
		return []any{dbus.ObjectPath("/org/freedesktop/login1/seat/" + args[0].(string))}, nil
	case "SetUserLinger":
		if f.noUser && args[0].(uint32) == uidInvalid {
			return nil, dbus.Error{Name: "org.freedesktop.login1.NoUserForPID"}
		}
	}
	return nil, nil
}

func (f *fakeBus) GetAll(p dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	if m, ok := f.props[p]; ok {
		return m, nil
	}
	return nil, errors.New("no object " + string(p))
}

func run(t *testing.T, b *fakeBus, args ...string) string {
	t.Helper()
	o, err := parseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := dispatch(&out, b, o); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

func TestParseArgs(t *testing.T) {
	o, err := parseArgs(nil)
	if err != nil || o.cmd != "list-sessions" || o.signal != unix.SIGTERM || o.killWhom != "all" {
		t.Fatalf("defaults: %+v %v", o, err)
	}
	o, err = parseArgs([]string{"show-session", "c2", "-p", "Id,Name", "--property=Seat", "-pTTY", "--value", "-s", "kill", "--kill-whom=leader", "--no-pager"})
	if err != nil {
		t.Fatal(err)
	}
	if o.cmd != "show-session" || !reflect.DeepEqual(o.args, []string{"c2"}) ||
		!reflect.DeepEqual(o.property, []string{"Id", "Name", "Seat", "TTY"}) || !o.value ||
		o.signal != unix.SIGKILL || o.killWhom != "leader" {
		t.Errorf("parsed %+v", o)
	}
	for _, s := range []string{"9", "SIGKILL", "KILL", "kill"} {
		if sig, err := parseSignal(s); err != nil || sig != unix.SIGKILL {
			t.Errorf("parseSignal(%q) = %v, %v", s, sig, err)
		}
	}
	for _, bad := range [][]string{{"-s", "NOPE"}, {"--kill-whom", "some"}, {"-H", "host"}, {"--machine=x"}, {"--bogus"}, {"-p"}} {
		if _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%v) accepted", bad)
		}
	}
}

// "help" is --help, whatever follows it, and asks no login manager.
func TestHelpVerb(t *testing.T) {
	for _, argv := range [][]string{{"help"}, {"help", "list-sessions"}, {"--no-pager", "help"}} {
		if o, err := parseArgs(argv); err != nil || !o.help {
			t.Errorf("parseArgs(%q): help = %v, %v", argv, o.help, err)
		}
	}
	if o, err := parseArgs([]string{"show-session", "help"}); err != nil || o.help {
		t.Errorf("a session named help: help = %v, %v", o.help, err)
	}
}

// -p NAME=VALUE shows the property only with that value, as loginctl's.
func TestShowPropertyWithValue(t *testing.T) {
	b := newFakeBus()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-p", "Seat=seat0"}, "Seat=seat0\n"},
		{[]string{"-p", "Seat=seat1"}, ""},
		{[]string{"-P", "Seat=seat0"}, "seat0\n"},
		{[]string{"-P", "Seat=seat1"}, ""},
		{[]string{"-p", "Seat=seat"}, ""},
		{[]string{"-p", "User=1000", "-p", "VTNr=3", "-p", "Leader=1"}, "User=1000\nVTNr=3\n"},
		{[]string{"-p", "Active=1", "-p", "Remote=off", "-p", "IdleHint=yes"}, "Active=yes\nRemote=no\n"},
		{[]string{"-p", "Active=maybe"}, ""},
		{[]string{"-p", "Display="}, "Display=\n"},
		{[]string{"-p", "Seat="}, ""},
		// The plain name goes first, then the first value given.
		{[]string{"-p", "Seat=seat1", "-p", "Seat"}, "Seat=seat0\n"},
		{[]string{"-p", "Seat=seat1", "-p", "Seat=seat0"}, ""},
		// Names before the comma, the value all after the "=".
		{[]string{"-p", "Id,Seat=seat0"}, "Id=c2\nSeat=seat0\n"},
		{[]string{"-p", "Id,Seat=seat0,seat1"}, "Id=c2\n"},
	} {
		if got := run(t, b, append([]string{"show-session", "c2"}, tc.args...)...); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.args, got, tc.want)
		}
	}
	// A list is shown whatever it holds, a value with no text form never.
	if got := run(t, b, "show-user", "1000", "-p", "Sessions=c9"); got != "Sessions=c7 c2\n" {
		t.Errorf("a list with a value: %q", got)
	}
	if got := run(t, b, "show-session", "-p", "PreparingForShutdownWithMetadata=[unprintable]"); got != "" {
		t.Errorf("a map with a value: %q", got)
	}
}

// The tables match systemd 262's loginctl byte for byte: numbers right-
// aligned, ids sorted as strings, and the footer always plural.
func TestListOutput(t *testing.T) {
	b := newFakeBus()
	want := `SESSION  UID USER   SEAT  LEADER CLASS TTY  IDLE SINCE
    c10    0 root   -     77     user  -    no   -
     c2 1000 sluser seat0 4242   user  tty3 no   -

2 sessions listed.
`
	if got := run(t, b, "list-sessions"); got != want {
		t.Errorf("list-sessions:\n%s\nwant:\n%s", got, want)
	}
	if got := run(t, b, "list-users"); got != " UID USER   LINGER STATE\n1000 sluser no     active\n\n1 users listed.\n" {
		t.Errorf("list-users:\n%q", got)
	}
	if got := run(t, b, "list-seats", "--no-legend"); got != "seat0\n" {
		t.Errorf("list-seats --no-legend: %q", got)
	}
}

func TestShow(t *testing.T) {
	b := newFakeBus()
	got := run(t, b, "show-session", "c2")
	for _, line := range []string{"Id=c2", "Seat=seat0", "User=1000", "Remote=no", "Active=yes", "VTNr=3",
		"Timestamp=" + time.UnixMicro(1795899165000000).Format("Mon 2006-01-02 15:04:05 MST")} {
		if !strings.Contains(got, line+"\n") {
			t.Errorf("show-session lacks %q:\n%s", line, got)
		}
	}
	if strings.Contains(got, "Display=") {
		t.Errorf("an empty value was shown without --all:\n%s", got)
	}
	if !strings.Contains(run(t, b, "show-session", "c2", "-a"), "Display=\n") {
		t.Error("--all did not show the empty Display")
	}
	if got := run(t, b, "show-session", "c2", "-p", "Name", "--value"); got != "sluser\n" {
		t.Errorf("--value: %q", got)
	}
	if got := run(t, b, "show-user", "1000", "-p", "Sessions", "-p", "Display"); got != "Display=c2\nSessions=c7 c2\n" {
		t.Errorf("show-user: %q", got)
	}
	mgr := run(t, b, "show-session")
	for _, line := range []string{"HoldoffTimeoutUSec=30s", "IdleActionUSec=30min", "InhibitDelayMaxUSec=5s", "KillUserProcesses=no"} {
		if !strings.Contains(mgr, line+"\n") {
			t.Errorf("manager show lacks %q:\n%s", line, mgr)
		}
	}
	if strings.Contains(mgr, "PreparingForShutdownWithMetadata") {
		t.Error("an unprintable value was shown without --all")
	}
}

func TestStatus(t *testing.T) {
	b := newFakeBus()
	dir := t.TempDir()
	oldNow, oldProc, oldCg := now, procRoot, cgroupRoot
	t.Cleanup(func() { now, procRoot, cgroupRoot = oldNow, oldProc, oldCg })
	now = func() time.Time { return time.UnixMicro(1795899165000000).Add(37*time.Hour + 5*time.Minute) }
	procRoot = filepath.Join(dir, "proc")
	cgroupRoot = filepath.Join(dir, "cg")
	for pid, cmd := range map[string]string{"4242": "sddm-helper", "4300": "kwin_wayland"} {
		os.MkdirAll(filepath.Join(procRoot, pid), 0o755)
		os.WriteFile(filepath.Join(procRoot, pid, "comm"), []byte(cmd+"\n"), 0o644)
		os.WriteFile(filepath.Join(procRoot, pid, "cmdline"), []byte("/usr/bin/"+cmd+"\x00--x\x00"), 0o644)
	}
	os.MkdirAll(filepath.Join(cgroupRoot, "c2"), 0o755)
	os.WriteFile(filepath.Join(cgroupRoot, "c2", "cgroup.procs"), []byte("4300\n4242\n"), 0o644)
	b.props["/org/freedesktop/login1/session/c2"]["Scope"] = dbus.MakeVariant(filepath.Join(cgroupRoot, "c2"))

	since := time.UnixMicro(1795899165000000).Format("Mon 2006-01-02 15:04:05 MST")
	want := "c2 - sluser (1000)\n" +
		"  Since: " + since + "; 1 day 13h ago\n" +
		"  State: active\n" +
		" Leader: 4242 (sddm-helper)\n" +
		"   Seat: seat0; vc3\n" +
		"    TTY: tty3\n" +
		" Remote: no\n" +
		"Service: sddm\n" +
		"   Type: wayland\n" +
		"  Class: user\n" +
		"Desktop: KDE\n" +
		"   Idle: no\n" +
		"   Unit: " + filepath.Join(cgroupRoot, "c2") + "\n" +
		"         ├─4242 /usr/bin/sddm-helper --x\n" +
		"         └─4300 /usr/bin/kwin_wayland --x\n"
	if got := run(t, b, "session-status"); got != want {
		t.Errorf("session-status:\n%s\nwant:\n%s", got, want)
	}
	if got := run(t, b, "session-status", "c10"); !strings.Contains(got, " Remote: 192.168.0.1\n") || strings.Contains(got, "Since") {
		t.Errorf("remote session:\n%s", got)
	}
	if got := run(t, b, "user-status", "1000"); got != "sluser (1000)\n   State: active\nSessions: c7 *c2\n  Linger: no\n" {
		t.Errorf("user-status:\n%q", got)
	}
	if got := run(t, b, "seat-status"); got != "seat0\nSessions: *c2 c5\n Devices:\n          └─(none)\n" {
		t.Errorf("seat-status:\n%q", got)
	}
	// A scope outside the cgroup tree lists no processes, even where a
	// cgroup.procs file exists.
	outside := filepath.Join(dir, "outside")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "cgroup.procs"), []byte("4242\n"), 0o644)
	b.props["/org/freedesktop/login1/session/c2"]["Scope"] = dbus.MakeVariant(outside)
	if got := run(t, b, "session-status", "c2"); strings.Contains(got, "├─") || strings.Contains(got, "└─") {
		t.Errorf("listed processes outside the cgroup tree:\n%s", got)
	}
}

// enable-linger with no user is for the login manager to resolve, as
// loginctl leaves it: under sudo it is the session's user who lingers, not
// root. From outside any login it is the user the command runs as.
func TestLingerOfTheCaller(t *testing.T) {
	b := newFakeBus()
	run(t, b, "enable-linger")
	run(t, b, "disable-linger", "")
	want := []string{"SetUserLinger 4294967295 true true", "SetUserLinger 4294967295 false true"}
	if !reflect.DeepEqual(b.calls, want) {
		t.Errorf("calls %q, want %q", b.calls, want)
	}
	b = newFakeBus()
	b.noUser = true
	run(t, b, "enable-linger")
	want = []string{want[0], fmt.Sprintf("SetUserLinger %d true true", os.Getuid())}
	if !reflect.DeepEqual(b.calls, want) {
		t.Errorf("outside a login: calls %q, want %q", b.calls, want)
	}
}

// Session commands act on the session's real id (auto resolved first),
// and the signal and whom reach KillSession.
func TestActions(t *testing.T) {
	b := newFakeBus()
	run(t, b, "lock-session")
	run(t, b, "kill-session", "c10", "-s", "HUP", "--kill-whom", "leader")
	run(t, b, "terminate-user", "1000")
	run(t, b, "kill-user", "0", "--signal=9")
	run(t, b, "enable-linger", "1000")
	var acts []string
	for _, c := range b.calls {
		if !strings.HasPrefix(c, "GetSession") {
			acts = append(acts, c)
		}
	}
	want := []string{"LockSession c2", "KillSession c10 leader 1", "TerminateUser 1000", "KillUser 0 9", "SetUserLinger 1000 true true"}
	if !reflect.DeepEqual(acts, want) {
		t.Errorf("calls %q, want %q", acts, want)
	}
	for _, bad := range [][]string{{"terminate-session"}, {"kill-user"}, {"list-sessions", "x"}, {"attach", "seat1", "/dev/x"}, {"frobnicate"}} {
		o, _ := parseArgs(bad)
		if err := dispatch(&bytes.Buffer{}, newFakeBus(), o); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	o, _ := parseArgs([]string{"session-status", "c99"})
	if err := dispatch(&bytes.Buffer{}, newFakeBus(), o); err == nil || err.Error() != "no session 'c99' known" {
		t.Errorf("unknown session: %v", err)
	}
}

func TestFormatTimespan(t *testing.T) {
	for us, want := range map[uint64]string{0: "0", 30000000: "30s", 1800000000: "30min", 5400000000: "1h 30min", 1500: "1ms 500us", ^uint64(0): "infinity"} {
		if got := formatTimespan(us); got != want {
			t.Errorf("formatTimespan(%d) = %q, want %q", us, got, want)
		}
	}
}

// --json lists what the table shows, typed, as loginctl --json: numbers
// as numbers, a missing value as null.
func TestListJSON(t *testing.T) {
	out := run(t, newFakeBus(), "list-sessions", "--json=short")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	if len(rows) != 2 {
		t.Fatalf("rows %v", rows)
	}
	byID := map[string]map[string]any{}
	for _, r := range rows {
		byID[r["session"].(string)] = r
	}
	c2, c10 := byID["c2"], byID["c10"]
	if c2["uid"] != float64(1000) || c2["seat"] != "seat0" || c2["leader"] != float64(4242) || c2["tty"] != "tty3" || c2["idle"] != false {
		t.Errorf("c2: %v", c2)
	}
	if c10["seat"] != nil || c10["tty"] != nil || c10["since"] != nil {
		t.Errorf("c10 missing values should be null: %v", c10)
	}
	if out := run(t, newFakeBus(), "list-seats", "--json=pretty"); !strings.Contains(out, "\"seat\": \"seat0\"") {
		t.Errorf("seats: %q", out)
	}
	if _, err := parseArgs([]string{"--json=yaml"}); err == nil {
		t.Error("--json=yaml accepted")
	}
}

// -P NAME is --value --property=NAME, joined or apart; -n takes a count.
func TestParseArgsCapitalP(t *testing.T) {
	for _, argv := range [][]string{{"show-session", "-P", "Type"}, {"show-session", "-PType"}} {
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		if !o.value || len(o.property) != 1 || o.property[0] != "Type" {
			t.Errorf("%v: value=%v property=%v", argv, o.value, o.property)
		}
	}
	if _, err := parseArgs([]string{"user-status", "-n", "20"}); err != nil {
		t.Errorf("-n 20: %v", err)
	}
	if _, err := parseArgs([]string{"user-status", "--lines=x"}); err == nil {
		t.Error("--lines=x accepted")
	}
	if _, err := parseArgs([]string{"-P"}); err == nil {
		t.Error("-P without a name accepted")
	}
}

// The power verbs elogind's loginctl has go through the *WithFlags calls;
// -i is SD_LOGIND_SKIP_INHIBITORS, kexec is a reboot with
// REBOOT_VIA_KEXEC, and reboot's argument is the reboot parameter.
func TestPowerVerbs(t *testing.T) {
	run := func(argv ...string) ([]string, error) {
		o, err := parseArgs(append([]string{"--no-ask-password"}, argv...))
		if err != nil {
			return nil, err
		}
		b := newFakeBus()
		err = dispatch(io.Discard, b, o)
		return b.calls, err
	}
	for argv, want := range map[string]string{
		"suspend":                     "SuspendWithFlags 0",
		"-i poweroff":                 "PowerOffWithFlags 16",
		"--check-inhibitors=yes halt": "HaltWithFlags 1",
		"--check-inhibitors=no halt":  "HaltWithFlags 16",
		"kexec":                       "RebootWithFlags 2",
		"suspend-then-hibernate":      "SuspendThenHibernateWithFlags 0",
		"hybrid-sleep":                "HybridSleepWithFlags 0",
		"sleep":                       "SleepWithFlags 0",
		"--no-wall halt":              "SetWallMessage  false|HaltWithFlags 0",
		"reboot quiet":                "SetRebootParameter quiet|RebootWithFlags 0",
		"--firmware-setup reboot":     "SetRebootToFirmwareSetup true|RebootWithFlags 0",
		"--when=cancel poweroff":      "CancelScheduledShutdown",
		"poweroff going down now":     "SetWallMessage going down now true|PowerOffWithFlags 0",
	} {
		calls, err := run(strings.Fields(argv)...)
		if err != nil {
			t.Errorf("%s: %v", argv, err)
			continue
		}
		if got := strings.Join(calls, "|"); got != want {
			t.Errorf("%s: calls %q, want %q", argv, got, want)
		}
	}
	// Interactivity travels in the message header (systemBus.interactive),
	// not as bit 63, which a systemd-logind would refuse as invalid.
	if o, err := parseArgs([]string{"suspend"}); err == nil {
		b := newFakeBus()
		_ = dispatch(io.Discard, b, o)
		if len(b.calls) != 1 || b.calls[0] != "SuspendWithFlags 0" {
			t.Errorf("interactive suspend: %v", b.calls)
		}
	}
	calls, err := run("--when=+10min", "reboot")
	if err != nil || len(calls) != 1 || !strings.HasPrefix(calls[0], "ScheduleShutdown reboot ") {
		t.Errorf("--when=+10min reboot: %v %v", calls, err)
	}
	for _, bad := range [][]string{{"--firmware-setup", "poweroff"}, {"--when=+1h", "suspend"}, {"suspend", "now"}, {"--when=bogus", "poweroff"}} {
		if _, err := run(bad...); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if calls, _ := run("--dry-run", "poweroff"); len(calls) != 0 {
		t.Errorf("--dry-run called %v", calls)
	}
}

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	for in, want := range map[string]time.Time{
		"+5min":            now.Add(5 * time.Minute),
		"11:30":            time.Date(2026, 11, 30, 11, 30, 0, 0, time.Local),
		"09:00":            time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local),
		"2026-12-24 18:00": time.Date(2026, 12, 24, 18, 0, 0, 0, time.Local),
		"now":              now,
	} {
		got, err := parseWhen(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseWhen(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}

// -j is loginctl's: JSON, pretty on a terminal and short otherwise, with
// no legend. It used to be refused as an unknown option.
func TestJSONShortFlag(t *testing.T) {
	o, err := parseArgs([]string{"-j", "list-sessions"})
	if err != nil {
		t.Fatal(err)
	}
	if o.json != "auto" || !o.noLegend || o.cmd != "list-sessions" {
		t.Fatalf("-j: json=%q noLegend=%v cmd=%q", o.json, o.noLegend, o.cmd)
	}
	out := run(t, newFakeBus(), "-j", "list-sessions")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("-j list-sessions: %v: %q", err, out)
	}
	if strings.Count(out, "\n") != 1 {
		t.Errorf("-j to a pipe should print short JSON, one line: %q", out)
	}

	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer ptmx.Close()
	if !isTerminal(ptmx) {
		t.Error("a pty is not taken for a terminal")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if isTerminal(w) {
		t.Error("a pipe is taken for a terminal")
	}
}

// daemon-reload is elogind's loginctl verb: Manager.Reload, no
// arguments; a refusal is reported, not swallowed.
func TestDaemonReload(t *testing.T) {
	b := newFakeBus()
	run(t, b, "daemon-reload")
	if len(b.calls) != 1 || b.calls[0] != "Reload" {
		t.Errorf("calls %v, want Reload", b.calls)
	}
	o, err := parseArgs([]string{"daemon-reload", "extra"})
	if err != nil {
		t.Fatal(err)
	}
	if err := dispatch(&bytes.Buffer{}, newFakeBus(), o); err == nil {
		t.Error("daemon-reload took an argument")
	}
	o, _ = parseArgs([]string{"daemon-reload"})
	denied := &refusingBus{newFakeBus()}
	err = dispatch(&bytes.Buffer{}, denied, o)
	if err == nil || !strings.Contains(err.Error(), "Access denied") {
		t.Errorf("refused Reload: %v", err)
	}
}

// refusingBus refuses Reload as slinit-logind refuses a non-root caller.
type refusingBus struct{ *fakeBus }

func (r *refusingBus) Call(p dbus.ObjectPath, iface, method string, args ...any) ([]any, error) {
	if method == "Reload" {
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied", Body: []any{"Access denied"}}
	}
	return r.fakeBus.Call(p, iface, method, args...)
}

// "list" is elogind's loginctl shorthand for list-sessions.
func TestListAlias(t *testing.T) {
	b := newFakeBus()
	if got, want := run(t, b, "list"), run(t, b, "list-sessions"); got != want {
		t.Errorf("list:\n%s\nlist-sessions:\n%s", got, want)
	}
	o, err := parseArgs([]string{"list", "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := dispatch(io.Discard, b, o); err == nil {
		t.Error("list x accepted")
	}
}

// -n/--lines and -o/--output shape loginctl's journal excerpt in the
// status commands. A valid value is accepted by all of them, also by the
// two that show no journal here (-n has been since 4.6.0, STABILITY.md).
func TestJournalOptions(t *testing.T) {
	for _, argv := range [][]string{
		{"user-status", "-n", "20"}, {"session-status", "--lines=5"}, {"-n5", "seat-status"}, {"user-status", "-n", "0"},
		{"session-status", "-o", "short"}, {"user-status", "--output=json"}, {"-ocat", "user-status"},
	} {
		if _, err := parseArgs(argv); err != nil {
			t.Errorf("%v: %v, want accepted", argv, err)
		}
	}
	for _, argv := range [][]string{
		{"user-status", "--lines=x"}, {"user-status", "-o"}, {"user-status", "-o", "tall"}, {"user-status", "--output="},
	} {
		if _, err := parseArgs(argv); err == nil {
			t.Errorf("%v accepted", argv)
		}
	}
	if o, err := parseArgs([]string{"-o", "help"}); err != nil || !o.outputHelp {
		t.Errorf("-o help: %+v, %v", o, err)
	}
}

// Every mode -o accepts is one slinit-journalctl has, and the reverse: a
// mode it does not know would make the query fail, and show no lines.
func TestOutputModesAreJournalctls(t *testing.T) {
	src, err := os.ReadFile("../slinit-journalctl/main.go")
	if err != nil {
		t.Fatal(err)
	}
	var modes []string
	for _, m := range regexp.MustCompile(`(?m)^\tfmt\w+ +(?:outputFormat )?= "([a-z-]+)"$`).FindAllStringSubmatch(string(src), -1) {
		modes = append(modes, m[1])
	}
	ours := slices.Clone(journalOutputs)
	slices.Sort(ours)
	slices.Sort(modes)
	if len(modes) == 0 || !slices.Equal(ours, modes) {
		t.Errorf("-o takes %q, slinit-journalctl %q", ours, modes)
	}
}
