package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// elogindManagerProps is the property list from elogind's
// org.freedesktop.login1.Manager vtable (src/login/logind-dbus.c,
// manager_vtable), name and signature verbatim. Divergence from this
// list is what breaks `loginctl show` and the desktop power stacks, so
// it's pinned here rather than left to review.
var elogindManagerProps = map[string]string{
	"EnableWallMessages":               "b",
	"WallMessage":                      "s",
	"NAutoVTs":                         "u",
	"KillOnlyUsers":                    "as",
	"KillExcludeUsers":                 "as",
	"KillUserProcesses":                "b",
	"SessionCgroupPrefix":              "s",
	"RebootParameter":                  "s",
	"RebootToFirmwareSetup":            "b",
	"RebootToBootLoaderMenu":           "t",
	"RebootToBootLoaderEntry":          "s",
	"BootLoaderEntries":                "as",
	"IdleHint":                         "b",
	"IdleSinceHint":                    "t",
	"IdleSinceHintMonotonic":           "t",
	"BlockInhibited":                   "s",
	"BlockWeakInhibited":               "s",
	"DelayInhibited":                   "s",
	"InhibitDelayMaxUSec":              "t",
	"UserStopDelayUSec":                "t",
	"SleepOperation":                   "as",
	"HandlePowerKey":                   "s",
	"HandlePowerKeyLongPress":          "s",
	"HandleRebootKey":                  "s",
	"HandleRebootKeyLongPress":         "s",
	"HandleSuspendKey":                 "s",
	"HandleSuspendKeyLongPress":        "s",
	"HandleHibernateKey":               "s",
	"HandleHibernateKeyLongPress":      "s",
	"HandleLidSwitch":                  "s",
	"HandleLidSwitchExternalPower":     "s",
	"HandleLidSwitchDocked":            "s",
	"HandleSecureAttentionKey":         "s",
	"HoldoffTimeoutUSec":               "t",
	"IdleAction":                       "s",
	"IdleActionUSec":                   "t",
	"PreparingForShutdown":             "b",
	"PreparingForShutdownWithMetadata": "a{sv}",
	"PreparingForSleep":                "b",
	"ScheduledShutdown":                "(st)",
	"DesignatedMaintenanceTime":        "s",
	"Docked":                           "b",
	"LidClosed":                        "b",
	"OnExternalPower":                  "b",
	"RemoveIPC":                        "b",
	"RuntimeDirectorySize":             "t",
	"RuntimeDirectoryInodesMax":        "t",
	"InhibitorsMax":                    "t",
	"NCurrentInhibitors":               "t",
	"SessionsMax":                      "t",
	"NCurrentSessions":                 "t",
	"UserTasksMax":                     "t",
	"StopIdleSessionUSec":              "t",
}

// TestManagerPropCoverage pins our property set to elogind's: no
// missing names, no extras, same declared signatures.
func TestManagerPropCoverage(t *testing.T) {
	ours := map[string]string{}
	for _, mp := range managerPropSpec {
		if _, dup := ours[mp.Name]; dup {
			t.Errorf("duplicate property %q in managerPropSpec", mp.Name)
		}
		ours[mp.Name] = mp.Sig
	}

	for name, sig := range elogindManagerProps {
		got, ok := ours[name]
		if !ok {
			t.Errorf("missing property %q (elogind declares %q)", name, sig)
			continue
		}
		if got != sig {
			t.Errorf("property %q: signature %q, elogind declares %q", name, got, sig)
		}
	}
	for name := range ours {
		if _, ok := elogindManagerProps[name]; !ok {
			t.Errorf("property %q is not in elogind's Manager vtable", name)
		}
	}
}

// TestManagerPropSignatures checks each getter actually marshals to the
// signature the table declares. A Go `int` where the table says "t", or
// an anonymous struct where it says "(st)", produces a value loginctl
// rejects at parse time — and without a live bus that only shows up on
// the target machine.
func TestManagerPropSignatures(t *testing.T) {
	// Built the way main() builds it: the inhibitor-aggregation getters
	// read the registry, and a nil one is a misconfiguration worth
	// panicking on rather than papering over with a nil-safe receiver
	// that would silently report "nothing is inhibited".
	m := &manager{inhibitors: newInhibitRegistry()}
	for _, mp := range managerPropSpec {
		v := mp.Get(m)
		if v == nil {
			t.Errorf("%s: getter returned nil", mp.Name)
			continue
		}
		got := dbus.SignatureOf(v).String()
		if got != mp.Sig {
			t.Errorf("%s: getter marshals as %q, table declares %q", mp.Name, got, mp.Sig)
		}
	}
}

// TestManagerPropertiesGetAll covers the empty-interface call loginctl
// makes (`GetAll("")`), the explicit one, and rejection of a foreign
// interface.
func TestManagerPropertiesGetAll(t *testing.T) {
	p := &managerProperties{m: &manager{inhibitors: newInhibitRegistry()}}

	for _, name := range []string{"", iface} {
		all, err := p.GetAll(name)
		if err != nil {
			t.Fatalf("GetAll(%q): %v", name, err)
		}
		if len(all) != len(managerPropSpec) {
			t.Errorf("GetAll(%q): %d properties, want %d", name, len(all), len(managerPropSpec))
		}
		if _, ok := all["NCurrentSessions"]; !ok {
			t.Errorf("GetAll(%q): NCurrentSessions absent", name)
		}
	}

	if _, err := p.GetAll("org.example.Other"); err == nil {
		t.Error("GetAll on a foreign interface should fail")
	}
}

func TestManagerPropertiesGet(t *testing.T) {
	p := &managerProperties{m: &manager{inhibitors: newInhibitRegistry()}}

	v, err := p.Get("", "SessionsMax")
	if err != nil {
		t.Fatalf("Get(SessionsMax): %v", err)
	}
	if got := v.Value().(uint64); got != 8192 {
		t.Errorf("SessionsMax = %d, want 8192", got)
	}

	if _, err := p.Get("", "NoSuchProperty"); err == nil {
		t.Error("Get of an unknown property should fail")
	}
}

// TestManagerPropertiesSet covers the two writable properties and the
// read-only rejection every other one must give.
func TestManagerPropertiesSet(t *testing.T) {
	m := &manager{inhibitors: newInhibitRegistry()}
	p := &managerProperties{m: m}

	if err := p.Set(asRoot(t), "", "WallMessage", dbus.MakeVariant("system going down")); err != nil {
		t.Fatalf("Set(WallMessage): %v", err)
	}
	if m.wallMessage != "system going down" {
		t.Errorf("wallMessage = %q, want %q", m.wallMessage, "system going down")
	}
	v, _ := p.Get("", "WallMessage")
	if got := v.Value().(string); got != "system going down" {
		t.Errorf("WallMessage reads back %q", got)
	}

	if err := p.Set(asRoot(t), "", "EnableWallMessages", dbus.MakeVariant(true)); err != nil {
		t.Fatalf("Set(EnableWallMessages): %v", err)
	}
	if !m.enableWallMessages {
		t.Error("enableWallMessages not stored")
	}

	// Wrong type must not clobber the stored value.
	if err := p.Set(asRoot(t), "", "WallMessage", dbus.MakeVariant(uint32(7))); err == nil {
		t.Error("Set(WallMessage) with a uint32 should fail")
	}
	if m.wallMessage != "system going down" {
		t.Errorf("failed Set clobbered wallMessage to %q", m.wallMessage)
	}

	if err := p.Set(asRoot(t), "", "SessionsMax", dbus.MakeVariant(uint64(1))); err != prop.ErrReadOnly {
		t.Errorf("Set on a read-only property returned %v, want ErrReadOnly", err)
	}
}

// TestManagerIntrospectProps checks the XML the desktop stacks discover
// us with: one entry per property, correct access mode, and an
// EmitsChangedSignal annotation on every entry.
func TestManagerIntrospectProps(t *testing.T) {
	props := managerIntrospectProps()
	if len(props) != len(managerPropSpec) {
		t.Fatalf("%d introspection entries, want %d", len(props), len(managerPropSpec))
	}
	writable := map[string]bool{"EnableWallMessages": true, "WallMessage": true}
	for _, ip := range props {
		want := "read"
		if writable[ip.Name] {
			want = "readwrite"
		}
		if ip.Access != want {
			t.Errorf("%s: access %q, want %q", ip.Name, ip.Access, want)
		}
		if len(ip.Annotations) != 1 ||
			ip.Annotations[0].Name != "org.freedesktop.DBus.Property.EmitsChangedSignal" {
			t.Errorf("%s: missing EmitsChangedSignal annotation", ip.Name)
			continue
		}
		switch ip.Annotations[0].Value {
		case "const", "true", "false":
		default:
			t.Errorf("%s: EmitsChangedSignal = %q", ip.Name, ip.Annotations[0].Value)
		}
	}
}

func TestRuntimeDirectorySize(t *testing.T) {
	// 10% of RAM on any machine that can run the test suite is well
	// above the 1 MiB floor, and the inodes divisor must not truncate
	// to zero.
	if got := runtimeDirectorySize(); got < 1024*1024 {
		t.Errorf("runtimeDirectorySize() = %d, implausibly small", got)
	}
}

// TestSleepOperations guards the ordering contract: Manager.Sleep picks
// the first entry, and it writes "mem", so "suspend" must never trail
// "hibernate".
func TestSleepOperations(t *testing.T) {
	ops := sleepOperations()
	for i, op := range ops {
		switch op {
		case "suspend":
			if i != 0 {
				t.Errorf("suspend at index %d, want 0 (%v)", i, ops)
			}
		case "hibernate":
		default:
			t.Errorf("unexpected sleep operation %q — Manager.Sleep only writes /sys/power/state", op)
		}
	}
}

// NCurrentInhibitors counted files under the state directory's
// inhibitors/, which nothing writes — the locks live in memory — so it
// was always 0.
func TestNCurrentInhibitorsCountsHeldLocks(t *testing.T) {
	orig := stateRoot
	stateRoot = t.TempDir()
	t.Cleanup(func() { stateRoot = orig })
	m := &manager{inhibitors: newInhibitRegistry()}
	a := addDirect(t, m.inhibitors, "sleep", "delay")
	defer a.Close()
	b := addDirect(t, m.inhibitors, "shutdown:idle", "block")
	defer b.Close()

	v, err := (&managerProperties{m: m}).Get("", "NCurrentInhibitors")
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Value().(uint64); got != 2 {
		t.Errorf("NCurrentInhibitors=%d with 2 locks held", got)
	}
}

// TestSessionCgroupPrefix: the property is where CreateSession really
// puts a session, relative to the cgroupfs root, and that is the root,
// which is what findSessionByCgroup and libelogind's first-component
// parse rely on.
func TestSessionCgroupPrefix(t *testing.T) {
	m := &manager{inhibitors: newInhibitRegistry()}
	var got any
	for _, mp := range managerPropSpec {
		if mp.Name == "SessionCgroupPrefix" {
			got = mp.Get(m)
		}
	}
	prefix, ok := got.(string)
	if !ok {
		t.Fatalf("SessionCgroupPrefix = %#v, want a string", got)
	}
	if prefix != "" {
		t.Errorf("SessionCgroupPrefix = %q, want \"\" (sessions at the cgroup root)", prefix)
	}
	if want := filepath.Join("/sys/fs/cgroup", prefix, "c7"); sessionScopePath("c7") != want {
		t.Errorf("session scope %q, property says %q", sessionScopePath("c7"), want)
	}
	if sessionScopePath("c7") != "/sys/fs/cgroup/c7" {
		t.Errorf("session scope %q, want /sys/fs/cgroup/c7", sessionScopePath("c7"))
	}
}

// TestSessionCgroupPrefixKey: logind.conf's SessionCgroupPrefix= is
// reported when it asks for a layout this daemon does not make, and an
// empty one (elogind's default) is accepted quietly.
func TestSessionCgroupPrefixKey(t *testing.T) {
	c := defaultButtonConfig()
	c.parseFile("[Login]\nSessionCgroupPrefix=\n", "a.conf")
	if len(c.Warnings) != 0 {
		t.Errorf("empty prefix warned: %v", c.Warnings)
	}
	c.parseFile("[Login]\nSessionCgroupPrefix=host\n", "b.conf")
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "SessionCgroupPrefix") ||
		!strings.Contains(c.Warnings[0], "not supported") {
		t.Errorf("warnings %v, want one naming SessionCgroupPrefix as not supported", c.Warnings)
	}
}
