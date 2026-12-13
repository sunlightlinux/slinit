package main

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The fixture for the service-directory tests: /mnt is a tmpfs standing
// in for /var, lib in it the base, with the service's own foo (and a
// mount below it, as a host may have) and a sibling the service does
// not own. /tmp is kept writable under strict, so the tests use /mnt.
const serviceDirFixture = `mount -t tmpfs tmpfs /mnt
mkdir -p /mnt/lib/foo/data /mnt/lib/foo/keys /mnt/lib/other /mnt/elsewhere/x
mount -t tmpfs tmpfs /mnt/lib/foo/data
mount -t tmpfs -o ro tmpfs /mnt/lib/foo/keys`

func needMnt(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/mnt"); err != nil {
		t.Skip("no /mnt to mount a fixture on")
	}
}

func wantWritable(t *testing.T, dir string, ok bool) {
	t.Helper()
	err := os.WriteFile(dir+"/f", nil, 0o600)
	if (err == nil) != ok {
		t.Errorf("write in %s: %v; want writable = %v", dir, err, ok)
	}
}

// protect-system = strict leaves a service directory writable, with
// what is mounted below it as the host has it (a read-only mount stays
// read-only, as in systemd, which binds it before making anything
// read-only), and everything beside it read-only.
func TestServiceDirUnderStrict(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs:   []serviceDir{{"/mnt/lib/foo", 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantWritable(t, "/mnt/lib/foo", true)
	wantWritable(t, "/mnt/lib/foo/data", true)
	wantRO(t, "/mnt/lib/foo/keys", true)
	wantWritable(t, "/mnt/lib/other", false)
	wantWritable(t, "/mnt/lib", false)
}

// The same under the locked mount flags of an unprivileged container.
func TestServiceDirUnderStrictLocked(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture, true) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs:   []serviceDir{{"/mnt/lib/foo", 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantWritable(t, "/mnt/lib/foo", true)
	wantWritable(t, "/mnt/lib/other", false)
}

// A symlink in the service's own part of the path is refused, also
// where its directory is root's: it may be a root service's own. One in
// the base, which is the system's, is followed.
func TestServiceDirSymlinkBelowBaseRefused(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
ln -s /mnt/elsewhere /mnt/lib/foo/sub
ln -s /mnt/lib /mnt/liblink`, false) {
		return
	}
	// Depth as PID 1 passes it: below the base /mnt/lib. sub is a link
	// one level below a component of the service's own (foo), and the
	// leaf of the second.
	for _, d := range []serviceDir{{"/mnt/lib/foo/sub/x", 3}, {"/mnt/lib/foo/sub", 2}} {
		_, err := bindServiceDirs([]serviceDir{d})
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Errorf("%v: %v; want a symbolic link refused", d, err)
		}
	}
	if _, err := bindServiceDirs([]serviceDir{{"/mnt/lib/missing", 1}}); err == nil {
		t.Error("a missing service directory was not refused")
	}
	got, err := bindServiceDirs([]serviceDir{{"/mnt/liblink/foo", 1}})
	if err != nil {
		t.Fatalf("symlink in the base: %v", err)
	}
	if got[0].real != "/mnt/lib/foo" {
		t.Errorf("resolved to %s", got[0].real)
	}
}

// The bind is of the directory that was opened and checked, and lands
// where that directory is: swapping the path for a symlink after the
// check does not move the bind to the symlink's target.
func TestServiceDirBoundByDescriptor(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture, false) {
		return
	}
	serviceDirOpened = func(serviceDir) {
		if err := os.Rename("/mnt/lib/foo", "/mnt/lib/moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/mnt/elsewhere", "/mnt/lib/foo"); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { serviceDirOpened = func(serviceDir) {} }()
	if _, err := bindServiceDirs([]serviceDir{{"/mnt/lib/foo", 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := mountTree("/mnt/elsewhere"); err == nil {
		t.Error("the bind went to the symlink's target")
	}
	if _, err := mountTree("/mnt/lib/moved"); err != nil {
		t.Errorf("the directory opened is no mount point: %v", err)
	}
}

// An admin's read-only-paths and inaccessible-paths win over the
// service directory as systemd lets them: one on the same path or below
// it, or an inaccessible one above it; a read-only path above it leaves
// the directory a writable hole, the deeper path winning.
func TestServiceDirAdminPathsWin(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir -p /mnt/lib/bar/sub /mnt/lib/baz /mnt/hid/den`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs: []serviceDir{{"/mnt/lib/foo", 1}, {"/mnt/lib/bar", 1}, {"/mnt/lib/baz", 1},
			{"/mnt/hid/den", 1}},
		readOnlyPaths:     []string{"/mnt/lib", "/mnt/lib/bar/sub", "/mnt/lib/baz"},
		inaccessiblePaths: []string{"/mnt/hid"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantWritable(t, "/mnt/lib/foo", true)
	wantWritable(t, "/mnt/lib/bar", true)
	wantWritable(t, "/mnt/lib/bar/sub", false)
	wantWritable(t, "/mnt/lib/baz", false)
	if _, err := os.Stat("/mnt/hid/den"); err == nil {
		t.Error("/mnt/hid/den visible under inaccessible /mnt/hid")
	}
}

// A temporary-filesystem or bind-paths mount above a service directory
// hid it, and the start was refused (before 4.15.0 the bind found no
// path, or the wrong directory). As systemd does, the directory is now
// bound again inside what covers it, on a mount point made there; a
// read-only temporary file system stays read-only around it, and an
// inaccessible path above it still hides it.
func TestServiceDirUnderTemporaryFilesystem(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
echo data > /mnt/lib/foo/state`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem:       "strict",
		serviceDirs:         []serviceDir{{"/mnt/lib/foo", 1}, {"/mnt/elsewhere/x", 1}},
		temporaryFilesystem: []string{"/mnt/lib:ro", "/mnt/elsewhere"},
		inaccessiblePaths:   []string{"/mnt/elsewhere"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile("/mnt/lib/foo/state"); err != nil || string(b) != "data\n" {
		t.Errorf("the service directory is not the one bound: %q %v", b, err)
	}
	wantWritable(t, "/mnt/lib/foo", true)
	wantWritable(t, "/mnt/lib", false)
	if _, err := os.Stat("/mnt/lib/other"); err == nil {
		t.Error("/mnt/lib/other visible through the temporary file system")
	}
	if _, err := os.Stat("/mnt/elsewhere/x"); err == nil {
		t.Error("/mnt/elsewhere/x visible under inaccessible /mnt/elsewhere")
	}
}

func TestServiceDirUnderBindPath(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir /mnt/src
echo data > /mnt/lib/foo/state`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs:   []serviceDir{{"/mnt/lib/foo", 1}},
		bindPaths:     []string{"/mnt/src:/mnt/lib"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile("/mnt/lib/foo/state"); err != nil || string(b) != "data\n" {
		t.Errorf("the service directory is not the one bound: %q %v", b, err)
	}
	wantWritable(t, "/mnt/lib/foo", true)
}

// A read-only bind above the directory, from a tree that lacks it,
// leaves no place to bind it again: still refused.
func TestServiceDirHiddenRefused(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir /mnt/src`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs:   []serviceDir{{"/mnt/lib/foo", 1}},
		bindROPaths:   []string{"/mnt/src:/mnt/lib"},
	})
	if err == nil || !strings.Contains(err.Error(), "/mnt/lib/foo") {
		t.Fatalf("err = %v; want the hidden service directory refused", err)
	}
}

// A bind on the service directory's own path is the admin's choice for
// that path and is not refused.
func TestServiceDirSamePathBindKept(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs:   []serviceDir{{"/mnt/lib/foo", 1}},
		bindROPaths:   []string{"/mnt/elsewhere:/mnt/lib/foo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/mnt/lib/foo/x"); err != nil {
		t.Errorf("the bind on the same path is not what the service sees: %v", err)
	}
	wantWritable(t, "/mnt/lib/foo", false)
}

func TestParseServiceDirs(t *testing.T) {
	got, err := parseServiceDirs([]string{"1:/var/lib/foo", "2:/var/lib/a:b/c"})
	if err != nil || len(got) != 2 || got[1] != (serviceDir{"/var/lib/a:b/c", 2}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"/var/lib/foo", "0:/var/lib/foo", "x:/a", "1:rel", "4:/a/b"} {
		if _, err := parseServiceDirs([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A service directory that cannot be bound fails the start rather than
// leaving the service under protect-system without it.
func TestServiceDirBindFailureRefused(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir /mnt/lib/u
mount -t tmpfs tmpfs /mnt/lib/u
mount --make-unbindable /mnt/lib/u`, false) {
		return
	}
	if _, err := bindServiceDirs([]serviceDir{{"/mnt/lib/u", 1}}); err == nil || !strings.Contains(err.Error(), "bind") {
		t.Fatalf("err = %v; want the failed bind refused", err)
	}
}

// A bind-read-only-paths entry above a service directory left the
// directory read-only: the read-only bind copied the directory's own
// mount along and remounted it read-only. In systemd the deeper path,
// the directory, wins (namespace.c make_read_only's deny list). One on
// the directory itself or below it still wins, as there.
func TestServiceDirUnderBindReadOnlyAboveStrict(t *testing.T) { serviceDirUnderBindRO(t, "strict") }
func TestServiceDirUnderBindReadOnlyAboveFull(t *testing.T)   { serviceDirUnderBindRO(t, "full") }
func TestServiceDirUnderBindReadOnlyAboveYes(t *testing.T)    { serviceDirUnderBindRO(t, "yes") }

func serviceDirUnderBindRO(t *testing.T, level string) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir -p /mnt/lib/bar/sub /mnt/lib/baz`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: level,
		serviceDirs:   []serviceDir{{"/mnt/lib/foo", 1}, {"/mnt/lib/bar", 1}, {"/mnt/lib/baz", 1}},
		bindROPaths:   []string{"/mnt/lib:/mnt/lib", "/mnt/lib/bar/sub:/mnt/lib/bar/sub", "/mnt/lib/baz:/mnt/lib/baz"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantWritable(t, "/mnt/lib/foo", true)
	wantWritable(t, "/mnt/lib/bar", true)
	wantWritable(t, "/mnt/lib/bar/sub", false)
	wantWritable(t, "/mnt/lib/baz", false)
	wantWritable(t, "/mnt/lib/other", false)
}

// A symlink where the mount point is to be made, in what covers the
// directory, is not followed: the bind would land at its target.
func TestServiceDirRebindRefusesSymlink(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir /mnt/src
ln -s /mnt/elsewhere /mnt/src/foo`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs:   []serviceDir{{"/mnt/lib/foo", 1}},
		bindPaths:     []string{"/mnt/src:/mnt/lib"},
	})
	if err == nil {
		t.Fatal("the bind followed a symlink in the covering mount")
	}
	if _, err := mountTree("/mnt/elsewhere"); err == nil {
		t.Error("the bind went to the symlink's target")
	}
}

// An admin's link directly in the base (ln -s /data/foo /var/lib/foo),
// for a directory that is not the leaf, is followed as systemd does:
// the real directory in the link's target is bound writable under
// strict. A link deeper down, or as the leaf, stays refused.
func TestServiceDirAdminLinkInBase(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir -p /mnt/data/foo/bar /mnt/data/foo/sub
ln -s /mnt/data/foo /mnt/lib/afoo
ln -s /mnt/elsewhere /mnt/data/foo/link
chmod 0755 /mnt/lib`, false) {
		return
	}
	got, err := bindServiceDirs([]serviceDir{{"/mnt/lib/afoo/bar", 2}})
	if err != nil {
		t.Fatalf("admin link in the base: %v", err)
	}
	if got[0].real != "/mnt/data/foo/bar" {
		t.Errorf("resolved to %s", got[0].real)
	}
	for _, d := range []serviceDir{{"/mnt/lib/afoo", 1}, {"/mnt/lib/afoo/link/x", 3}} {
		if _, err := bindServiceDirs([]serviceDir{d}); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Errorf("%v: %v; want refused", d, err)
		}
	}
	if err := applySandbox(sandboxSpec{
		protectSystem: "strict",
		serviceDirs:   []serviceDir{{"/mnt/lib/afoo/bar", 2}},
	}); err != nil {
		t.Fatal(err)
	}
	wantWritable(t, "/mnt/lib/afoo/bar", true)
	wantWritable(t, "/mnt/data/foo", false)
}

// The same link in a base others can write is not the admin's: refused.
func TestServiceDirLinkInUntrustedBaseRefused(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir -p /mnt/data/foo/bar
ln -s /mnt/data/foo /mnt/lib/afoo
chmod 0777 /mnt/lib`, false) {
		return
	}
	if _, err := bindServiceDirs([]serviceDir{{"/mnt/lib/afoo/bar", 2}}); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("%v; want refused", err)
	}
}

// deletedServiceDir opens /mnt/lib/foo/sub as bindServiceDirs does,
// then removes it, as the service's user could from outside the
// namespace between the bind and the re-bind: the descriptor's path
// reads back "/mnt/lib/foo/sub (deleted)".
func deletedServiceDir(t *testing.T) []boundServiceDir {
	t.Helper()
	d := serviceDir{"/mnt/lib/foo/sub", 2}
	fd, real, err := openBeneath(d)
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("/mnt/lib/foo/sub"); err != nil {
		t.Fatal(err)
	}
	return []boundServiceDir{{serviceDir: d, fd: fd, real: real, dev: st.Dev, ino: st.Ino}}
}

// A directory hidden by no covering mount is not bound again (before,
// any directory not found was, at the path read back from /proc: a
// directory literally named "sub (deleted)" was made); it is left to
// the visibility check, which refuses the start.
func TestServiceDirRebindOnlyUnderCoveringMount(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir /mnt/lib/foo/sub`, false) {
		return
	}
	own := deletedServiceDir(t)
	_ = rebindHiddenServiceDirs(own, nil)
	ents, _ := os.ReadDir("/mnt/lib/foo")
	for _, e := range ents {
		if strings.Contains(e.Name(), "deleted") || e.Name() == "sub" {
			t.Errorf("made %q in /mnt/lib/foo", e.Name())
		}
	}
	if err := checkServiceDirVisible(own[0], nil); err == nil {
		t.Error("a deleted service directory was not refused")
	}
}

// Under a covering mount the mount point comes from the configured path,
// never from a path read back from /proc.
func TestServiceDirRebindUsesConfiguredPath(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir /mnt/lib/foo/sub`, false) {
		return
	}
	own := deletedServiceDir(t)
	own[0].real += " (deleted)" // as /proc reads it once it is gone
	if err := unix.Mount("tmpfs", "/mnt/lib", "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	_ = rebindHiddenServiceDirs(own, []string{"/mnt/lib"})
	ents, _ := os.ReadDir("/mnt/lib/foo")
	for _, e := range ents {
		if strings.Contains(e.Name(), "deleted") {
			t.Errorf("made %q in /mnt/lib/foo", e.Name())
		}
	}
	if _, err := os.Stat("/mnt/lib/foo/sub"); err != nil {
		t.Errorf("no mount point at the configured path: %v", err)
	}
}

// A temporary-filesystem or bind-paths mount on the service directory's
// exact path is the admin's choice for it and wins: the directory is
// not bound again on top of it.
func TestServiceDirExactMountNotRebound(t *testing.T) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture+`
mkdir -p /mnt/src /mnt/lib/bar
echo data > /mnt/lib/foo/state
echo data > /mnt/lib/bar/state`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectSystem:       "strict",
		serviceDirs:         []serviceDir{{"/mnt/lib/foo", 1}, {"/mnt/lib/bar", 1}},
		temporaryFilesystem: []string{"/mnt/lib/foo"},
		bindPaths:           []string{"/mnt/src:/mnt/lib/bar"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/mnt/lib/foo/state", "/mnt/lib/bar/state"} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s visible: the service directory was bound over the admin's mount", p)
		}
	}
}

// A service that hides /proc keeps its service directory: with
// protect-system the directory is bound first and looked at again after
// the other mounts, and that second look read the mount table by path,
// so a tmpfs or a bind on /proc failed the start there ("open
// /proc/self/mountinfo: no such file or directory").
func TestServiceDirWithProcHiddenByTmpfs(t *testing.T) {
	serviceDirWithProcHidden(t, sandboxSpec{temporaryFilesystem: []string{"/proc"}})
}

func TestServiceDirWithProcHiddenByBind(t *testing.T) {
	serviceDirWithProcHidden(t, sandboxSpec{bindROPaths: []string{"/mnt/elsewhere:/proc"}})
}

func TestServiceDirWithProcInaccessible(t *testing.T) {
	serviceDirWithProcHidden(t, sandboxSpec{inaccessiblePaths: []string{"/proc"}})
}

func serviceDirWithProcHidden(t *testing.T, s sandboxSpec) {
	needMnt(t)
	if !inMountNS(t, serviceDirFixture, false) {
		return
	}
	s.protectSystem = "strict"
	s.serviceDirs = []serviceDir{{"/mnt/lib/foo", 1}}
	if err := applySandbox(s); err != nil {
		t.Fatalf("the start is refused: %v", err)
	}
	if _, err := os.Stat("/proc/self/status"); err == nil {
		t.Errorf("/proc is still the kernel's")
	}
	wantWritable(t, "/mnt/lib/foo", true)
	wantWritable(t, "/mnt/lib/other", false)
}
