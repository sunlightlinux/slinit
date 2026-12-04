package config

import (
	"strings"
	"testing"
)

// WorkingDirectory=-/path means "this directory, and no error if it is
// missing" (systemd.exec(5)); the "-" is not part of the path. slinit's
// working-dir has no such prefix, so a converted unit must carry the bare
// path (or none), never "-/path", which chdir resolves relative to the
// cwd and fails the start.
func TestWorkingDirectoryDashPrefix(t *testing.T) {
	lines, _ := convertService(t, "WorkingDirectory=-/var/lib/hunt-nonexistent-dir\n")
	for _, l := range lines {
		if strings.HasPrefix(l, "working-dir") && strings.Contains(l, "= -") {
			t.Errorf("the '-' prefix leaked into the path: %q", l)
		}
	}
}
