package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// svcUID is the service's user in these tests: any id other than root
// that unshare --map-auto maps.
const svcUID = 1000

// inTwoUserNS re-runs the calling test as root of a user namespace that
// also maps the caller's subordinate ids (unshare --map-auto), in a
// private mount namespace, so a test has a second user to own a
// directory and plant a link in it. $BASE is a tmpfs root owns, a
// stand-in for the host's root directory:
//
//	$BASE/etc       root's, with a file "passwd"
//	$BASE/x         the service user's (a state directory)
//	$BASE/data      the service user's
//
// It returns true in the re-run and false in the caller.
func inTwoUserNS(t *testing.T) (base string, inside bool) {
	t.Helper()
	if base := os.Getenv("SLINIT_TEST_TWOUSERNS"); base != "" {
		if os.Geteuid() != 0 {
			t.Skip("not root inside the namespace")
		}
		return base, true
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare not available")
	}
	outer := []string{"--user", "--map-root-user", "--map-auto", "--mount"}
	if exec.Command(unshare, append(outer, "true")...).Run() != nil {
		t.Skip("unshare --map-auto --mount not permitted here (needs newuidmap and a range in /etc/subuid)")
	}
	base = t.TempDir()
	setup := `set -e
mount -t tmpfs -o mode=755 tmpfs "$BASE"
mkdir "$BASE/etc" "$BASE/x" "$BASE/data"
echo root > "$BASE/etc/passwd"
chown 1000:1000 "$BASE/x" "$BASE/data"
exec "$@"`
	args := append(outer, "sh", "-c", setup, "sh",
		os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")
	cmd := exec.Command(unshare, args...)
	cmd.Env = append(os.Environ(), "SLINIT_TEST_TWOUSERNS="+base, "BASE="+base)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("in the namespace: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "--- SKIP") {
		t.Skipf("skipped in the namespace:\n%s", out)
	}
	return base, false
}

// temporary-filesystem without mode= is mode 0755, as systemd's is, not
// the kernel's default 1777: on a path the service's user could not
// write before, it could write after.
func TestTemporaryFilesystemDefaultMode(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	for _, d := range []string{"/a", "/b", "/c"} {
		if err := os.Mkdir(base+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := applySandbox(sandboxSpec{temporaryFilesystem: []string{
		base + "/a", base + "/b:size=1m", base + "/c:mode=1777,size=1m"}}); err != nil {
		t.Fatal(err)
	}
	for d, want := range map[string]uint32{"/a": 0o755, "/b": 0o755, "/c": 0o1777} {
		var st unix.Stat_t
		if err := unix.Stat(base+d, &st); err != nil || st.Mode&0o7777 != want {
			t.Errorf("%s%s: mode %o (%v), want %o", base, d, st.Mode&0o7777, err, want)
		}
	}
}
