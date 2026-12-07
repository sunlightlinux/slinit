package dirtrust

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// FollowBelowBase follows only a link a trusted user made, directly in a
// base only trusted users can write, not as the leaf. The link owned by
// someone else needs a second user: the test re-runs itself as root of
// a user namespace with the user's subordinate ids mapped (unshare
// --map-auto), and is skipped where there are none.
func TestFollowBelowBase(t *testing.T) {
	if os.Getenv("DIRTRUST_IN_NS") == "" {
		unshare, err := exec.LookPath("unshare")
		if err != nil {
			t.Skip("no unshare")
		}
		if exec.Command(unshare, "--user", "--map-root-user", "--map-auto", "true").Run() != nil {
			t.Skip("unshare --map-auto not permitted (no subordinate ids)")
		}
		cmd := exec.Command(unshare, "--user", "--map-root-user", "--map-auto",
			os.Args[0], "-test.run=^TestFollowBelowBase$", "-test.v")
		cmd.Env = append(os.Environ(), "DIRTRUST_IN_NS=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("in user namespace: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "--- SKIP") {
			t.Skipf("in user namespace:\n%s", out)
		}
		return
	}
	base := t.TempDir()
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"admin", "other"} {
		if err := os.Symlink("/tmp", filepath.Join(base, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Lchown(filepath.Join(base, "other"), 1000, 1000); err != nil {
		t.Skipf("no second user mapped: %v", err)
	}
	fd, err := unix.Open(base, unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	for _, c := range []struct {
		name       string
		i, from    int
		last, want bool
		why        string
	}{
		{"admin", 3, 3, false, true, "an admin's link directly in the base"},
		{"admin", 4, 3, false, false, "a link deeper than the base"},
		{"admin", 3, 3, true, false, "the leaf"},
		{"other", 3, 3, false, false, "a link another user made"},
	} {
		if got := FollowBelowBase(fd, c.name, c.i, c.from, c.last); got != c.want {
			t.Errorf("%s: followed = %v; want %v", c.why, got, c.want)
		}
	}
}
