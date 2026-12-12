package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The restore of a configuration directory, against a process still
// running as the pool UID with its working directory in a subdirectory
// of it. The top is closed, the subdirectory was not until its entries
// had been read: the process opened it to everyone and left a setuid
// file of its own there, and the restore reported complete, never to
// walk again. A directory is now taken before it is read.
func TestDynamicConfigDirRestoreAgainstALiveHolder(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	for _, c := range []struct {
		why, xattr, cwd string
	}{
		{"mark recorded, holder in a subdirectory", "user.slinit.config-restore", "sub"},
		{"mark refused, holder in a subdirectory", "trusted.slinit.config-restore", "sub"},
		{"mark refused, holder in the directory itself", "trusted.slinit.config-restore", ""},
	} {
		configRestoreXattr = c.xattr
		base := configBase(t)
		d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "configuration"}
		cwd := filepath.Join(d.Path, c.cwd)
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		bigDir(t, cwd, holderFiles, 1000)
		for _, p := range []string{cwd, d.Path} {
			mustOwn(t, p, 1000, 1000, 0o755)
		}
		holder := startAs(t, 1000, cwd, "sh", "-c", lateWriter)
		if err := ensureServiceDirs([]ServiceDir{d}, 2000, 2000, testPool); err != nil {
			t.Fatalf("%s: %v", c.why, err)
		}
		finished(t, holder)
		if left := poolOwned(t, d.Path); len(left) != 0 {
			t.Errorf("%s: the restore ended with entries a pool UID owns: %v", c.why, left)
		}
		if u, g, _ := ownerOf(t, cwd); u != 0 || g != 0 || fullMode(t, cwd)&0o6022 != 0 {
			t.Errorf("%s: the holder's directory ended %d:%d %04o; want root's, no group or other write", c.why, u, g, fullMode(t, cwd))
		}
	}
}

// flipper holds a descriptor on the file f and flips its mode between
// 0644 and 0666 for as long as it is allowed to.
const flipper = `import os
fd = os.open("f", os.O_RDWR)
open("ready", "w").close()
try:
    while True:
        os.fchmod(fd, 0o666)
        os.fchmod(fd, 0o644)
except PermissionError:
    pass
`

// The mode a taken entry gets was worked out from a stat taken before
// its chown: an owner flipping the mode in between left a file root
// owns and everyone writes. It is read again after the chown, when
// only root can change it.
func TestDynamicConfigDirRestoreAgainstAModeFlipper(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	configRestoreXattr = "user.slinit.config-restore"
	bad := 0
	const rounds = 60
	for i := 0; i < rounds; i++ {
		base := configBase(t)
		d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "configuration"}
		if err := os.Mkdir(d.Path, 0o755); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(d.Path, "f")
		mustWrite(t, f)
		mustOwn(t, f, 1000, 1000, 0o644)
		mustOwn(t, d.Path, 1000, 1000, 0o755)
		holder := startAs(t, 1000, d.Path, python, "-c", flipper)
		if err := ensureServiceDirs([]ServiceDir{d}, 2000, 2000, testPool); err != nil {
			t.Fatal(err)
		}
		finished(t, holder)
		if u, _, _ := ownerOf(t, f); u != 0 || fullMode(t, f)&0o022 != 0 {
			bad++
		}
	}
	if bad != 0 {
		t.Errorf("%d of %d restores left the flipped file not root's or writable by group or other", bad, rounds)
	}
}
