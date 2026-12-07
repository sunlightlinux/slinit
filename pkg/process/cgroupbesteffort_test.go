package process

import (
	"os"
	"path/filepath"
	"testing"
)

// A cgroup slinit gave the service on its own (a systemd unit with a
// resource directive and no Slice=, since 4.15.0) must not make a start
// fail that worked before, when that unit had no cgroup of its own and
// so nothing to delegate: on a read-only cgroup file system, as in many
// containers, delegate = yes is warned about and skipped. A cgroup the
// service asked for (slice or cgroup) keeps failing the start, as it
// has since delegate came in.
func TestImpliedCgroupDelegationIsBestEffort(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only directory anyway")
	}
	root := t.TempDir()
	withCgroupRoot(t, root)
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0o755)
	for _, implied := range []bool{true, false} {
		var warned []string
		skipped := false
		_, ch, err := StartProcess(ExecParams{
			Command:           []string{"/bin/true"},
			CgroupPath:        filepath.Join(root, "system.slice", "svc"),
			Delegate:          true,
			CgroupBestEffort:  implied,
			Warn:              func(m string) { warned = append(warned, m) },
			DelegationSkipped: func() { skipped = true },
		})
		if implied {
			if err != nil {
				t.Fatalf("implied cgroup: the start failed: %v", err)
			}
			ex := <-ch
			if ex.ExecErr != nil || ex.Status.ExitStatus() != 0 {
				t.Errorf("implied cgroup: exit %+v", ex)
			}
			if len(warned) == 0 {
				t.Error("implied cgroup: the skipped delegation was not warned about")
			}
			if !skipped {
				t.Error("implied cgroup: the service was not told the delegation was skipped")
			}
		} else if err == nil {
			<-ch
			t.Error("explicit cgroup: the start went on without the delegation it asked for")
		}
	}
}
