package journal

import "testing"

// journalctl -u takes a unit name with or without its ".service"
// suffix, and a glob pattern (it mangles the name, and matches a
// pattern against the units the journal has). slinit names a service
// without the suffix, so "-u sshd.service", the form most scripts and
// guides use, and "-u 'getty@*'" matched nothing.
func TestQueryFilterUnitNames(t *testing.T) {
	for _, tc := range []struct {
		unit, event string
		want        bool
	}{
		{"sshd", "sshd", true},
		{"sshd.service", "sshd", true},
		{"sshd.service", "sshd.service", true},
		// An entry recorded under the suffix name, by a release in which
		// NAME.service was a service of its own, is the service's.
		{"sshd", "sshd.service", true},
		{"ngin?", "nginx.service", true},
		{"getty@tty?", "getty@tty1.service", true},
		{"sshd", "sshd2.service", false},
		{"sshd.service", "sshd.service.service", false},
		{"sshd", "sshd2", false},
		{"sshd.service", "sshd2", false},
		{"ngin*", "nginx", true},
		{"nginx*.service", "nginx-proxy", true},
		{"getty@*", "getty@tty1", true},
		{"getty@tty?", "getty@tty1", true},
		{"getty@*", "getty", false},
		{"[ab]ash", "bash", true},
		{"[", "[", true},  // not a pattern (it does not parse): the name itself
		{"[", "x", false}, // and nothing else
		{"*", "", false},  // an entry without a unit belongs to none
	} {
		f := QueryFilter{MinPriority: -1, Units: []string{tc.unit}}
		if got := f.Match(&Event{Ts: 1, Unit: tc.event}); got != tc.want {
			t.Errorf("-u %q on unit %q: %v, want %v", tc.unit, tc.event, got, tc.want)
		}
		// Compiled, as the server and the client match: the same
		// verdict, except that a pattern that does not parse is refused.
		if err := f.CompileUnits(); err != nil {
			if tc.unit != "[" {
				t.Errorf("-u %q: %v", tc.unit, err)
			}
			continue
		}
		if got := f.Match(&Event{Ts: 1, Unit: tc.event}); got != tc.want {
			t.Errorf("compiled -u %q on unit %q: %v, want %v", tc.unit, tc.event, got, tc.want)
		}
	}
}
