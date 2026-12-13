package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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

// userLink makes link -> target, owned by the service's user.
func userLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(link, svcUID, svcUID); err != nil {
		t.Fatal(err)
	}
}

// etcUntouched fails when $BASE/etc is no longer what the setup made: a
// mount landed on it, or its flags changed.
func etcUntouched(t *testing.T, base, what string) {
	t.Helper()
	b, err := os.ReadFile(base + "/etc/passwd")
	if err != nil || string(b) != "root\n" {
		t.Errorf("%s: %s/etc/passwd is %q, %v: a mount landed on etc", what, base, b, err)
	}
	var st unix.Stat_t
	if err := unix.Stat(base+"/etc", &st); err != nil || st.Uid != 0 || st.Mode&0o7777 != 0o755 {
		t.Errorf("%s: %s/etc is now owner %d mode %o (%v)", what, base, st.Uid, st.Mode&0o7777, err)
	}
	if n := mountsAt(t, base+"/etc"); n != 0 {
		t.Errorf("%s: %d mount(s) on %s/etc", what, n, base)
	}
}

// mountsAt counts the mounts on exactly path.
func mountsAt(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 4 && unescapeMountinfo(f[4]) == path {
			n++
		}
	}
	return n
}

// A mount target below a directory the service's user owns, replaced by
// that user with a link to a directory of root's: the mount landed on
// root's directory. With temporary-filesystem the service then had an
// empty, world-writable tmpfs where /etc was. Each case is one start of
// the runner's sandbox; all must be refused and leave etc alone.
func TestMountTargetThroughUsersLinkIsRefused(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	x := base + "/x"
	userLink(t, base+"/etc", x+"/abs")
	userLink(t, "../etc", x+"/rel")
	if err := os.MkdirAll(base+"/dst", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{"abs", "rel"} {
		l := x + "/" + link
		for _, tc := range []struct {
			name string
			spec sandboxSpec
		}{
			{"temporary-filesystem", sandboxSpec{temporaryFilesystem: []string{l}}},
			{"temporary-filesystem below it", sandboxSpec{temporaryFilesystem: []string{l + "/sub/deep"}}},
			{"bind-paths destination", sandboxSpec{bindPaths: []string{base + "/data:" + l}}},
			{"bind-paths destination below it", sandboxSpec{bindPaths: []string{base + "/data:" + l + "/sub"}}},
			{"bind-read-only-paths destination", sandboxSpec{bindROPaths: []string{base + "/data:" + l}}},
			{"bind-paths source", sandboxSpec{bindPaths: []string{l + ":" + base + "/dst"}}},
			{"read-write-paths", sandboxSpec{readOnlyPaths: []string{base}, readWritePaths: []string{l}}},
			{"read-only-paths", sandboxSpec{readOnlyPaths: []string{l}}},
			{"inaccessible-paths", sandboxSpec{inaccessiblePaths: []string{l}}},
			{"inaccessible-paths file", sandboxSpec{inaccessiblePaths: []string{l + "/passwd"}}},
			{"no-exec-paths", sandboxSpec{noExecPaths: []string{l}}},
			{"exec-paths", sandboxSpec{execPaths: []string{l}}},
		} {
			what := tc.name + " through " + link
			before := mountinfoText(t)
			err := applySandbox(tc.spec)
			if err == nil {
				t.Errorf("%s: applied; want the start refused", what)
			} else if !strings.Contains(err.Error(), link) {
				t.Errorf("%s: the error does not name the link %q: %v", what, link, err)
			}
			etcUntouched(t, base, what)
			if _, err := os.Lstat(base + "/etc/sub"); err == nil {
				t.Errorf("%s: %s/etc/sub was created through the link", what, base)
				os.RemoveAll(base + "/etc/sub")
			}
			if _, err := os.Lstat(base + "/dst/passwd"); err == nil {
				t.Errorf("%s: etc is bound at %s/dst", what, base)
			}
			// Undo whatever a failed case mounted, for the next one.
			resetMounts(t, base, before)
		}
	}
}

func mountinfoText(t *testing.T) map[string]int {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int{}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 4 {
			m[unescapeMountinfo(f[4])]++
		}
	}
	return m
}

// resetMounts unmounts what was mounted below base since before was
// taken, deepest first, and makes base writable again.
func resetMounts(t *testing.T, base string, before map[string]int) {
	t.Helper()
	for range 8 {
		now := mountinfoText(t)
		var extra []string
		for p, n := range now {
			if n > before[p] && strings.HasPrefix(p, base+"/") {
				extra = append(extra, p)
			}
		}
		if len(extra) == 0 {
			break
		}
		for _, p := range extra {
			unix.Unmount(p, unix.MNT_DETACH)
		}
	}
	for now := mountinfoText(t); now[base] > before[base]; now[base]-- {
		unix.Unmount(base, unix.MNT_DETACH)
	}
	unix.Mount("", base, "", unix.MS_REMOUNT|unix.MS_BIND, "")
	for k := range madeRO {
		delete(madeRO, k)
	}
}

// The second start of a service with temporary-filesystem below its own
// directory: the first left a directory of root's there, which is
// reached; and a target that is missing is made by root, inside the
// user's directory, not through a link.
func TestMountTargetInUsersDirectory(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	x := base + "/x"
	for i := 1; i <= 2; i++ {
		before := mountinfoText(t)
		if err := applySandbox(sandboxSpec{temporaryFilesystem: []string{x + "/tmp/deep"}}); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		if mountsAt(t, x+"/tmp/deep") != 1 {
			t.Errorf("start %d: no tmpfs on %s/tmp/deep", i, x)
		}
		resetMounts(t, base, before)
		var st unix.Stat_t
		if err := unix.Lstat(x+"/tmp/deep", &st); err != nil || st.Uid != 0 || st.Mode&unix.S_IFMT != unix.S_IFDIR {
			t.Errorf("start %d: %s/tmp/deep: %v, owner %d mode %o; want root's directory", i, x, err, st.Uid, st.Mode)
		}
	}
}

// Links an administrator made keep working: root's link in root's
// directory, absolute or relative, in any component (/var/run -> /run,
// /bin -> usr/bin), and a link of the service user's that stays within
// that user's own files.
func TestMountTargetThroughOrdinaryLinks(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	for _, d := range []string{"/realrun/sub", "/usr/bin", "/x/v1", "/dst"} {
		if err := os.MkdirAll(base+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(base+"/x/v1", svcUID, svcUID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+"/usr/bin/tool", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base+"/realrun", base+"/run"); err != nil { // absolute, root's
		t.Fatal(err)
	}
	if err := os.Symlink("usr/bin", base+"/bin"); err != nil { // relative, root's
		t.Fatal(err)
	}
	userLink(t, "v1", base+"/x/current") // the user's, within the user's own directory

	for _, tc := range []struct {
		name string
		spec sandboxSpec
		at   string // a mount is expected exactly here
	}{
		{"temporary-filesystem below root's absolute link",
			sandboxSpec{temporaryFilesystem: []string{base + "/run/sub"}}, base + "/realrun/sub"},
		{"temporary-filesystem creating below root's link",
			sandboxSpec{temporaryFilesystem: []string{base + "/run/new/deeper"}}, base + "/realrun/new/deeper"},
		{"temporary-filesystem on root's link itself",
			sandboxSpec{temporaryFilesystem: []string{base + "/run"}}, base + "/realrun"},
		{"read-only-paths on root's relative link",
			sandboxSpec{readOnlyPaths: []string{base + "/bin"}}, base + "/usr/bin"},
		{"no-exec-paths on root's relative link",
			sandboxSpec{noExecPaths: []string{base + "/bin"}}, base + "/usr/bin"},
		{"inaccessible-paths on a file below root's link",
			sandboxSpec{inaccessiblePaths: []string{base + "/bin/tool"}}, base + "/usr/bin/tool"},
		{"bind-paths with source and destination through root's links",
			sandboxSpec{bindPaths: []string{base + "/bin:" + base + "/run/sub"}}, base + "/realrun/sub"},
		{"read-write-paths on the user's own link",
			sandboxSpec{readOnlyPaths: []string{base}, readWritePaths: []string{base + "/x/current"}}, base + "/x/v1"},
		{"bind-paths from the user's own link",
			sandboxSpec{bindPaths: []string{base + "/x/current:" + base + "/dst"}}, base + "/dst"},
	} {
		before := mountinfoText(t)
		if err := applySandbox(tc.spec); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		} else if mountsAt(t, tc.at) == 0 {
			t.Errorf("%s: no mount on %s", tc.name, tc.at)
		}
		resetMounts(t, base, before)
	}
	if st, err := os.Stat(filepath.Join(base, "realrun/new/deeper")); err != nil || !st.IsDir() {
		t.Errorf("the missing target below root's link was not made: %v", err)
	}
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

// The window between resolving a target and mounting on it: a link
// put in the path after resolvePath returned is not followed by the
// mount, nor by the remounts that walk the mount table afterwards.
func TestMountRefusesLinkPlantedAfterResolution(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	x := base + "/x"
	real, err := resolvePath(x+"/t", true)
	if err != nil || real != x+"/t" {
		t.Fatalf("resolvePath: %q, %v", real, err)
	}
	if err := os.Remove(x + "/t"); err != nil {
		t.Fatal(err)
	}
	userLink(t, base+"/etc", x+"/t")
	if err := mountOn("tmpfs", real, "tmpfs", 0, "mode=0755"); !errors.Is(err, unix.ELOOP) {
		t.Errorf("mountOn through a link planted since: %v, want ELOOP", err)
	}
	if err := bindOn(base+"/data", real, unix.MS_BIND); !errors.Is(err, unix.ELOOP) {
		t.Errorf("bindOn onto a link planted since: %v, want ELOOP", err)
	}
	if err := bindOn(real, base+"/data", unix.MS_BIND); !errors.Is(err, unix.ELOOP) {
		t.Errorf("bindOn from a link planted since: %v, want ELOOP", err)
	}
	etcUntouched(t, base, "link planted after resolution")

	// A mount point whose path became a link (the user removed the
	// directory, which detaches the mount, and put a link there) between
	// reading the mount table and the remount: the remount must not land
	// on what the link names.
	if err := unix.Mount(base+"/etc", base+"/etc", "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(base+"/etc", unix.MNT_DETACH)
	if err := remountTreeRO(real, nil); err == nil {
		t.Errorf("remountTreeRO on a path that is a link now: applied")
	}
	if mountFlags(t, base+"/etc")&unix.ST_RDONLY != 0 {
		t.Errorf("%s/etc was made read-only through the link", base)
	}
}

// A bind or a tmpfs on the root directory stacks a mount on the root
// that every absolute path passes under and ".." reaches: under
// protect-system=strict "bind-paths = /mnt:/" left "/.." writable. The
// loader refuses the path "/"; the runner refuses what resolves to it.
func TestMountOnRootIsRefused(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	if err := os.Symlink("/", base+"/rootlink"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		spec sandboxSpec
	}{
		{"bind-paths", sandboxSpec{bindPaths: []string{base + "/data:/"}}},
		{"bind-read-only-paths", sandboxSpec{bindROPaths: []string{base + "/data:/"}}},
		{"bind-paths through root's link", sandboxSpec{bindPaths: []string{base + "/data:" + base + "/rootlink"}}},
		{"temporary-filesystem", sandboxSpec{temporaryFilesystem: []string{"/"}}},
		{"temporary-filesystem through root's link", sandboxSpec{temporaryFilesystem: []string{base + "/rootlink:ro"}}},
		{"strict with a bind on the root", sandboxSpec{protectSystem: "strict", bindPaths: []string{base + "/data:/"}}},
	} {
		before := mountsAt(t, "/")
		err := applySandbox(tc.spec)
		if err == nil || !strings.Contains(err.Error(), "root directory") {
			t.Errorf("%s: %v; want the start refused, naming the root directory", tc.name, err)
		}
		if after := mountsAt(t, "/"); after != before {
			t.Errorf("%s: %d mount(s) on / where there were %d", tc.name, after, before)
			for ; after > before; after-- {
				unix.Unmount("/", unix.MNT_DETACH)
			}
		}
	}
}
