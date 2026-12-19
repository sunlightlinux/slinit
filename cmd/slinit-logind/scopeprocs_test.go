package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A process of a session may have made child cgroups in its scope and
// moved into them (a rootless container does): they are the session's
// all the same. Only the scope's own list was read, so a signal to the
// session missed them, TerminateSession gave them no SIGTERM before the
// SIGKILL, and with KillUserProcesses=yes a session whose last processes
// were there counted as empty and left them running.
func TestScopeProcsReadsChildCgroups(t *testing.T) {
	scope := filepath.Join(t.TempDir(), "c1")
	for dir, procs := range map[string]string{
		"":              "10\n11\n",
		"payload":       "",
		"payload/inner": "12\n",
		"other":         "13\n14\n",
	} {
		if err := os.MkdirAll(filepath.Join(scope, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scope, dir, "cgroup.procs"), []byte(procs), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := scopeProcs(scope)
	slices.Sort(got)
	if !slices.Equal(got, []int{10, 11, 12, 13, 14}) {
		t.Errorf("processes %v, want 10 to 14", got)
	}
	if got := scopeProcs(filepath.Join(scope, "gone")); len(got) != 0 {
		t.Errorf("a scope that is gone has %v", got)
	}
}
