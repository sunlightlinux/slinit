package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func readString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return string(b)
}

// A bind from below a directory the sandbox empties shows what the host
// has there, as under systemd: TemporaryFileSystem=/srv:ro with
// BindReadOnlyPaths=/srv/a, ProtectHome=tmpfs with BindPaths=/home/u,
// PrivateTmp=yes with BindPaths=/tmp/s.
func TestBindFromBelowAnEmptiedDirectory(t *testing.T) {
	if !inMountNS(t, `for d in /srv /home /mnt; do mount -t tmpfs tmpfs $d; done
mkdir -p /srv/a /srv/b/sub /home/u /home/v /mnt/s "$BASE/s"
mount -t tmpfs tmpfs /srv/b/sub
echo a > /srv/a/f; echo lone > /srv/file; echo sub > /srv/b/sub/f; echo u > /home/u/f; echo s > "$BASE/s/f"`, false) {
		return
	}
	base := os.Getenv("SLINIT_TEST_MOUNTNS") // below /tmp, unless TMPDIR is elsewhere
	if err := applySandbox(sandboxSpec{
		temporaryFilesystem: []string{"/srv:ro"},
		protectHome:         "tmpfs", protectSystem: "strict", privateTmp: true,
		bindPaths:   []string{"/home/u:/home/u", base + "/s:/mnt/s"},
		bindROPaths: []string{"/srv/a/f:/srv/a/f", "/srv/a:/srv/a", "/srv/b:/srv/b", "/srv/file:/srv/file"},
	}); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/srv/a/f": "a\n", "/srv/b/sub/f": "sub\n", "/srv/file": "lone\n", "/home/u/f": "u\n", "/mnt/s/f": "s\n",
	} {
		if got := readString(t, path); got != want {
			t.Errorf("%s = %q; want %q", path, got, want)
		}
	}
	for path, ro := range map[string]bool{
		"/srv": true, "/srv/a": true, "/srv/b/sub": true, "/srv/file": true, "/home": true, "/home/u": false, "/mnt/s": false,
	} {
		wantRO(t, path, ro)
	}
	if _, err := os.Stat("/home/v"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("/home/v: %v; want it hidden", err)
	}
	if ents, _ := os.ReadDir("/tmp"); len(ents) != 0 {
		t.Errorf("/tmp holds %v; want a private empty one", ents)
	}
}

// private-devices with a bind of a device it leaves out, the file made as
// the mount point.
func TestBindDeviceIntoPrivateDev(t *testing.T) {
	if !inMountNS(t, ``, false) {
		return
	}
	if _, err := os.Stat("/dev/kmsg"); err != nil {
		t.Skip("no /dev/kmsg here")
	}
	if err := applySandbox(sandboxSpec{privateDevices: true, bindPaths: []string{"/dev/kmsg:/dev/kmsg"}}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat("/dev/kmsg"); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		t.Errorf("/dev/kmsg: %v, %v; want the device", st, err)
	}
	if _, err := os.Stat("/dev/mem"); err == nil {
		t.Error("/dev/mem is there as well")
	}
}

// "-" skips an entry whose path is not there when the service starts, and
// only that; one that has appeared since the configuration was read is
// protected.
func TestOptionalPaths(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs /mnt; mkdir /mnt/ro /mnt/w /mnt/x /mnt/b`, false) {
		return
	}
	spec := sandboxSpec{
		readOnlyPaths:  []string{"-/mnt/ro", "-/mnt/no1"},
		readWritePaths: []string{"-/mnt/w", "-/mnt/no2"},
		noExecPaths:    []string{"-/mnt/x", "-/mnt/no3"},
		execPaths:      []string{"-/mnt/no4"},
		bindPaths:      []string{"-/mnt/no5:/mnt/d5"},
		bindROPaths:    []string{"-/mnt/no6:/mnt/d6", "-/mnt/b:/mnt/d7"},
	}
	if err := applySandbox(spec); err != nil {
		t.Fatal(err)
	}
	wantRO(t, "/mnt/ro", true)
	wantRO(t, "/mnt/w", false)
	wantRO(t, "/mnt/d7", true)
	if mountFlags(t, "/mnt/x")&unix.ST_NOEXEC == 0 {
		t.Error("/mnt/x is not noexec")
	}
	for _, p := range []string{"/mnt/d5", "/mnt/d6"} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was made for a bind that is skipped", p)
		}
	}
	for _, s := range []sandboxSpec{
		{readOnlyPaths: []string{"/mnt/no"}}, {bindPaths: []string{"/mnt/no:/mnt/d"}}, {noExecPaths: []string{"/mnt/no"}},
	} {
		if err := applySandbox(s); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Errorf("%+v: %v; want a missing path without \"-\" to fail the start", s, err)
		}
	}
}

// A start that fails takes back the empty file made for a bind.
func TestFailedStartRemovesFileTarget(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs /mnt; echo x > /mnt/f`, false) {
		return
	}
	err := applySandbox(sandboxSpec{bindPaths: []string{"/mnt/f:/mnt/d/g", "/mnt/no:/mnt/h"}})
	if err == nil {
		t.Fatal("the start went on")
	}
	if _, err := os.Stat("/mnt/d"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("/mnt/d: %v; want it removed", err)
	}
}

// Without open_tree(2) the source is looked up when it is bound, as before.
func TestBindSourceWithoutOpenTree(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs /mnt; mkdir -p /mnt/t/a /mnt/b; echo b > /mnt/b/f`, false) {
		return
	}
	defer func(f func(int, string, uint) (int, error)) { openTree = f }(openTree)
	openTree = func(int, string, uint) (int, error) { return -1, unix.ENOSYS }
	err := applySandbox(sandboxSpec{temporaryFilesystem: []string{"/mnt/t"}, bindPaths: []string{"/mnt/t/a:/mnt/c"}})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("%v; want the hidden source not found", err)
	}
	if err := applySandbox(sandboxSpec{bindPaths: []string{"/mnt/b:/mnt/c"}}); err != nil {
		t.Error(err)
	} else if readString(t, "/mnt/c/f") != "b\n" {
		t.Error("the ordinary bind is wrong")
	}
}
