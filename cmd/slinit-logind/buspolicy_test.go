package main

import (
	"encoding/xml"
	"os"
	"reflect"
	"sort"
	"testing"
)

// notYetImplemented are the methods systemd-logind's bus policy opens to
// everyone that slinit-logind does not serve. The shipped policy lists
// them anyway (see the comment in the file); implementing one means
// removing it here.
var notYetImplemented = map[string]bool{
	"Manager.AttachDevice":               true,
	"Manager.CancelScheduledShutdown":    true,
	"Manager.CanRebootParameter":         true,
	"Manager.CanRebootToBootLoaderEntry": true,
	"Manager.CanRebootToBootLoaderMenu":  true,
	"Manager.CanRebootToFirmwareSetup":   true,
	"Manager.FlushDevices":               true,
	"Manager.ListSessionsEx":             true,
	"Manager.ScheduleShutdown":           true,
	"Manager.SetRebootParameter":         true,
	"Manager.SetRebootToBootLoaderEntry": true,
	"Manager.SetRebootToBootLoaderMenu":  true,
	"Manager.SetRebootToFirmwareSetup":   true,
	"Manager.SetWallMessage":             true,
	"Session.SetBrightness":              true,
	"Session.SetClass":                   true,
	"Session.SetDisplay":                 true,
	"Session.SetTTY":                     true,
	"Session.SetType":                    true,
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
	if want := []string{chvtAction}; !reflect.DeepEqual(got, want) {
		t.Errorf("policy declares %v, daemon asks %v", got, want)
	}
}
