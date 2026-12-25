package bpfiface

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/sdwords"
)

// The lines of restrict-network-interfaces add up to what
// config_parse_restrict_network_interfaces makes of them: a name too many
// or too few opens or shuts an interface.
func FuzzListAdd(f *testing.F) {
	for _, s := range []string{
		"lo eth0\n~eth0", "~lo\nlo\neth1", "a,b , c\n\n~d", "lo\n~lo\n~eth0", "~", "all\nlo", "12\nlo:1", " ~a b", "a a\n~a",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, lines string) {
		if strings.ContainsAny(lines, "\x00\r\"'\\") {
			return // quotes are taken off before
		}
		var l List
		set, allow := map[string]bool{}, false
		for line := range strings.SplitSeq(lines, "\n") {
			before := l
			if err := l.Add(line); err != nil {
				if l.On != before.On || l.Deny != before.Deny || !slices.Equal(l.Names, before.Names) {
					t.Fatalf("%q: refused (%v), and yet %+v became %+v", line, err, before, l)
				}
				continue
			}
			value := strings.TrimSpace(line)
			if value == "" {
				set = map[string]bool{}
				continue
			}
			value, deny := strings.CutPrefix(value, "~")
			if len(set) == 0 {
				allow = !deny
			}
			words, _, _ := sdwords.Split(value, sdwords.Whitespace+",", false, -1)
			for _, w := range words {
				if ValidName(w) != nil {
					t.Fatalf("%q: accepted with %q", line, w)
				}
				if allow == !deny {
					set[w] = true
				} else {
					delete(set, w)
				}
			}
			if !l.On || l.Deny == allow || len(l.Names) != len(set) ||
				slices.ContainsFunc(l.Names, func(n string) bool { return !set[n] }) {
				t.Fatalf("%q: %+v, systemd: allow %v %v", lines, l, allow, set)
			}
		}
		if len(l.Names) > 0 && l.Names[0][0] != '~' { // which would read as the deny-list's
			var again List
			if err := again.Add(l.String()); err != nil || again.Deny != l.Deny || !slices.Equal(again.Names, l.Names) {
				t.Fatalf("%q is read back as %+v (%v), not %+v", l.String(), again, err, l)
			}
		}
	})
}
