package shutdown

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// syncChildStandIn makes this test binary play the sync child when the
// environment asks: no test syncs the host's file systems. Called first
// thing by TestMain.
func syncChildStandIn() {
	switch os.Getenv("SLINIT_TEST_SYNC_CHILD") {
	case "":
		return
	case "hang": // a sync that never returns: the server is gone
		time.Sleep(time.Hour)
	case "fail": // an image that does not know the argument
		os.Exit(2)
	case "helper":
		// RunSyncHelper itself, with the sync replaced by a marker.
		helperSync = func() { os.WriteFile(os.Getenv("SLINIT_TEST_SYNC_MARKER"), []byte("synced"), 0o644) }
		RunSyncHelper([]string{"slinit", SyncHelperArg})
		os.Exit(3) // not reached: the helper exits
	case "fds":
		// The helper, reporting what it has open in place of syncing.
		helperSync = func() {
			var lines []string
			ents, _ := os.ReadDir("/proc/self/fd")
			for _, e := range ents {
				target, err := os.Readlink("/proc/self/fd/" + e.Name())
				if err != nil {
					continue // the descriptor ReadDir itself had
				}
				lines = append(lines, e.Name()+" "+target)
			}
			os.WriteFile(os.Getenv("SLINIT_TEST_SYNC_MARKER"), []byte(strings.Join(lines, "\n")), 0o644)
		}
		RunSyncHelper(os.Args)
		os.Exit(3)
	}
	os.Exit(0)
}

// standInChild points syncChildCmd at this binary in the given mode.
func standInChild(t *testing.T, mode string) {
	t.Helper()
	orig := syncChildCmd
	t.Cleanup(func() { syncChildCmd = orig })
	syncChildCmd = func() *exec.Cmd {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "SLINIT_TEST_SYNC_CHILD="+mode)
		return cmd
	}
}

// flatMeminfo makes the progress check see a sync that gets nowhere, a
// few milliseconds apart.
func flatMeminfo(t *testing.T) {
	t.Helper()
	origInterval, origMeminfo := syncCheckInterval, meminfoPath
	t.Cleanup(func() { syncCheckInterval, meminfoPath = origInterval, origMeminfo })
	meminfoPath = filepath.Join(t.TempDir(), "meminfo")
	os.WriteFile(meminfoPath, []byte("Dirty:  4096 kB\nWriteback:  12 kB\n"), 0o644)
	syncCheckInterval = 20 * time.Millisecond
}

// A soft reboot synced with a bare sync(2) before its execve. With a
// file system that cannot be written (a dead NFS or iSCSI server) the
// sync never returned and neither did the soft reboot: PID 1 sat in the
// system call, the machine neither up nor rebooting. Bounding it on a
// thread, as the hard shutdown does, would not have helped: execve waits
// for the process's other threads to end, and one inside sync(2) does
// not. The sync runs in a child now, which is killed when it stalls.
func TestSoftRebootExecsPastAHungSync(t *testing.T) {
	origSync, origExec, origKill, origGetpid := syncFunc, execFunc, killFunc, getpidFunc
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		syncFunc, execFunc, killFunc, getpidFunc = origSync, origExec, origKill, origGetpid
	})
	flatMeminfo(t)
	// A sync in this process hangs as the child's does.
	syncFunc = func() { <-release }
	standInChild(t, "hang")
	execed := make(chan string, 1)
	execFunc = func(path string, argv []string, env []string) error {
		execed <- path
		return nil
	}

	go SoftReboot(testLogger(), nil)

	select {
	case <-execed:
	case <-time.After(10 * time.Second):
		t.Fatal("the soft reboot never reached execve: it is still waiting for sync")
	}
}

// The child is killed when it stalls, so that it does not stay behind
// for the life of the machine where it can be interrupted.
func TestSyncInChildKillsAStalledChild(t *testing.T) {
	flatMeminfo(t)
	orig := syncChildCmd
	t.Cleanup(func() { syncChildCmd = orig })
	var cmd *exec.Cmd
	syncChildCmd = func() *exec.Cmd {
		cmd = exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "SLINIT_TEST_SYNC_CHILD=hang")
		return cmd
	}
	start := time.Now()
	if SyncInChild(testLogger()) {
		t.Fatal("a sync that hangs reported as finished")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("gave up after %v, want about 3 checks of 20ms", d)
	}
	pid := cmd.Process.Pid
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			break // killed and reaped
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stalled sync child (PID %d) was not killed and reaped", pid)
		}
	}
}

// Where the child could not be had, or failed, SyncInChild synced on a
// thread of this process instead - the very thing the child exists to
// avoid: a sync that hangs there hangs the execve of the soft reboot
// that follows (now, or after a failed boot) for ever. Without a child
// there is no sync, and the log says so.
func TestSyncInChildNeverSyncsInProcess(t *testing.T) {
	origSync := syncFunc
	t.Cleanup(func() { syncFunc = origSync })
	var inProcess atomic.Int32
	syncFunc = func() { inProcess.Add(1) }
	// The child does it.
	standInChild(t, "ok")
	if !SyncInChild(testLogger()) {
		t.Error("a child that exited 0 reported as not finished")
	}

	// A child that fails did not sync (an older slinit at the path
	// that takes the argument for a mistake).
	standInChild(t, "fail")
	if SyncInChild(testLogger()) {
		t.Error("a failed child reported as a finished sync")
	}

	// No child at all.
	syncChildCmd = func() *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "missing")) }
	if SyncInChild(testLogger()) {
		t.Error("no child reported as a finished sync")
	}

	if n := inProcess.Load(); n != 0 {
		t.Errorf("synced in-process %d times: a sync that hangs there hangs the exec after it", n)
	}
}

// The child's side: the one argument makes it sync and exit 0; anything
// else is not the helper's and returns to main.
func TestRunSyncHelper(t *testing.T) {
	for _, args := range [][]string{
		{"slinit"},
		{"slinit", "boot"},
		{"slinit", SyncHelperArg, "boot"},
		{"slinit", "-d", SyncHelperArg},
	} {
		RunSyncHelper(args) // exits the test binary if it takes them
	}
	marker := filepath.Join(t.TempDir(), "marker")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SLINIT_TEST_SYNC_CHILD=helper", "SLINIT_TEST_SYNC_MARKER="+marker)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(marker); string(b) != "synced" {
		t.Errorf("the helper exited 0 without syncing")
	}
}

// The sync child can hang for the life of the machine, and what it
// inherited stays open as long. It is started with nothing: /dev/null
// on 0 to 2 and none of what this process holds open.
func TestSyncChildInheritsNoDescriptor(t *testing.T) {
	dir := t.TempDir()
	// What PID 1 has open when it syncs: files, pipes, listeners.
	held, err := os.Create(filepath.Join(dir, "held"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	ln, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// Whatever this test binary itself was started with and never
	// marked close-on-exec is not the command's doing.
	inherited := map[string]bool{}
	ents, _ := os.ReadDir("/proc/self/fd")
	for _, e := range ents {
		fd, _ := strconv.Atoi(e.Name())
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil && flags&unix.FD_CLOEXEC == 0 {
			if target, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil {
				inherited[target] = true
			}
		}
	}

	marker := filepath.Join(dir, "fds")
	cmd := newSyncChildCmd(os.Args[0])
	if len(cmd.Args) != 2 || cmd.Args[1] != SyncHelperArg {
		t.Fatalf("the child's arguments are %q", cmd.Args)
	}
	if len(cmd.Env) != 0 {
		t.Errorf("the child is given an environment: %q", cmd.Env)
	}
	cmd.Env = []string{"SLINIT_TEST_SYNC_CHILD=fds", "SLINIT_TEST_SYNC_MARKER=" + marker}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	b, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.SplitN(line, " ", 2)
		if len(f) != 2 {
			continue
		}
		seen++
		fd, target := f[0], f[1]
		switch {
		case fd == "0" || fd == "1" || fd == "2":
			if fd == "0" && target != "/dev/null" {
				t.Errorf("the child's standard input is %s, want /dev/null", target)
			}
		case strings.HasPrefix(target, "anon_inode:"),
			strings.HasPrefix(target, "/sys/fs/cgroup/") && strings.HasSuffix(target, "/cpu.max"):
			// The child's own runtime: its poller, and the CPU
			// limit it keeps open to size GOMAXPROCS.
		case inherited[target]:
			t.Logf("fd %s (%s) comes from this test's own parent, not from the command", fd, target)
		default:
			t.Errorf("the sync child holds fd %s -> %s", fd, target)
		}
	}
	if seen < 3 {
		t.Fatalf("the helper reported %d descriptors:\n%s", seen, b)
	}
}
