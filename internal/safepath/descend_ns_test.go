package safepath

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// inRootOnlyNS re-runs the test as root of a user namespace that maps
// only the test's own uid (unshare --map-root-user, no subordinate ids):
// there the host's / and /tmp show as the overflow uid, a user other
// than root and self, while what the test makes is root's. A walk from
// / into t.TempDir() then takes chase's plain descent, from an untrusted
// directory into a trusted one, with a single uid. It returns false in
// the parent, which has checked the child's result.
func inRootOnlyNS(t *testing.T) bool {
	t.Helper()
	if os.Getenv("SAFEPATH_IN_NS") != "" {
		var st unix.Stat_t
		if err := unix.Stat("/tmp", &st); err != nil || st.Uid == 0 || os.Geteuid() != 0 {
			t.Skip("/tmp is not another user's here")
		}
		return true
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare")
	}
	if exec.Command(unshare, "--user", "--map-root-user", "true").Run() != nil {
		t.Skip("unshare --map-root-user not permitted")
	}
	cmd := exec.Command(unshare, "--user", "--map-root-user",
		os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "SAFEPATH_IN_NS=1")
	out, err := cmd.CombinedOutput()
	t.Logf("in user namespace:\n%s", out)
	if err != nil {
		t.Fatalf("in user namespace: %v", err)
	}
	if strings.Contains(string(out), "--- SKIP") {
		t.Skip("skipped in the user namespace")
	}
	return false
}

func tempDirUnderTmp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "safepath-ns")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// A directory root owns below another user's is reached by plain
// descent, unless it is on FUSE, whose owners the mounting user's
// daemon makes up.
func TestPlainDescentRefusedOnFUSE(t *testing.T) {
	if !inRootOnlyNS(t) {
		return
	}
	d := tempDirUnderTmp(t)
	p := filepath.Join(d, "sub", "f")
	fd, _, err := MkdirParentFor(p, 0o755, 0)
	if err != nil {
		t.Fatalf("plain descent from /tmp (overflow uid) into root's %s: %v", d, err)
	}
	unix.Close(fd)
	old := onFUSE
	onFUSE = func(int) bool { return true }
	defer func() { onFUSE = old }()
	if fd, _, err := OpenParentFor(p, 0); err == nil {
		unix.Close(fd)
		t.Error("plain descent into a directory on FUSE")
	}
}

// onFUSE is false for an ordinary directory and true when fstatfs fails
// (it cannot be told); a real FUSE mount is not available to a test.
func TestOnFUSE(t *testing.T) {
	fd, err := unix.Open(t.TempDir(), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if onFUSE(fd) {
		t.Error("a temporary directory reported as FUSE")
	}
	if !onFUSE(-1) {
		t.Error("an fstatfs failure reported as not FUSE")
	}
}

// ".." taken out of another user's directory taints the walk: no later
// step descends from that user's directory into root's, though the same
// path without the detour does. The *For entry points Clean the path,
// so the ".." that reaches chase is a leading one of a relative path
// (or one in a root-owned link's target); from /tmp, "../tmp/..." goes
// up out of the overflow uid's /tmp.
func TestPlainDescentRefusedAfterDotDot(t *testing.T) {
	if !inRootOnlyNS(t) {
		return
	}
	d := tempDirUnderTmp(t)
	if err := os.Mkdir(filepath.Join(d, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	fd, _, err := OpenParentFor(filepath.Join(d, "sub", "f"), 0)
	if err != nil {
		t.Fatalf("without the detour: %v", err)
	}
	unix.Close(fd)
	t.Chdir("/tmp")
	detour := filepath.Join("..", d, "sub", "f")
	if !strings.HasPrefix(detour, "../tmp/") {
		t.Fatalf("detour %s", detour)
	}
	if fd, _, err := OpenParentFor(detour, 0); err == nil {
		unix.Close(fd)
		t.Errorf("%s: descended after .. out of another user's directory", detour)
	}
}

// Root's own link in another user's directory is refused (that user
// could have hard-linked any root-owned link there), and the error tells
// the operator what to change.
func TestRootLinkInUserDirRefusedWithHint(t *testing.T) {
	if !inRootOnlyNS(t) {
		return
	}
	d := tempDirUnderTmp(t)
	link := d + ".link"
	if err := os.Symlink(d, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	fd, _, err := OpenParentFor(filepath.Join(link, "f"), 0)
	if err == nil {
		unix.Close(fd)
		t.Fatal("followed root's link in the overflow uid's /tmp")
	}
	if !strings.Contains(err.Error(), "name the link's target in the configuration") {
		t.Errorf("no hint: %v", err)
	}
	// The strict rule (tmpfiles, checkpath) keeps its message.
	if fd, err := OpenDir(link); err == nil {
		unix.Close(fd)
		t.Fatal("OpenDir followed it")
	} else if strings.Contains(err.Error(), "configuration") {
		t.Errorf("hint on the strict rule: %v", err)
	}
}
