package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// asRootAmongUserFiles makes PID 1's path rule trust only root, so the
// files the (non-root) test user makes stand for a service user's.
func asRootAmongUserFiles(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("as root every file here is root's, which the rule trusts")
	}
	old := pathSelf
	pathSelf = func() uint32 { return 0 }
	t.Cleanup(func() { pathSelf = old })
}

// plantedLink makes base/sub (base standing for /var/log/foo, the
// service user's) a symlink to victim (standing for /etc).
func plantedLink(t *testing.T) (base, victim string) {
	t.Helper()
	base, victim = t.TempDir(), t.TempDir()
	if err := os.Symlink(victim, filepath.Join(base, "sub")); err != nil {
		t.Fatal(err)
	}
	return base, victim
}

func TestOpenLogFileRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := plantedLink(t)
	f, err := openLogFile(filepath.Join(base, "sub", "out.log"), 0o640)
	if err == nil {
		f.Close()
		t.Errorf("openLogFile followed a service user's symlink")
	}
	if _, serr := os.Lstat(filepath.Join(victim, "out.log")); serr == nil {
		t.Fatalf("PID 1 created a file in the link's target")
	}
	if err != nil && !strings.Contains(err.Error(), "sub") {
		t.Errorf("error does not name the link: %v", err)
	}
}

func TestOpenLogFileRefusesLeafLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(victim, "passwd"), nil, 0o644)
	os.Symlink(filepath.Join(victim, "passwd"), filepath.Join(base, "out.log"))
	if f, err := openLogFile(filepath.Join(base, "out.log"), 0o640); err == nil {
		f.Close()
		t.Fatal("openLogFile followed a leaf symlink")
	}
}

// A service user's own directory, without links, works as before.
func TestOpenLogFileUserDirNoLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base := t.TempDir()
	os.Mkdir(filepath.Join(base, "sub"), 0o755)
	f, err := openLogFile(filepath.Join(base, "sub", "out.log"), 0o640)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// Root's link in root's directory (/var/run -> ../run) is followed.
func TestOpenLogFileFollowsRootLink(t *testing.T) {
	asRootAmongUserFiles(t)
	fi, err := os.Lstat("/var/run")
	if err != nil || fi.Mode()&os.ModeSymlink == 0 || fi.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Skip("no root-owned /var/run symlink here")
	}
	dir := filepath.Join("/run/user", strconv.Itoa(os.Geteuid()))
	if _, err := os.Stat(dir); err != nil {
		t.Skip("no " + dir)
	}
	p := filepath.Join("/var/run/user", strconv.Itoa(os.Geteuid()), "slinit-safepaths-test.log")
	f, err := openLogFile(p, 0o600)
	if err != nil {
		t.Fatalf("root's /var/run link refused: %v", err)
	}
	f.Close()
	os.Remove(p)
}

// A file straight in sticky, world-writable /tmp has no link on its path
// and works as before.
func TestOpenLogFileInTmp(t *testing.T) {
	asRootAmongUserFiles(t)
	p := filepath.Join("/tmp", "slinit-safepaths-"+strconv.Itoa(os.Getpid())+".log")
	defer os.Remove(p)
	f, err := openLogFile(p, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// A relative log-file still resolves against the working directory.
func TestOpenLogFileRelative(t *testing.T) {
	asRootAmongUserFiles(t)
	t.Chdir(t.TempDir())
	f, err := openLogFile("rel.log", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := os.Stat("rel.log"); err != nil {
		t.Fatal(err)
	}
}

func newTestRotator(t *testing.T, path string) *LogRotator {
	t.Helper()
	lr, err := NewLogRotator(LogRotatorConfig{FilePath: path, FilePerms: 0o600, FileUID: -1, FileGID: -1, MaxFiles: 1, LogLevelMax: -1, DefaultLevel: -1})
	if err != nil {
		t.Fatal(err)
	}
	return lr
}

func TestLogRotatorOpenRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := plantedLink(t)
	lr := newTestRotator(t, filepath.Join(base, "sub", "out.log"))
	lr.mu.Lock()
	err := lr.openFileLocked()
	if lr.file != nil {
		lr.file.Close()
		lr.file = nil
	}
	lr.mu.Unlock()
	if err == nil {
		t.Errorf("rotator open followed a service user's symlink")
	}
	if _, serr := os.Lstat(filepath.Join(victim, "out.log")); serr == nil {
		t.Fatal("PID 1 created a file in the link's target")
	}
}

// The service user swaps its directory for a link after the open: the
// rotation renames and prunes nothing in the link's target.
func TestLogRotatorRotateRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := t.TempDir(), t.TempDir()
	sub := filepath.Join(base, "sub")
	os.Mkdir(sub, 0o755)
	lr := newTestRotator(t, filepath.Join(sub, "out.log"))
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if err := lr.openFileLocked(); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(victim, "out.log"), []byte("victim\n"), 0o644)
	old := filepath.Join(victim, "out.log.20200101-000000.000000000")
	os.WriteFile(old, []byte("old\n"), 0o644)
	os.RemoveAll(sub)
	os.Symlink(victim, sub)
	lr.rotateLocked()
	if lr.file != nil {
		lr.file.Close()
		lr.file = nil
	}
	if b, _ := os.ReadFile(filepath.Join(victim, "out.log")); string(b) != "victim\n" {
		t.Errorf("rotation renamed or replaced the link target's out.log: %q", b)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("rotation pruned a file in the link's target: %v", err)
	}
	ents, _ := os.ReadDir(victim)
	if len(ents) != 2 {
		t.Errorf("link target holds %d entries, want 2", len(ents))
	}
}

// The ENOSPC drain removes nothing through a planted link either.
func TestLogRotatorFreeSpaceRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := plantedLink(t)
	lr := newTestRotator(t, filepath.Join(base, "sub", "out.log"))
	old := filepath.Join(victim, "out.log.20200101-000000.000000000")
	os.WriteFile(old, []byte("old\n"), 0o644)
	lr.mu.Lock()
	lr.freeSpaceLocked()
	lr.mu.Unlock()
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("ENOSPC drain removed a file in the link's target: %v", err)
	}
}

// Rotation in a directory without links still renames and prunes.
func TestLogRotatorRotateNoLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base := t.TempDir()
	old := filepath.Join(base, "out.log.20200101-000000.000000000")
	os.WriteFile(old, []byte("old\n"), 0o644)
	lr := newTestRotator(t, filepath.Join(base, "out.log"))
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if err := lr.openFileLocked(); err != nil {
		t.Fatal(err)
	}
	lr.file.Write([]byte("x\n"))
	lr.rotateLocked()
	if lr.file != nil {
		lr.file.Close()
		lr.file = nil
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("old rotated file not pruned (log-max-files 1)")
	}
	ents, _ := os.ReadDir(base)
	if len(ents) != 2 {
		t.Errorf("got %d entries, want out.log and one rotated", len(ents))
	}
}
