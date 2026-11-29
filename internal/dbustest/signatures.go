package dbustest

import (
	"bufio"
	"os"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5/introspect"
)

// CheckSignatures compares an object's methods and properties with
// systemd's description of the interface, as tools/login1sigs extracts it
// into file: every method systemd lists must exist with the same in and
// out signature, and every property with the same type, except those
// named in missingOK. iface is the label the file uses (the service
// name for a single-interface service, e.g. "hostname1"); props maps
// property names to signatures.
func CheckSignatures(t *testing.T, file, iface string, recv any, props map[string]string, missingOK ...string) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := map[string]string{}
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
		got["method "+m.Name] = in + " " + out
	}
	for name, sig := range props {
		got["property "+name] = sig
	}
	allowed := map[string]bool{}
	for _, k := range missingOK {
		allowed[k] = true
	}
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 4 || strings.HasPrefix(fs[0], "#") || fs[0] != iface {
			continue
		}
		n++
		key, want := fs[1]+" "+fs[2], strings.Join(fs[3:], " ")
		g, ok := got[key]
		switch {
		case !ok && !allowed[fs[2]]:
			t.Errorf("%s %s: systemd has it, this daemon does not", iface, key)
		case ok && g != want:
			t.Errorf("%s %s: served as %q, systemd's is %q", iface, key, g, want)
		}
	}
	if n == 0 {
		t.Fatalf("%s: no entries for %s", file, iface)
	}
}
