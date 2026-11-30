package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
)

// TestLogin1Signatures checks every method and property slinit-logind
// serves against systemd's own description of org.freedesktop.login1
// (testdata/login1-signatures.txt, from tools/login1sigs): a method that
// takes or returns other types than systemd's, or a property of another
// type, is one a client written against systemd fails on, and nothing
// that tests the method's logic notices. What slinit-logind does not
// serve is listed as missing, which is allowed.
func TestLogin1Signatures(t *testing.T) {
	f, err := os.Open("testdata/login1-signatures.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want := map[string]string{} // "Iface method|property Name" -> signature
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := sc.Text()
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		fs := strings.Fields(l)
		key := fs[0] + " " + fs[1] + " " + fs[2]
		want[key] = strings.Join(fs[3:], " ")
	}

	got := map[string]string{}
	for iface, recv := range map[string]any{
		"Manager": &manager{}, "Session": &sessionObject{}, "User": &userObject{}, "Seat": &seatObject{},
	} {
		for _, m := range introspect.Methods(recv) {
			var in, out string
			for _, a := range m.Args {
				if a.Direction == "in" {
					in += a.Type
				} else {
					out += a.Type
				}
			}
			if in == "" {
				in = "-"
			}
			if out == "" {
				out = "-"
			}
			got[iface+" method "+m.Name] = in + " " + out
		}
	}
	for _, p := range managerPropSpec {
		got["Manager property "+p.Name] = p.Sig
	}
	for iface, sigs := range map[string][]introspect.Signal{"Manager": managerSignals, "Session": sessionSignals} {
		for _, sg := range sigs {
			var t string
			for _, a := range sg.Args {
				t += a.Type
			}
			if t == "" {
				t = "-"
			}
			got[iface+" signal "+sg.Name] = t
		}
	}
	for name, v := range sessionPropValues(SessionRecord{}) {
		got["Session property "+name] = dbus.SignatureOf(v).String()
	}
	orig := stateRoot
	stateRoot = t.TempDir()
	t.Cleanup(func() { stateRoot = orig })
	os.MkdirAll(filepath.Join(stateRoot, "sessions"), 0o755)
	m := &manager{}
	for name, p := range m.userPropsSpec(UserRecord{UID: 1000})[userIface] {
		got["User property "+name] = dbus.SignatureOf(p.Value).String()
	}
	for name, p := range m.seatPropsSpec("seat0")[seatIface] {
		got["Seat property "+name] = dbus.SignatureOf(p.Value).String()
	}

	var missing []string
	for key, sig := range want {
		g, ok := got[key]
		if !ok {
			missing = append(missing, key)
			continue
		}
		if g != sig {
			t.Errorf("%s: slinit-logind %q, systemd %q", key, g, sig)
		}
	}
	// What is allowed to be missing, and why; anything else missing is a
	// regression.
	allowed := map[string]bool{
		"Manager method AttachDevice": true, "Manager method FlushDevices": true, // multi-seat
	}
	for _, k := range missing {
		if !allowed[k] {
			t.Errorf("%s: systemd has it, slinit-logind does not", k)
		}
	}
}

// The systemd1 stub serves a handful of the Manager's methods; each must
// have systemd's signature (testdata from tools/login1sigs -service
// systemd1). The others are absent on purpose.
func TestSystemd1StubSignatures(t *testing.T) {
	b, err := os.ReadFile("testdata/systemd1-signatures.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		fs := strings.Fields(l)
		if len(fs) == 5 && fs[0] == "Manager" && fs[1] == "method" {
			want[fs[2]] = fs[3] + " " + fs[4]
		}
	}
	n := 0
	for _, m := range introspect.Methods(&systemd1Manager{}) {
		w, ok := want[m.Name]
		if !ok {
			continue // a stub-only helper or a method systemd dropped
		}
		n++
		var in, out string
		for _, a := range m.Args {
			if a.Direction == "in" {
				in += a.Type
			} else {
				out += a.Type
			}
		}
		if in == "" {
			in = "-"
		}
		if out == "" {
			out = "-"
		}
		if got := in + " " + out; got != w {
			t.Errorf("systemd1 Manager %s: stub %q, systemd %q", m.Name, got, w)
		}
	}
	if n < 20 {
		t.Errorf("only %d stub methods matched systemd's list; the test lost its subject", n)
	}
}
