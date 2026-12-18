package config

import (
	"slices"
	"testing"
)

func TestSystemdProperties(t *testing.T) {
	lines, _, err := SystemdProperties([]string{"MemoryMax=500M", "NoExecPaths=/", "LimitNOFILE=1024", "Nice=5"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"cgroup-memory-max = 524288000", "no-exec-paths = /", "rlimit-nofile = 1024", "nice = 5"} {
		if !slices.Contains(lines, want) {
			t.Errorf("lines %q lack %q", lines, want)
		}
	}
	for _, l := range lines {
		if l == "type = process" || l == "command = /bin/true" {
			t.Errorf("a bare unit's line came through: %q", l)
		}
	}
	for _, bad := range [][]string{{"NoEquals"}, {"=x"}, {"ExecStart=/bin/sh"}, {"Nice=5\nType=forking"}} {
		if _, _, err := SystemdProperties(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A property whose line the bare unit has too is kept: Type=simple's
// type = process overrides a caller's other type, StandardOutput=journal
// a caller's other logging.
func TestSystemdPropertiesBaselineKeys(t *testing.T) {
	for prop, want := range map[string]string{"StandardOutput=journal": "log-type = journal", "Type=simple": "type = process", "Type=oneshot": "type = scripted"} {
		lines, _, err := SystemdProperties([]string{prop})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(lines, want) {
			t.Errorf("%s: %q lacks %q", prop, lines, want)
		}
	}
}

// A property ending in a backslash is a line of its own: it used to take
// the next property for its continuation, which was then not set.
func TestSystemdPropertiesTrailingBackslash(t *testing.T) {
	for _, tc := range []struct{ val, want string }{
		{`end\`, `end\`}, {`end\\`, `end\\`}, {`end\\\`, `end\\\`},
	} {
		lines, _, err := SystemdProperties([]string{"SyslogIdentifier=" + tc.val, "User=nobody"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(lines, "run-as = nobody") {
			t.Errorf("SyslogIdentifier=%s swallowed User=nobody: %q", tc.val, lines)
		}
		if !slices.Contains(lines, "syslog-identifier = "+tc.want) {
			t.Errorf("SyslogIdentifier=%s: %q", tc.val, lines)
		}
		// The last one keeps its backslash as well.
		if last, _, err := SystemdProperties([]string{"SyslogIdentifier=" + tc.val}); err != nil ||
			!slices.Contains(last, "syslog-identifier = "+tc.want) {
			t.Errorf("SyslogIdentifier=%s alone: %q, %v", tc.val, last, err)
		}
	}
}

// %n and the like stay as written, as with systemd-run -p. They became the
// name of the temporary unit the properties are read through.
func TestSystemdPropertiesNameSpecifiersAreLiteral(t *testing.T) {
	for _, c := range "nNpPiIjJfdyY" {
		v := "%" + string(c)
		lines, warns, err := SystemdProperties([]string{"Environment=A=x" + v + "y", "StandardOutput=append:/log/" + v})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"environment = A=x" + v + "y", "logfile = /log/" + v} {
			if !slices.Contains(lines, want) {
				t.Errorf("%s: lines %q lack %q", v, lines, want)
			}
		}
		if len(warns) != 0 {
			t.Errorf("%s: warnings %v", v, warns)
		}
	}
}
