package process

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// supplementary-groups without run-as reaches a service of root's, through
// the runner and without it.
func TestSupplementaryGroupsWithoutRunAs(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	dir := t.TempDir()
	runner := buildRunner(t)
	for name, p := range map[string]ExecParams{
		"direct": {}, "runner": {RunnerPath: runner, NoNewPrivs: true},
	} {
		out := filepath.Join(dir, name)
		p.Command = []string{"/bin/sh", "-c", "grep -E '^(Uid|Gid|Groups):' /proc/self/status | tr -s '\\t ' ' ' >" + out}
		p.SupplementaryGIDs = []uint32{3, 4}
		_, exit, err := StartProcess(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		<-exit
		b, err := os.ReadFile(out)
		if want := "Uid: 0 0 0 0\nGid: 0 0 0 0\nGroups: 3 4 \n"; err != nil || string(b) != want {
			t.Errorf("%s: %q, %v; want %q", name, b, err, want)
		}
	}
}
