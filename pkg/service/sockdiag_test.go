package service

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func listenUnixFD(t *testing.T, p string) (*net.UnixListener, int) {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f, err := l.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return l, int(f.Fd())
}

func lstatT(t *testing.T, p string) *unix.Stat_t {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

func needSockDiag(t *testing.T) {
	t.Helper()
	_, fd := listenUnixFD(t, filepath.Join(t.TempDir(), "probe.sock"))
	if _, _, err := unixSocketVFS(fd); err != nil {
		t.Skipf("no unix sock_diag here: %v", err)
	}
}

// The kernel's answer names the socket's own file, on the test's
// filesystem (a disk's device number exercises the dev_t conversion)
// and on /dev/shm's tmpfs, and not another socket's.
func TestCheckBoundHereSockDiag(t *testing.T) {
	needSockDiag(t)
	dirs := []string{t.TempDir()}
	if d, err := os.MkdirTemp("/dev/shm", "sockdiag"); err == nil {
		t.Cleanup(func() { os.RemoveAll(d) })
		dirs = append(dirs, d)
	}
	euid := uint32(os.Geteuid())
	for _, d := range dirs {
		_, a := listenUnixFD(t, filepath.Join(d, "a.sock"))
		listenUnixFD(t, filepath.Join(d, "b.sock"))
		if err := checkBoundHere(a, lstatT(t, filepath.Join(d, "a.sock")), euid); err != nil {
			t.Errorf("%s: own socket file: %v", d, err)
		}
		// Same owner, so only the kernel's answer tells them apart.
		if err := checkBoundHere(a, lstatT(t, filepath.Join(d, "b.sock")), euid); err == nil {
			t.Errorf("%s: another socket file accepted", d)
		}
	}
}

// Without sock_diag the file must be owned by euid and have one link.
func TestCheckBoundHereFallback(t *testing.T) {
	old := socketVFS
	socketVFS = func(int) (uint32, uint32, error) { return 0, 0, unix.ENOENT }
	defer func() { socketVFS = old }()
	d := t.TempDir()
	_, a := listenUnixFD(t, filepath.Join(d, "a.sock"))
	st := lstatT(t, filepath.Join(d, "a.sock"))
	euid := uint32(os.Geteuid())
	if err := checkBoundHere(a, st, euid); err != nil {
		t.Errorf("own socket file: %v", err)
	}
	if err := checkBoundHere(a, st, euid+1); err == nil {
		t.Error("a socket file of another owner accepted")
	}
	if err := os.Link(filepath.Join(d, "a.sock"), filepath.Join(d, "hl.sock")); err != nil {
		t.Fatal(err)
	}
	if err := checkBoundHere(a, lstatT(t, filepath.Join(d, "hl.sock")), euid); err == nil {
		t.Error("a hard-linked socket file accepted")
	}
}

// A service user renames the socket's directory away (the resolved
// descriptor follows it), puts a link to another directory in its place
// and binds a socket of the same name in the renamed one. PID 1's bind
// lands in the link's target; the start fails, the user's socket is
// neither chmod'ed nor removed, and nothing is recorded for removal.
func TestSocketListenRefusesSwappedDir(t *testing.T) {
	needSockDiag(t)
	base, victim := t.TempDir(), t.TempDir()
	sock := filepath.Join(base, "sock")
	if err := os.Mkdir(sock, 0o755); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "sock2", "x.sock")
	testHookBeforeBind = func() {
		if err := os.Rename(sock, filepath.Join(base, "sock2")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, sock); err != nil {
			t.Fatal(err)
		}
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: moved, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		os.Chmod(moved, 0o600)
	}
	defer func() { testHookBeforeBind = nil }()
	p := filepath.Join(sock, "x.sock")
	s := NewProcessService(NewServiceSet(&fmtLogger{}), "swapped")
	s.Record().SetSocketDetails(p, 0o666, -1, -1)
	s.Record().SetSocketPaths([]string{p})
	if err := s.openSocket(); err == nil {
		s.closeSocket()
		t.Fatal("start succeeded on the user's socket in the resolved directory")
	} else {
		t.Logf("refused: %v", err)
	}
	if s.socketFD != nil || len(s.socketFiles) != 0 {
		t.Error("a socket kept or recorded after the refusal")
	}
	fi, err := os.Lstat(moved)
	if err != nil {
		t.Fatalf("the user's socket was removed: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("the user's socket was chmod'ed to %v", fi.Mode().Perm())
	}
}

// The kernel's inode must match; a device the superblock has but st_dev
// does not show (btrfs subvolumes) needs the owner check as well.
func TestCheckBoundHereDevMismatch(t *testing.T) {
	d := t.TempDir()
	_, a := listenUnixFD(t, filepath.Join(d, "a.sock"))
	st := lstatT(t, filepath.Join(d, "a.sock"))
	euid := uint32(os.Geteuid())
	old := socketVFS
	defer func() { socketVFS = old }()
	otherDev := uint32(unix.Major(uint64(st.Dev))+1)<<20 | uint32(unix.Minor(uint64(st.Dev)))
	socketVFS = func(int) (uint32, uint32, error) { return otherDev, uint32(st.Ino), nil }
	if err := checkBoundHere(a, st, euid); err != nil {
		t.Errorf("same inode, other device, own file: %v", err)
	}
	if err := checkBoundHere(a, st, euid+1); err == nil {
		t.Error("same inode, other device, another owner's file accepted")
	}
	socketVFS = func(int) (uint32, uint32, error) { return otherDev, uint32(st.Ino) + 1, nil }
	if err := checkBoundHere(a, st, euid); err == nil {
		t.Error("another inode accepted on the owner check")
	}
}

// Mode and owner go only to the socket file recordSocketFileAt
// identified: another socket renamed over it after the check keeps its
// mode.
func TestSetSocketFileAttrsAtChecksIdentity(t *testing.T) {
	d := t.TempDir()
	listenUnixFD(t, filepath.Join(d, "x.sock"))
	st := lstatT(t, filepath.Join(d, "x.sock"))
	listenUnixFD(t, filepath.Join(d, "other.sock"))
	os.Chmod(filepath.Join(d, "other.sock"), 0o600)
	if err := os.Rename(filepath.Join(d, "other.sock"), filepath.Join(d, "x.sock")); err != nil {
		t.Fatal(err)
	}
	dfd, err := unix.Open(d, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dfd)
	if err := setSocketFileAttrsAt(dfd, "x.sock", filepath.Join(d, "x.sock"),
		uint64(st.Dev), uint64(st.Ino), listenerAttrs{mode: 0o666, modeSet: true, uid: -1, gid: -1}); err == nil {
		t.Error("chmod'ed a socket file other than the one identified")
	}
	if got := lstatT(t, filepath.Join(d, "x.sock")).Mode & 0o777; got != 0o600 {
		t.Errorf("mode %o, want 0600", got)
	}
}
