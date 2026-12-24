package service

import (
	"net"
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

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatalf("lstat %s: %v", p, err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

// A service user's link on a socket-listen path: PID 1 neither removes
// the socket of that name in the link's target (another daemon's) nor
// binds there.
func TestSocketListenRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := plantedLink(t)
	other := filepath.Join(victim, "x.sock")
	l, err := net.Listen("unix", other)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	before := inode(t, other)
	s := NewProcessService(NewServiceSet(&fmtLogger{}), "planted")
	p := filepath.Join(base, "sub", "x.sock")
	s.Record().SetSocketDetails(p, 0, -1, -1)
	s.Record().SetSocketPaths([]string{p})
	if err := s.openSocket(); err == nil {
		s.closeSocket()
		t.Error("socket-listen followed a service user's symlink")
	}
	if got := inode(t, other); got != before {
		t.Fatal("another daemon's socket in the link's target was replaced")
	}
}

// Without links the socket is bound at the path as named: getsockname
// reports it (sd_is_socket_unix compares it).
func TestSocketListenNoLinkKeepsSunPath(t *testing.T) {
	asRootAmongUserFiles(t)
	p := filepath.Join(t.TempDir(), "sub", "x.sock")
	s := NewProcessService(NewServiceSet(&fmtLogger{}), "plain")
	s.Record().SetSocketDetails(p, 0o600, -1, -1)
	s.Record().SetSocketPaths([]string{p})
	if err := s.openSocket(); err != nil {
		t.Fatal(err)
	}
	defer s.closeSocket()
	sa, err := syscall.Getsockname(int(s.socketFD.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if ua, ok := sa.(*syscall.SockaddrUnix); !ok || ua.Name != p {
		t.Errorf("bound at %#v, want %s", sa, p)
	}
	if fi, err := os.Lstat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket file: %v %v", fi, err)
	}
}

func TestFIFOListenRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := plantedLink(t)
	s := NewProcessService(NewServiceSet(&fmtLogger{}), "fifo")
	s.Record().SetSocketDetails(filepath.Join(base, "sub", "x.fifo"), 0, -1, -1)
	if f, err := s.openFIFO(filepath.Join(base, "sub", "x.fifo"), s.listenerAttrs(0)); err == nil {
		f.Close()
		t.Error("openFIFO followed a service user's symlink")
	}
	if _, err := os.Lstat(filepath.Join(victim, "x.fifo")); err == nil {
		t.Fatal("FIFO made in the link's target")
	}
}

func TestFIFOListenNoLink(t *testing.T) {
	asRootAmongUserFiles(t)
	p := filepath.Join(t.TempDir(), "d", "x.fifo")
	s := NewProcessService(NewServiceSet(&fmtLogger{}), "fifo")
	s.Record().SetSocketDetails(p, 0, -1, -1)
	f, err := s.openFIFO(p, s.listenerAttrs(0))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("no FIFO at %s: %v", p, err)
	}
}

func TestSocketSymlinkRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := plantedLink(t)
	made, errs := createSocketSymlinks("/run/x.sock", []string{filepath.Join(base, "sub", "l")}, 0o755)
	if len(made) != 0 || len(errs) == 0 {
		t.Error("socket-symlinks followed a service user's symlink")
	}
	if _, err := os.Lstat(filepath.Join(victim, "l")); err == nil {
		t.Fatal("link made in the planted link's target")
	}
}

// A socket that bind(2) put somewhere other than the resolved directory
// (a directory on the path swapped for a link in between) fails the
// start and is not recorded for removal.
func TestRecordSocketFileAtRefusesElsewhere(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	l, err := net.Listen("unix", filepath.Join(b, "x.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dfd, err := syscall.Open(a, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dfd)
	s := NewProcessService(NewServiceSet(&fmtLogger{}), "race")
	if err := s.recordSocketFileAt(dfd, "x.sock", filepath.Join(a, "x.sock"), -1); err == nil {
		t.Error("recorded a socket missing from the resolved directory")
	}
	if len(s.socketFiles) != 0 {
		t.Error("recorded for removal")
	}
}

// special-rw: through a service user's link would hand the service a
// root-opened read-write descriptor to the link's target.
func TestSpecialRefusesPlantedDirLink(t *testing.T) {
	asRootAmongUserFiles(t)
	base, victim := plantedLink(t)
	os.WriteFile(filepath.Join(victim, "shadow"), nil, 0o600)
	if f, err := openSpecial(filepath.Join(base, "sub", "shadow"), true); err == nil {
		f.Close()
		t.Fatal("special-rw followed a service user's symlink")
	}
	// /dev/null, through no user's link, still opens.
	f, err := openSpecial("/dev/null", true)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}
