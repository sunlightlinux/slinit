package service

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/internal/safepath"
)

// The path rule with two real users: the test re-runs itself as root of
// a user namespace with the user's subordinate ids mapped (unshare
// --map-auto), uid 0 standing for PID 1, 1000 for alice and 1001 for
// bob; skipped where there are no subordinate ids. In that namespace
// the host's / and /tmp show as the overflow uid (65534), as host-root
// files do to a container's PID 1, so every case also walks from such a
// directory into one the namespace's root owns.
func TestPathRuleInUserNamespace(t *testing.T) {
	if os.Getenv("SAFEPATHS_IN_NS") == "" {
		unshare, err := exec.LookPath("unshare")
		if err != nil {
			t.Skip("no unshare")
		}
		if exec.Command(unshare, "--user", "--map-root-user", "--map-auto", "true").Run() != nil {
			t.Skip("unshare --map-auto not permitted (no subordinate ids)")
		}
		cmd := exec.Command(unshare, "--user", "--map-root-user", "--map-auto",
			os.Args[0], "-test.run=^TestPathRuleInUserNamespace$", "-test.v")
		cmd.Env = append(os.Environ(), "SAFEPATHS_IN_NS=1")
		out, err := cmd.CombinedOutput()
		t.Logf("in user namespace:\n%s", out)
		if err != nil {
			t.Fatalf("in user namespace: %v", err)
		}
		if strings.Contains(string(out), "--- SKIP") {
			t.Skip("skipped in the user namespace")
		}
		return
	}
	var rootSt syscall.Stat_t
	syscall.Stat("/", &rootSt)
	t.Logf("/ is owned by %d here", rootSt.Uid)
	top := t.TempDir()
	os.Chmod(top, 0o755)
	dir := func(p string, uid int) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(p, uid, uid); err != nil {
			t.Skipf("no second user mapped: %v", err)
		}
		return p
	}
	const alice, bob = 1000, 1001
	logOK := func(name, p string, want bool) {
		t.Helper()
		f, err := openLogFile(p, 0o640)
		if f != nil {
			f.Close()
		}
		if (err == nil) != want {
			t.Errorf("%s: openLogFile(%s) err = %v; want ok = %v", name, p, err, want)
		}
	}

	// alice's directory holding root's: reached by plain descent.
	foo := dir(filepath.Join(top, "log", "foo"), alice)
	dir(filepath.Join(foo, "sub"), 0)
	logOK("alice/root", filepath.Join(foo, "sub", "out.log"), true)
	lr := newTestRotator(t, filepath.Join(foo, "sub", "rot.log"))
	lr.mu.Lock()
	if err := lr.openFileLocked(); err != nil {
		t.Errorf("alice/root: rotator open: %v", err)
	} else {
		lr.file.Close()
		lr.file = nil
	}
	lr.mu.Unlock()

	// alice's own directory, no links.
	logOK("alice/plain", filepath.Join(foo, "plain.log"), true)

	// bob's directory inside alice's: refused.
	dir(filepath.Join(foo, "bob"), bob)
	logOK("alice/bob", filepath.Join(foo, "bob", "out.log"), false)

	// alice's relative link that walks back up into root's files.
	victim := dir(filepath.Join(top, "victim"), 0)
	if err := os.Symlink("../../victim", filepath.Join(foo, "up")); err != nil {
		t.Fatal(err)
	}
	os.Lchown(filepath.Join(foo, "up"), alice, alice)
	logOK("alice link ../../victim", filepath.Join(foo, "up", "out.log"), false)
	if _, err := os.Lstat(filepath.Join(victim, "out.log")); err == nil {
		t.Error("created in root's directory through alice's link")
	}

	// alice's link to root's directory inside her own: the relaxation
	// is for the configured path, not for where a user's link leads.
	if err := os.Symlink("sub", filepath.Join(foo, "tosub")); err != nil {
		t.Fatal(err)
	}
	os.Lchown(filepath.Join(foo, "tosub"), alice, alice)
	logOK("alice link to root's sub", filepath.Join(foo, "tosub", "via.log"), false)

	// state-directory = myapp with socket-listen in a subdirectory, over
	// two starts: the first makes sockets as root inside alice's myapp.
	for _, pre := range []bool{false, true} {
		lib := dir(filepath.Join(top, "lib", map[bool]string{false: "a", true: "b"}[pre]), 0)
		myapp := filepath.Join(lib, "myapp")
		if pre {
			dir(myapp, alice) // already the user's at the first start
		}
		sock := filepath.Join(myapp, "sockets", "s.sock")
		for start := 1; start <= 2; start++ {
			if !pre || start > 1 {
				dir(myapp, alice) // what ensureServiceDirs does
			}
			s := NewProcessService(NewServiceSet(&fmtLogger{}), "myapp")
			s.Record().SetSocketDetails(sock, 0, -1, -1)
			s.Record().SetSocketPaths([]string{sock})
			if err := s.openSocket(); err != nil {
				t.Errorf("state-directory socket (myapp the user's before: %v), start %d: %v", pre, start, err)
				continue
			}
			s.closeSocket()
		}
	}

	// With fs.protected_hardlinks off, alice's hard link to root's
	// file as out.log: refused in a directory she can write (her own,
	// root:alice 0770, root's sticky 1777), opened in root's 0755,
	// where only root could have made it.
	func() {
		old := safepath.HardlinksProtected
		safepath.HardlinksProtected = func() bool { return false }
		defer func() { safepath.HardlinksProtected = old }()
		shadow := filepath.Join(dir(filepath.Join(top, "etc", "hl"), 0), "shadow")
		os.WriteFile(shadow, nil, 0o600)
		for _, c := range []struct {
			name string
			uid  int
			mode os.FileMode
			ok   bool
		}{
			{"alice 0755", alice, 0o755, false},
			{"root:alice 0770", 0, 0o770, false},
			{"root 1777", 0, os.ModeSticky | 0o777, false},
			{"root 0755", 0, 0o755, true},
		} {
			d := dir(filepath.Join(top, "hl", strings.ReplaceAll(c.name, " ", "-")), c.uid)
			os.Chown(d, c.uid, alice)
			os.Chmod(d, c.mode)
			if err := os.Link(shadow, filepath.Join(d, "out.log")); err != nil {
				t.Fatal(err)
			}
			logOK("hard link in "+c.name, filepath.Join(d, "out.log"), c.ok)
		}
	}()

	// alice renames her socket directory away while PID 1 binds,
	// leaving her link to root's directory in its place and her own
	// socket of that name in the renamed one: refused with sock_diag and
	// without it (the owner check), her socket neither chmod'ed nor
	// chowned.
	for _, diag := range []bool{true, false} {
		sub := map[bool]string{true: "diag", false: "nodiag"}[diag]
		run := dir(filepath.Join(top, "run", sub, "foo"), alice)
		sockdir := dir(filepath.Join(run, "sock"), alice)
		etc := dir(filepath.Join(top, "etc", sub), 0)
		moved := filepath.Join(run, "sock2", "x.sock")
		if !diag {
			old := socketVFS
			socketVFS = func(int) (uint32, uint32, error) { return 0, 0, syscall.ENOENT }
			defer func() { socketVFS = old }()
		}
		testHookBeforeBind = func() {
			os.Rename(sockdir, filepath.Join(run, "sock2"))
			os.Symlink(etc, sockdir)
			os.Lchown(sockdir, alice, alice)
			l, err := net.Listen("unix", moved)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { l.Close() })
			os.Lchown(moved, alice, alice)
			os.Chmod(moved, 0o600)
		}
		s := NewProcessService(NewServiceSet(&fmtLogger{}), "swapped")
		p := filepath.Join(sockdir, "x.sock")
		s.Record().SetSocketDetails(p, 0o666, 0, 0)
		s.Record().SetSocketPaths([]string{p})
		err := s.openSocket()
		testHookBeforeBind = nil
		if err == nil {
			s.closeSocket()
			t.Errorf("swapped socket directory (sock_diag %v): start succeeded", diag)
		}
		var st syscall.Stat_t
		if e := syscall.Lstat(moved, &st); e != nil {
			t.Errorf("swapped socket directory (sock_diag %v): alice's socket removed: %v", diag, e)
		} else if st.Uid != alice || st.Mode&0o777 != 0o600 {
			t.Errorf("swapped socket directory (sock_diag %v): alice's socket now uid %d mode %o", diag, st.Uid, st.Mode&0o777)
		}
	}
}
