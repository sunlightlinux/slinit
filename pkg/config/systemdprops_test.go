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
