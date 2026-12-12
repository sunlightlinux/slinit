package main

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// notYetImplemented are the methods systemd-logind's bus policy opens to
// everyone that slinit-logind does not serve. The shipped policy lists
// them anyway (see the comment in the file); implementing one means
// removing it here.
var notYetImplemented = map[string]bool{
	"Manager.AttachDevice": true,
	"Manager.FlushDevices": true,
}

type busRule struct {
	Own         string `xml:"own,attr"`
	Destination string `xml:"send_destination,attr"`
	Interface   string `xml:"send_interface,attr"`
	Member      string `xml:"send_member,attr"`
	Receive     string `xml:"receive_sender,attr"`
}

type busPolicy struct {
	User    string    `xml:"user,attr"`
	Context string    `xml:"context,attr"`
	Allow   []busRule `xml:"allow"`
	Deny    []busRule `xml:"deny"`
}

// TestBusPolicy checks the login1 bus policy slinit ships: only root
// owns the name, the default context starts from a deny, and every
// login1 method it opens is one slinit-logind serves or one recorded in
// notYetImplemented, so the list and the daemon cannot drift apart.
//
// Its deny also covers the systemd1 stub, which is on the same
// connection, so the file must itself open, after the deny, the stub
// methods the systemd1 file opens to everyone: the bus reads the two
// files in no defined order, and when it read this one second polkitd's
// GetUnitByPIDFD was refused at every authorization check.
func TestBusPolicy(t *testing.T) {
	b, err := os.ReadFile("../../data/dbus-1/system.d/org.freedesktop.login1.slinit-logind.conf")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Policies []busPolicy `xml:"policy"`
	}
	if err := xml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	types := map[string]reflect.Type{
		"Manager": reflect.TypeOf(&manager{}),
		"Session": reflect.TypeOf(&sessionObject{}),
		"Seat":    reflect.TypeOf(&seatObject{}),
		"User":    reflect.TypeOf(&userObject{}),
	}
	var sawDefault bool
	var stub []string
	listed := map[string]bool{}
	for _, p := range cfg.Policies {
		for _, r := range p.Allow {
			if r.Own != "" && p.User != "root" {
				t.Errorf("policy %+v lets a non-root owner take %s", p, r.Own)
			}
		}
		if p.Context != "default" {
			continue
		}
		sawDefault = true
		if len(p.Deny) != 1 || p.Deny[0].Destination != "org.freedesktop.login1" || p.Deny[0].Interface != "" {
			t.Errorf("default context must start from one blanket deny, got %+v", p.Deny)
		}
		for _, r := range p.Allow {
			if r.Receive != "" {
				continue
			}
			if r.Destination == systemd1BusName {
				if r.Interface != systemd1Iface || r.Member == "" {
					t.Errorf("rule opens more of the systemd1 stub than a Manager method: %+v", r)
				}
				stub = append(stub, r.Member)
				continue
			}
			if r.Destination != "org.freedesktop.login1" {
				t.Errorf("rule for another destination: %+v", r)
				continue
			}
			switch r.Interface {
			case "org.freedesktop.DBus.Introspectable", "org.freedesktop.DBus.Peer":
				continue
			case "org.freedesktop.DBus.Properties":
				if r.Member != "Get" && r.Member != "GetAll" {
					t.Errorf("default context may only read properties, got %+v", r)
				}
				continue
			}
			if r.Member == "" {
				t.Errorf("rule opens a whole interface: %+v", r)
				continue
			}
			short := r.Interface[len("org.freedesktop.login1."):]
			typ, ok := types[short]
			if !ok {
				t.Errorf("unknown interface %s", r.Interface)
				continue
			}
			key := short + "." + r.Member
			listed[key] = true
			_, has := typ.MethodByName(r.Member)
			switch {
			case has && notYetImplemented[key]:
				t.Errorf("%s is implemented now; remove it from notYetImplemented", key)
			case !has && !notYetImplemented[key]:
				t.Errorf("policy opens %s, which slinit-logind does not serve", key)
			}
		}
	}
	if !sawDefault {
		t.Fatal("no default-context policy")
	}
	sort.Strings(stub)
	if want := systemd1OpenMethods(t); !reflect.DeepEqual(stub, want) {
		t.Errorf("after its deny the login1 policy opens systemd1 methods %v; the systemd1 policy opens %v", stub, want)
	}
	var stale []string
	for k := range notYetImplemented {
		if !listed[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	for _, k := range stale {
		t.Errorf("notYetImplemented names %s, which the policy does not list", k)
	}
}

// TestSystemd1BusPolicy checks the bus policy for the systemd1 stub:
// only root owns the name or reaches it in full, and the Manager methods
// it opens to everyone are exactly the stub's methods that take no
// sender, the ones that cannot tell callers apart and so answer everyone
// alike. A new method that checks its caller stays root's; one that
// cannot must be opened here or given a sender.
//
// It must hold no deny: slinit-logind owns login1 and systemd1 on one
// connection, a send_destination rule matches every name that connection
// owns, and a deny here once refused every login1 call on sl-demo1. Its
// allows override the login1 file's blanket deny only when the bus reads
// this file second, which nothing guarantees, so the login1 file repeats
// them (TestBusPolicy).
func TestSystemd1BusPolicy(t *testing.T) {
	const dest = "org.freedesktop.systemd1"
	const file = "org.freedesktop.systemd1.slinit-logind.conf"
	b, err := os.ReadFile("../../data/dbus-1/system.d/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Policies []busPolicy `xml:"policy"`
	}
	if err := xml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	var opened []string
	var rootOwns, sawDefault bool
	for _, p := range cfg.Policies {
		if len(p.Deny) > 0 {
			t.Errorf("policy %+v holds a deny, which would also refuse login1 calls", p)
		}
		for _, r := range p.Allow {
			if r.Own != "" {
				if p.User != "root" {
					t.Errorf("policy %+v lets a non-root owner take %s", p, r.Own)
				}
				rootOwns = rootOwns || r.Own == dest
			}
		}
		if p.Context != "default" {
			continue
		}
		sawDefault = true
		for _, r := range p.Allow {
			if r.Receive != "" {
				continue
			}
			if r.Destination != dest {
				t.Errorf("rule for another destination: %+v", r)
				continue
			}
			switch r.Interface {
			case "org.freedesktop.DBus.Introspectable", "org.freedesktop.DBus.Peer":
				continue
			case systemd1Iface:
				if r.Member == "" {
					t.Errorf("rule opens the whole Manager interface: %+v", r)
					continue
				}
				opened = append(opened, r.Member)
			default:
				t.Errorf("default context opens %+v", r)
			}
		}
	}
	if !rootOwns {
		t.Error("root may not own org.freedesktop.systemd1")
	}
	if !sawDefault {
		t.Fatal("no default-context policy")
	}

	sender := reflect.TypeOf(dbus.Sender(""))
	var blind []string
	typ := reflect.TypeOf(&systemd1Manager{})
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		takesSender := false
		for j := 1; j < m.Type.NumIn(); j++ {
			takesSender = takesSender || m.Type.In(j) == sender
		}
		if !takesSender {
			blind = append(blind, m.Name)
		}
	}
	sort.Strings(opened)
	sort.Strings(blind)
	if !reflect.DeepEqual(opened, blind) {
		t.Errorf("default context opens %v; the stub's methods without a sender are %v", opened, blind)
	}
}

// systemd1OpenMethods are the Manager methods the systemd1 policy opens
// to everyone, sorted.
func systemd1OpenMethods(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile("../../data/dbus-1/system.d/org.freedesktop.systemd1.slinit-logind.conf")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Policies []busPolicy `xml:"policy"`
	}
	if err := xml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range cfg.Policies {
		if p.Context != "default" {
			continue
		}
		for _, r := range p.Allow {
			if r.Interface == systemd1Iface && r.Member != "" {
				out = append(out, r.Member)
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestPolkitPolicy: the shipped polkit policy declares exactly the
// actions slinit-logind asks polkitd about.
func TestPolkitPolicy(t *testing.T) {
	b, err := os.ReadFile("../../data/polkit-1/actions/org.freedesktop.login1.slinit-logind.policy")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Actions []struct {
			ID string `xml:"id,attr"`
		} `xml:"action"`
	}
	if err := xml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range cfg.Actions {
		got = append(got, a.ID)
	}
	want := append([]string{chvtAction, firmwareSetupAction, rebootParameterAction,
		manageAction, lockSessionsAction, setSelfLingerAction, setUserLingerAction,
		bootLoaderMenuAction, bootLoaderEntryAction, setWallMessageAction}, powerActions()...)
	for a := range inhibitActions {
		want = append(want, a)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("policy declares %v, daemon asks %v", got, want)
	}
}

// systemdLogin1Errors are the error names systemd-logind 262 sends,
// taken from its binaries. Clients match on them, so slinit-logind sends
// the same name wherever systemd has one.
var systemdLogin1Errors = map[string]bool{
	"BlockedByInhibitorLock": true, "DesignatedMaintenanceTimeNotScheduled": true,
	"DeviceIsTaken": true, "DeviceNotTaken": true, "NoSessionForPID": true,
	"NoSuchSeat": true, "NoSuchSession": true, "NoSuchUser": true,
	"NotInControl": true, "NotYourDevice": true, "NoUserForPID": true,
	"OperationInProgress": true, "SessionBusy": true, "SessionNotOnSeat": true,
	"SleepVerbNotSupported": true,
}

// TestErrorNames: every org.freedesktop.login1 error the daemon sends is
// systemd's name. Until 4.4.0 they were all .Error.NoSuchSession and the
// like, which no client written against systemd matches; until 4.15.0
// five conditions systemd answers with an errno had names of slinit's
// own under .Error., which sd-bus clients read back as EIO.
func TestErrorNames(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`NewError\(\s*"org\.freedesktop\.login1\.([A-Za-z.]+)"`)
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			seen++
			name := m[1]
			if !systemdLogin1Errors[name] {
				t.Errorf("%s: org.freedesktop.login1.%s is not a systemd-logind error name", f, name)
			}
		}
	}
	if seen < 20 {
		t.Fatalf("found only %d error names; the pattern no longer matches the code", seen)
	}
}

// The built-in fallback for the single-action calls must be what the
// shipped policy declares, or a machine without polkitd allows what one
// with it would refuse.
func TestActionDefaultsMatchPolicy(t *testing.T) {
	b, err := os.ReadFile("../../data/polkit-1/actions/org.freedesktop.login1.slinit-logind.policy")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Actions []struct {
			ID     string `xml:"id,attr"`
			Active string `xml:"defaults>allow_active"`
		} `xml:"action"`
	}
	if err := xml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, a := range cfg.Actions {
		may, ok := actionActiveMay[a.ID]
		if !ok {
			continue
		}
		seen++
		if may != (a.Active == "yes") {
			t.Errorf("%s: policy allow_active=%s, built-in fallback allows the active user: %v", a.ID, a.Active, may)
		}
	}
	if seen != len(actionActiveMay) {
		t.Errorf("policy declares %d of the %d single-action calls", seen, len(actionActiveMay))
	}
}
