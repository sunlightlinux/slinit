package config

import (
	"strings"
	"testing"
)

// What [Install] says decides whether a timer's service also starts at
// boot, and what it says that slinit does not do is told.
func TestSystemdInstallSection(t *testing.T) {
	for _, tc := range []struct {
		name, install, dropin string
		manual                bool
		warn, noWarn          string
	}{
		{name: "none", manual: true, noWarn: "[Install]"},
		{name: "wanted", install: "WantedBy=multi-user.target\n", warn: "WantedBy=multi-user.target"},
		{name: "upheld", install: "UpheldBy=multi-user.target\n", warn: "UpheldBy=multi-user.target"},
		{name: "taken back by a drop-in", install: "WantedBy=multi-user.target\n", dropin: "[Install]\nWantedBy=\n", manual: true},
		{name: "one of two taken back", install: "WantedBy=a.target\nRequiredBy=b.target\n", dropin: "[Install]\nWantedBy=\n"},
		{name: "taken back and given anew", install: "WantedBy=a.target\n", dropin: "[Install]\nWantedBy=\nWantedBy=b.target\n"},
		{name: "also others", install: "Also=foo.timer bar.service foo.socket bar.socket\n", manual: true, warn: "Also=bar.service bar.socket"},
		{name: "also its own", install: "Also=foo.timer foo.socket\n", manual: true, noWarn: "Also="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\n")
			if tc.dropin != "" {
				writeUnit(t, dir+"/foo.service.d", "x.conf", tc.dropin)
			}
			unit := "[Service]\nExecStart=/bin/true\n"
			if tc.install != "" {
				unit += "[Install]\n" + tc.install
			}
			desc, warns := sockConvert(t, dir, unit)
			if desc.ManualStart != tc.manual {
				t.Errorf("manual = %v, want %v", desc.ManualStart, tc.manual)
			}
			var b strings.Builder
			for _, w := range warns {
				b.WriteString(w.Msg + "\n")
			}
			if !strings.Contains(b.String(), tc.warn) || tc.noWarn != "" && strings.Contains(b.String(), tc.noWarn) {
				t.Errorf("notes:\n%swant %q, not %q", b.String(), tc.warn, tc.noWarn)
			}
		})
	}
}
