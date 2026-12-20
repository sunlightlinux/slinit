package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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
	// umask 022: $BASE stands in for the host's root, whose etc is 0755.
	// Under the caller's umask (002 on the Jenkins agents) etc came out
	// 0775, group-writable, and the link rule rightly refused to follow
	// links in it, so the tests failed for the wrong reason. The re-run
	// inherits it, so directories the tests make are 0755 too.
	setup := `set -e
umask 022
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
	// A link of root's in the user's directory is the user's to
	// replace, and one of the user's own to the user's own directory is
	// still a link the user controls: neither is followed.
	if err := os.Symlink(base+"/etc", x+"/rootsabs"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"/dst", "/x/own", "/open", "/sticky"} {
		if err := os.MkdirAll(base+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(x+"/own", svcUID, svcUID); err != nil {
		t.Fatal(err)
	}
	userLink(t, "own", x+"/ownrel")
	// Root's directories others can write: without the sticky bit even
	// root's link there can be swapped; with it, a user's link is still
	// a user's.
	if err := os.Chmod(base+"/open", 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base+"/etc", base+"/open/rootslink"); err != nil {
		t.Fatal(err)
	}
	if err := unix.Chmod(base+"/sticky", 0o1777); err != nil {
		t.Fatal(err)
	}
	userLink(t, base+"/etc", base+"/sticky/userslink")
	for _, l := range []string{x + "/abs", x + "/rel", x + "/rootsabs", x + "/ownrel",
		base + "/open/rootslink", base + "/sticky/userslink"} {
		link := filepath.Base(l)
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

// Links an administrator made keep working: root's link in a directory
// only root can write, absolute or relative, in any component and in a
// chain (/var/run -> ../run, /var/lock -> ../run/lock, /bin -> usr/bin,
// /usr/tmp -> ../var/tmp, /etc/alternatives), root's link in a sticky
// directory, and one that leads to a file a service's user owns in that
// user's directory (/etc/resolv.conf -> ../run/systemd/resolve/...).
// Plain components are entered whoever owns them: root's file or
// directory in a user's directory, another user's in a shared one.
func TestMountTargetThroughOrdinaryLinks(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	for _, d := range []string{"/run/lock", "/run/sub", "/run/resolve", "/var/tmp", "/usr/bin", "/etc/alternatives",
		"/x/v1", "/x/rootdir", "/x/other", "/dst", "/tmp"} {
		if err := os.MkdirAll(base+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"/usr/bin/tool", "/run/resolve/stub-resolv.conf", "/x/rootfile", "/x/other/file"} {
		if err := os.WriteFile(base+f, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, uid := range map[string]int{"/x/v1": svcUID, "/run/resolve": 193, "/run/resolve/stub-resolv.conf": 193,
		"/x/other": svcUID + 1, "/x/other/file": svcUID + 1} {
		if err := os.Chown(base+path, uid, uid); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Chmod(base+"/tmp", 0o1777); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"/var/run":               "../run",
		"/var/lock":              "../run/lock",
		"/bin":                   "usr/bin",
		"/usr/tmp":               "../var/tmp",
		"/absrun":                base + "/run",
		"/etc/resolv.conf":       "../run/resolve/stub-resolv.conf",
		"/etc/alternatives/t1":   base + "/usr/bin/tool",
		"/etc/alternatives/t2":   base + "/etc/alternatives/t1",
		"/etc/alternatives/tool": "t2",
		"/tmp/rootslink":         base + "/run/sub", // root's, in a sticky directory
	} {
		if err := os.Symlink(target, base+link); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name string
		spec sandboxSpec
		at   string // a mount is expected exactly here
	}{
		{"temporary-filesystem below /var/run",
			sandboxSpec{temporaryFilesystem: []string{base + "/var/run/sub"}}, base + "/run/sub"},
		{"temporary-filesystem creating below /var/run",
			sandboxSpec{temporaryFilesystem: []string{base + "/var/run/new/deeper"}}, base + "/run/new/deeper"},
		{"temporary-filesystem on root's absolute link itself",
			sandboxSpec{temporaryFilesystem: []string{base + "/absrun"}}, base + "/run"},
		{"inaccessible-paths on /var/lock",
			sandboxSpec{inaccessiblePaths: []string{base + "/var/lock"}}, base + "/run/lock"},
		{"read-write-paths on /usr/tmp",
			sandboxSpec{readOnlyPaths: []string{base}, readWritePaths: []string{base + "/usr/tmp"}}, base + "/var/tmp"},
		{"read-only-paths on /bin",
			sandboxSpec{readOnlyPaths: []string{base + "/bin"}}, base + "/usr/bin"},
		{"no-exec-paths on /bin",
			sandboxSpec{noExecPaths: []string{base + "/bin"}}, base + "/usr/bin"},
		{"inaccessible-paths on a file below /bin",
			sandboxSpec{inaccessiblePaths: []string{base + "/bin/tool"}}, base + "/usr/bin/tool"},
		{"inaccessible-paths on /etc/resolv.conf, a file of another user's",
			sandboxSpec{inaccessiblePaths: []string{base + "/etc/resolv.conf"}}, base + "/run/resolve/stub-resolv.conf"},
		{"read-only-paths through the alternatives chain",
			sandboxSpec{readOnlyPaths: []string{base + "/etc/alternatives/tool"}}, base + "/usr/bin/tool"},
		{"bind-paths with source and destination through root's links",
			sandboxSpec{bindPaths: []string{base + "/bin:" + base + "/var/run/sub"}}, base + "/run/sub"},
		{"temporary-filesystem through root's link in a sticky directory",
			sandboxSpec{temporaryFilesystem: []string{base + "/tmp/rootslink"}}, base + "/run/sub"},
		{"read-only-paths on root's file in the user's directory",
			sandboxSpec{readOnlyPaths: []string{base + "/x/rootfile"}}, base + "/x/rootfile"},
		{"read-only-paths on root's directory in the user's directory",
			sandboxSpec{readOnlyPaths: []string{base + "/x/rootdir"}}, base + "/x/rootdir"},
		{"inaccessible-paths on another user's file in the user's directory",
			sandboxSpec{inaccessiblePaths: []string{base + "/x/other/file"}}, base + "/x/other/file"},
		{"bind-paths from the user's directory",
			sandboxSpec{bindPaths: []string{base + "/x/v1:" + base + "/dst"}}, base + "/dst"},
	} {
		before := mountinfoText(t)
		if err := applySandbox(tc.spec); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		} else if mountsAt(t, tc.at) == 0 {
			t.Errorf("%s: no mount on %s", tc.name, tc.at)
		}
		resetMounts(t, base, before)
	}
	if st, err := os.Stat(filepath.Join(base, "run/new/deeper")); err != nil || !st.IsDir() {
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
		{"inaccessible-paths", sandboxSpec{inaccessiblePaths: []string{"/"}}},
		{"inaccessible-paths through root's link", sandboxSpec{inaccessiblePaths: []string{base + "/rootlink"}}},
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

// Check first, create after: a start that is refused for a link leaves
// no directory behind, and one that fails later removes the mount
// points it made, so that root's directories do not pile up in a
// directory of the service's user.
func TestRefusedStartLeavesNoDirectory(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	x := base + "/x"
	userLink(t, base+"/etc", x+"/abs")
	gone := func(what, path string) {
		t.Helper()
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s: %s was left behind", what, path)
			os.RemoveAll(path)
		}
	}
	for _, tc := range []struct {
		name string
		spec sandboxSpec
		made []string
	}{
		{"a later entry goes through a link",
			sandboxSpec{temporaryFilesystem: []string{x + "/new/deep", x + "/abs"}}, []string{x + "/new"}},
		{"a bind's source goes through a link",
			sandboxSpec{bindPaths: []string{x + "/abs:" + x + "/bdst/deep"}}, []string{x + "/bdst"}},
		{"a later setting goes through a link",
			sandboxSpec{bindPaths: []string{base + "/data:" + x + "/b2"}, inaccessiblePaths: []string{x + "/abs"}}, []string{x + "/b2"}},
		{"the mount itself fails",
			sandboxSpec{temporaryFilesystem: []string{x + "/n2/deep:nosuchoption=1"}}, []string{x + "/n2"}},
		{"the second mount fails",
			sandboxSpec{temporaryFilesystem: []string{x + "/n3/a", x + "/n4/b:nosuchoption=1"}}, []string{x + "/n3", x + "/n4"}},
	} {
		before := mountinfoText(t)
		if err := applySandbox(tc.spec); err == nil {
			t.Errorf("%s: applied", tc.name)
		}
		resetMounts(t, base, before)
		for _, p := range tc.made {
			gone(tc.name, p)
		}
	}
	// A start that succeeds keeps what it made, and a directory that was
	// there before a failed start stays.
	if err := os.Mkdir(x+"/keep", 0o755); err != nil {
		t.Fatal(err)
	}
	before := mountinfoText(t)
	if err := applySandbox(sandboxSpec{temporaryFilesystem: []string{x + "/keep/sub:nosuchoption=1"}}); err == nil {
		t.Errorf("a tmpfs with an unknown option: applied")
	}
	resetMounts(t, base, before)
	if _, err := os.Lstat(x + "/keep"); err != nil {
		t.Errorf("a directory that existed before the failed start was removed: %v", err)
	}
	gone("below a directory that existed", x+"/keep/sub")
	if err := applySandbox(sandboxSpec{temporaryFilesystem: []string{x + "/ok/deep"}}); err != nil {
		t.Fatal(err)
	}
	resetMounts(t, base, before)
	if _, err := os.Lstat(x + "/ok/deep"); err != nil {
		t.Errorf("the mount point of a start that succeeded: %v", err)
	}
}

// A directory whose name ends in " (deleted)" is a directory.
func TestPathNamedDeleted(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	d := base + "/old (deleted)"
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []sandboxSpec{
		{readOnlyPaths: []string{d}},
		{temporaryFilesystem: []string{d}},
		{inaccessiblePaths: []string{d}},
		{bindPaths: []string{base + "/data:" + d + "/new"}},
	} {
		before := mountinfoText(t)
		if err := applySandbox(spec); err != nil {
			t.Errorf("%+v: %v", spec, err)
		}
		resetMounts(t, base, before)
	}
}

// mountOptsAt returns the per-mount options of the topmost mount on
// path, "" when there is none.
func mountOptsAt(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	opts := ""
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 5 && unescapeMountinfo(f[4]) == path {
			opts = f[5]
		}
	}
	return opts
}

// userFUSE mounts the ext4 image img on dir through fuse2fs run as the
// service's user (with CAP_SYS_ADMIN kept, standing in for fusermount),
// or skips the test where that cannot be done.
func userFUSE(t *testing.T, img, dir string, opts string) {
	t.Helper()
	for _, tool := range []string{"fuse2fs", "setpriv"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	out, err := exec.Command("setpriv", "--reuid", "1000", "--regid", "1000", "--clear-groups",
		"--inh-caps", "+sys_admin", "--ambient-caps", "+sys_admin",
		"fuse2fs", "-o", opts, img, dir).CombinedOutput()
	if err != nil {
		t.Skipf("fuse2fs as a user cannot mount here: %v\n%s", err, out)
	}
	for range 50 {
		if mountsAt(t, dir) > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Skipf("fuse2fs did not mount %s:\n%s", dir, out)
}

// R3. A FUSE file system a user mounted reports whatever owners its
// image holds: a link "owned by root" in a directory "owned by root",
// over the user's own directory. Followed, it put the tmpfs on /etc
// again. And the root of a FUSE mount that lets only its owner in
// cannot be stat()ed by root: it is remounted read-only all the same.
func TestUsersFUSE(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	if _, err := exec.LookPath("mkfs.ext4"); err != nil {
		t.Skip("mkfs.ext4 not available")
	}
	// The service's user must reach the image and the mount points.
	if err := os.Chmod(filepath.Dir(base), 0o755); err != nil {
		t.Fatal(err)
	}
	src := base + "/src"
	if err := os.MkdirAll(src+"/work", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base+"/etc", src+"/work/tmp"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"/home", "/x/doc"} {
		if err := os.MkdirAll(base+d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(base+d, svcUID, svcUID); err != nil {
			t.Fatal(err)
		}
	}
	for _, img := range []struct{ name, from string }{{"a.img", src}, {"b.img", ""}} {
		p := base + "/" + img.name
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, 8<<20); err != nil {
			t.Fatal(err)
		}
		args := []string{"-q", "-F"}
		if img.from != "" {
			args = append(args, "-d", img.from)
		}
		if out, err := exec.Command("mkfs.ext4", append(args, p)...).CombinedOutput(); err != nil {
			t.Skipf("mkfs.ext4: %v\n%s", err, out)
		}
		if err := os.Chown(p, svcUID, svcUID); err != nil {
			t.Fatal(err)
		}
	}

	userFUSE(t, base+"/a.img", base+"/home", "rw,allow_other")
	defer unix.Unmount(base+"/home", unix.MNT_DETACH)
	var st unix.Stat_t
	if err := unix.Lstat(base+"/home/work/tmp", &st); err != nil || st.Uid != 0 {
		t.Skipf("the image's link does not show as root's (uid %d, %v)", st.Uid, err)
	}
	for _, spec := range []sandboxSpec{
		{temporaryFilesystem: []string{base + "/home/work/tmp:mode=1777"}},
		{bindPaths: []string{base + "/data:" + base + "/home/work/tmp"}},
		{inaccessiblePaths: []string{base + "/home/work/tmp"}},
	} {
		before := mountinfoText(t)
		err := applySandbox(spec)
		if err == nil || !strings.Contains(err.Error(), "FUSE") {
			t.Errorf("%+v through a link on a user's FUSE: %v; want it refused, naming FUSE", spec, err)
		}
		etcUntouched(t, base, "a link on a user's FUSE")
		resetMounts(t, base, before)
	}
	// A plain directory on it is still a mount target (R1).
	before := mountinfoText(t)
	if err := applySandbox(sandboxSpec{temporaryFilesystem: []string{base + "/home/work"}}); err != nil {
		t.Errorf("a directory on a user's FUSE: %v", err)
	}
	resetMounts(t, base, before)

	userFUSE(t, base+"/b.img", base+"/x/doc", "rw")
	defer unix.Unmount(base+"/x/doc", unix.MNT_DETACH)
	if err := unix.Stat(base+"/x/doc", &st); err == nil {
		t.Skip("root can stat the FUSE root here: nothing to test")
	}
	for _, tc := range []struct {
		name string
		spec sandboxSpec
		want string
	}{
		{"read-only-paths above it", sandboxSpec{readOnlyPaths: []string{base}}, "ro"},
		{"no-exec-paths above it", sandboxSpec{noExecPaths: []string{base}}, "noexec"},
	} {
		before := mountinfoText(t)
		if err := applySandbox(tc.spec); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if opts := mountOptsAt(t, base+"/x/doc"); !strings.Contains(","+opts+",", ","+tc.want+",") {
			t.Errorf("%s: the FUSE mount root cannot stat is %q, want %s", tc.name, opts, tc.want)
		}
		resetMounts(t, base, before)
	}
}

func TestFuseMountUntrusted(t *testing.T) {
	const table = `22 1 8:1 / / rw,relatime shared:1 - xfs /dev/sda1 rw
40 22 0:35 / /run/user/1000/doc rw,nosuid,nodev,relatime shared:9 - fuse.portal portal rw,user_id=1000,group_id=1000
41 22 0:36 / /home/alice rw,nosuid,nodev,relatime - fuse.ext4 /img/a.img rw,user_id=1000,group_id=1000,allow_other
42 22 0:37 / /var/lib rw,relatime - fuseblk /dev/sdb1 rw,user_id=0,group_id=0,allow_other
43 22 0:38 / /mnt/ntfs rw,relatime - fuseblk /dev/sdc1 rw,user_id=1000,group_id=1000
44 22 0:39 / /srv rw,relatime - virtiofs srv rw
45 22 0:40 / / rw,relatime - fuse.fuse-overlayfs fuse-overlayfs rw,user_id=0,group_id=0,default_permissions,allow_other
46 22 0:41 / /odd rw,relatime - fuse odd rw
47 22 0:42 / /opt\\040x rw master:3 shared:4 - fuse.sshfs host: rw,user_id=10,group_id=10
`
	for id, want := range map[int]bool{
		22: false,                              // not FUSE
		40: true, 41: true, 43: true, 47: true, // a user's
		42: false, 45: false, // root's
		44: false, // virtiofs
		46: true,  // no user_id: cannot tell
		99: true,  // not listed
	} {
		if got := fuseMountUntrusted(table, id); got != want {
			t.Errorf("mount %d: untrusted = %v, want %v", id, got, want)
		}
	}
	// White space the kernel does not escape is part of a name.
	for _, ws := range []string{"\r", "\u00a0"} {
		for _, f := range [][3]string{
			{"/home/u/a" + ws + "b" + ws + "-" + ws + "ext4", "fuse.x", "a"},
			{"/home/u/a", "fuse.x", "a" + ws + "user_id=0"},
			{"/home/u/a", "fuse.x" + ws + "a" + ws + "user_id=0", "a"},
		} {
			line := "50 22 0:50 / " + f[0] + " rw - " + f[1] + " " + f[2] + " rw,user_id=1000,group_id=1000\n"
			if !fuseMountUntrusted(line, 50) {
				t.Errorf("trusted: %q", line)
			}
		}
	}
}

// In a user namespace the host's root shows as the overflow uid, and so
// does a user nobody the namespace maps. The system's own links, which
// the host's root made, are followed; the same link remade by the
// namespace's nobody is not.
func TestHostRootsLinksInUserNamespace(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	followed := 0
	for _, p := range []string{"/bin", "/lib64", "/var/run", "/var/lock", "/proc/self", "/proc/self/fd", "/etc/mtab", "/dev/fd", "/usr/tmp"} {
		want, err := filepath.EvalSymlinks(p)
		if err != nil || want == filepath.Clean(p) {
			continue // not a link on this machine
		}
		got, err := resolvePath(p, false)
		if err != nil || got != want {
			t.Errorf("resolvePath(%s) = %q, %v; want %q", p, got, err, want)
		}
		followed++
	}
	if followed == 0 {
		t.Log("no link of the host's root on this machine")
	}

	ov := int(overflowUID())
	var st unix.Stat_t
	if err := unix.Lstat("/proc/self", &st); err != nil || int(st.Uid) != ov {
		t.Skipf("/proc/self is not shown as the overflow uid here (%d, %v)", st.Uid, err)
	}
	// The namespace's own user with that number: mapped, so chown works.
	d := base + "/nobody"
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base+"/etc", d+"/link"); err != nil {
		t.Fatal(err)
	}
	if os.Lchown(d+"/link", ov, ov) != nil || os.Chown(d, ov, ov) != nil {
		t.Skipf("uid %d is not mapped in this namespace", ov)
	}
	if got, err := resolvePath(d+"/link", false); err == nil || !errors.Is(err, errLinkRefused) {
		t.Errorf("a link of the namespace's uid %d in its directory: %q, %v; want it refused", ov, got, err)
	}
	// Nor on a read-only mount, where the namespace's root cannot write
	// either: it is the owner that counts.
	if err := unix.Mount(base, base, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("", base, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := resolvePath(d+"/link", false); err == nil || !errors.Is(err, errLinkRefused) {
		t.Errorf("the same on a read-only mount: %q, %v; want it refused", got, err)
	}
	if err := unix.Unmount(base, unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}
	// And one of root's in that user's directory.
	if err := os.Symlink(base+"/etc", d+"/rootslink"); err != nil {
		t.Fatal(err)
	}
	if got, err := resolvePath(d+"/rootslink", false); err == nil || !errors.Is(err, errLinkRefused) {
		t.Errorf("root's link in the directory of uid %d: %q, %v; want it refused", ov, got, err)
	}
}

// The rule for a link, case by case. "host" is a directory whose owner
// is outside the user namespace's map, with the same above it.
func TestLinkRule(t *testing.T) {
	const user, nobody = 1000, 65534
	for _, c := range []struct {
		what            string
		link, dir, mode uint32
		host, noLinks   bool
		followed        bool
	}{
		{"root's link in root's directory", 0, 0, 0o755, false, false, true},
		{"root's link in sticky tmp", 0, 0, 0o1777, false, false, true},
		{"a user's link in sticky tmp", user, 0, 0o1777, false, false, false},
		{"a user's link in root's directory", user, 0, 0o755, false, false, false},
		{"root's link in a user's directory", 0, user, 0o755, false, false, false},
		{"a user's link in their own directory", user, user, 0o700, false, false, false},
		{"root's link in a world-writable directory", 0, 0, 0o777, false, false, false},
		{"root's link in a group-writable directory", 0, 0, 0o775, false, false, false},
		{"root's link in a setgid group-writable directory (/usr/local, root:staff 2775)", 0, 0, 0o2775, false, false, false},
		{"root's link on a user's FUSE", 0, 0, 0o755, false, true, false},
		{"the host's link in the host's directory", nobody, nobody, 0o755, true, false, true},
		{"the host's link in the host's read-only directory", nobody, nobody, 0o555, true, false, true},
		{"nobody's link in the host's sticky tmp", nobody, nobody, 0o1777, true, false, false},
		{"nobody's link in the host's group-writable directory", nobody, nobody, 0o775, true, false, false},
		{"root's link in the host's directory", 0, nobody, 0o755, true, false, true},
		{"root's link in the host's sticky tmp", 0, nobody, 0o1777, true, false, true},
		{"a user's link in the host's directory", user, nobody, 0o755, true, false, false},
		{"nobody's link in nobody's directory, nobody being mapped", nobody, nobody, 0o755, false, false, false},
		{"root's link in a mapped nobody's directory", 0, nobody, 0o755, false, false, false},
		{"the host's link on a user's FUSE", nobody, nobody, 0o755, true, true, false},
	} {
		err := linkRule(c.link, c.dir, c.mode, c.host, c.noLinks)
		if (err == nil) != c.followed {
			t.Errorf("%s: %v; followed should be %v", c.what, err, c.followed)
		}
		if err != nil && !errors.Is(err, errLinkRefused) {
			t.Errorf("%s: %v is not errLinkRefused", c.what, err)
		}
	}
}

// What cannot be told about a FUSE mount is not trusted.
func TestFuseUntrusted(t *testing.T) {
	const table = "42 22 0:37 / /var/lib rw - fuseblk /dev/sdb1 rw,user_id=0,group_id=0\n" +
		"43 22 0:38 / /mnt rw - fuse.x x rw,user_id=1000,group_id=1000\n"
	bad := errors.New("no")
	for _, c := range []struct {
		what                string
		statfs, idErr, tErr error
		id                  int
		want                bool
	}{
		{"root's FUSE", nil, nil, nil, 42, false},
		{"a user's FUSE", nil, nil, nil, 43, true},
		{"statfs failed", bad, nil, nil, 42, true},
		{"no mount id", nil, bad, nil, 42, true},
		{"a mount id that is none", nil, nil, nil, -1, true},
		{"no mount table", nil, nil, bad, 42, true},
		{"a mount the table does not list", nil, nil, nil, 77, true},
	} {
		if got := fuseUntrusted(c.statfs, c.id, c.idErr, table, c.tErr); got != c.want {
			t.Errorf("%s: untrusted = %v, want %v", c.what, got, c.want)
		}
	}
	// A descriptor that cannot be asked at all.
	if !untrustedFUSE(-1) {
		t.Error("untrustedFUSE(-1) trusted")
	}
}

// An owner outside the namespace's map is recognized by what
// CAP_FOWNER does not reach. Without that capability nothing is
// recognized: EPERM would then be the answer for a mapped owner too.
// And the outside owner counts only where the way down from "/" is
// the host's or root's: the same directory bound below a directory of
// a user's does not.
func TestOutsideOwner(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	open := func(p string) int {
		fd, err := unix.Open(p, unix.O_PATH|unix.O_DIRECTORY, 0)
		if err != nil {
			t.Fatal(err)
		}
		return fd
	}
	ov := overflowUID()
	var st unix.Stat_t
	if err := unix.Stat("/", &st); err != nil || st.Uid != ov {
		t.Skipf("/ is not shown as the overflow uid here (%d, %v)", st.Uid, err)
	}
	nob := base + "/nobody"
	if err := os.Mkdir(nob, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(nob, int(ov), int(ov)); err != nil {
		t.Skipf("uid %d is not mapped in this namespace", ov)
	}
	root, mapped := open("/"), open(nob)
	if !hostOwned(root) {
		t.Error("/ is not recognized as an outside owner's")
	}
	// The shape of the initial namespace: CAP_FOWNER over a nobody that
	// is a user like any other.
	if hostOwned(mapped) {
		t.Error("a directory of the namespace's own nobody is taken for an outside owner's")
	}
	if !hostChain([]int{root}) || hostChain([]int{root, mapped}) || hostChain([]int{root, open(base + "/x")}) {
		t.Error("hostChain: want / alone to pass, and a mapped user's directory on the way to fail")
	}
	if tmp := open("/tmp"); unix.Fstat(tmp, &st) == nil && st.Mode&0o022 != 0 && hostChain([]int{root, tmp}) {
		t.Error("hostChain passes a directory others can write")
	}

	// A directory of the host's with a link of the host's, reached
	// below a directory a user of the namespace owns.
	hostDir, link := "", ""
	for _, c := range [][2]string{{"/var", "run"}, {"/var", "lock"}, {"/usr", "tmp"}} {
		if unix.Lstat(c[0]+"/"+c[1], &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK && st.Uid == ov {
			hostDir, link = c[0], c[1]
			break
		}
	}
	if hostDir == "" {
		t.Skip("no link of the host's root to try")
	}
	if _, err := resolvePath(hostDir+"/"+link, false); errors.Is(err, errLinkRefused) {
		t.Errorf("%s/%s where the host put it: %v", hostDir, link, err)
	}
	// $BASE is below /tmp, which others can write: for a way down that
	// is root's all along, a tmpfs on /mnt.
	if err := unix.Mount("tmpfs", "/mnt", "tmpfs", 0, "mode=0755"); err != nil {
		t.Skipf("no /mnt to mount on: %v", err)
	}
	for _, d := range []string{base + "/x/vol", "/mnt/vol", "/mnt/u", "/mnt/u/vol"} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown("/mnt/u", svcUID, svcUID); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{base + "/x/vol", "/mnt/vol", "/mnt/u/vol"} {
		if err := unix.Mount(hostDir, d, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{base + "/x/vol", "/mnt/u/vol"} {
		if _, err := resolvePath(d+"/"+link, false); !errors.Is(err, errLinkRefused) {
			t.Errorf("an outside owner's link below a user's directory (%s): %v; want it refused", d, err)
		}
	}
	if _, err := resolvePath("/mnt/vol/"+link, false); errors.Is(err, errLinkRefused) {
		t.Errorf("the same below root's directories: %v; want it followed", err)
	}

	// Last, since it cannot be undone: without CAP_FOWNER.
	runtime.LockOSThread()
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		t.Fatal(err)
	}
	data[0].Effective &^= 1 << unix.CAP_FOWNER
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		t.Fatal(err)
	}
	if hostOwned(root) || hostOwned(mapped) {
		t.Error("without CAP_FOWNER a directory is still taken for an outside owner's")
	}
}

// Only a path that is not there is skipped. A configured or fixed path
// that cannot be looked at (EACCES, a name too long, no descriptors
// left) fails the start: skipping it would start the service without
// the protection the setting stands for.
func TestUnreadablePathFailsTheStart(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	defer func() { walkOpenat = unix.Openat }()
	for _, tc := range []struct {
		name string
		comp string
		spec sandboxSpec
	}{
		{"inaccessible-paths", "etc", sandboxSpec{inaccessiblePaths: []string{base + "/etc"}}},
		{"read-only-paths", "etc", sandboxSpec{readOnlyPaths: []string{base + "/etc"}}},
		{"private-tmp", "tmp", sandboxSpec{privateTmp: true}},
		{"protect-home=yes", "home", sandboxSpec{protectHome: "yes"}},
		{"protect-home=read-only", "home", sandboxSpec{protectHome: "read-only"}},
		{"protect-home=tmpfs", "home", sandboxSpec{protectHome: "tmpfs"}},
		{"protect-system=yes", "usr", sandboxSpec{protectSystem: "yes"}},
		{"protect-system=full", "etc", sandboxSpec{protectSystem: "full"}},
	} {
		for _, errno := range []unix.Errno{unix.EACCES, unix.ENAMETOOLONG, unix.EMFILE, unix.EIO} {
			walkOpenat = func(dirfd int, name string, flags int, mode uint32) (int, error) {
				if name == tc.comp {
					return -1, errno
				}
				return unix.Openat(dirfd, name, flags, mode)
			}
			before := mountinfoText(t)
			err := applySandbox(tc.spec)
			walkOpenat = unix.Openat
			if !errors.Is(err, errno) {
				t.Errorf("%s with %v on %q: %v; want the start to fail with it", tc.name, errno, tc.comp, err)
			}
			if now := mountinfoText(t); now["/tmp"] != before["/tmp"] || now["/home"] != before["/home"] || now[base+"/etc"] != before[base+"/etc"] {
				t.Fatalf("%s with %v: a mount was made", tc.name, errno)
			}
			resetMounts(t, base, before)
		}
	}
	// The kernel's own answer for a name that is too long, with nothing
	// injected, and the one error that does mean "skip".
	long := base + "/" + strings.Repeat("n", 300)
	for _, spec := range []sandboxSpec{
		{inaccessiblePaths: []string{long}},
		{inaccessiblePaths: []string{long + "/below"}},
	} {
		if err := applySandbox(spec); !errors.Is(err, unix.ENAMETOOLONG) {
			t.Errorf("%+v: %v; want ENAMETOOLONG", spec.inaccessiblePaths, err)
		}
	}
	before := mountinfoText(t)
	if err := applySandbox(sandboxSpec{inaccessiblePaths: []string{base + "/nothing/here"}}); err != nil {
		t.Errorf("a path that does not exist: %v; want it skipped", err)
	}
	resetMounts(t, base, before)
}

// All paths are judged before anything is done: a path refused later
// in the configuration means no mount was made and no directory
// created for the entries before it. (What a refused start created is
// removed again, so only the calls tell.)
func TestNothingIsMountedBeforeEveryPathIsChecked(t *testing.T) {
	base, inside := inTwoUserNS(t)
	if !inside {
		return
	}
	userLink(t, base+"/etc", base+"/x/abs")
	mounts := 0
	mountSyscall = func(source, target, fstype string, flags uintptr, data string) error {
		mounts++
		return unix.Mount(source, target, fstype, flags, data)
	}
	defer func() { mountSyscall = unix.Mount }()
	for _, spec := range []sandboxSpec{
		{temporaryFilesystem: []string{base + "/data/t", base + "/x/abs"}},
		{temporaryFilesystem: []string{base + "/data/t"}, inaccessiblePaths: []string{base + "/x/abs"}},
		{bindPaths: []string{base + "/etc:" + base + "/data/b"}, readOnlyPaths: []string{base + "/x/abs"}},
		{readOnlyPaths: []string{base + "/data"}, noExecPaths: []string{base + "/x/abs"}},
		{protectSystem: "strict", privateTmp: true, readWritePaths: []string{base + "/x/abs"}},
	} {
		mounts = 0
		tracked := false
		was := walkOpenat
		walkOpenat = func(dirfd int, name string, flags int, mode uint32) (int, error) {
			tracked = tracked || len(createdDirs) > 0
			return was(dirfd, name, flags, mode)
		}
		before := mountinfoText(t)
		err := applySandbox(spec)
		walkOpenat = was
		if !errors.Is(err, errLinkRefused) {
			t.Errorf("%+v: %v; want the link refused", spec, err)
		}
		if mounts != 0 || tracked {
			t.Errorf("%+v: %d mount(2) calls, directory created: %v, before the refusal; want none", spec, mounts, tracked)
		}
		resetMounts(t, base, before)
	}
}
