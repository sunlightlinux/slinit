package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadPIDFileBasic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(path, []byte("1234\n"), 0644); err != nil {
		t.Fatal(err)
	}
	pid, err := readPIDFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if pid != 1234 {
		t.Errorf("pid=%d, want 1234", pid)
	}
}

func TestReadPIDFileMalformed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(path, []byte("garbage"), 0644); err != nil {
		t.Fatal(err)
	}
	// Malformed file → treat as "not running" (pid=0, no error).
	pid, err := readPIDFile(path)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if pid != 0 {
		t.Errorf("pid=%d, want 0", pid)
	}
}

func TestReadPIDFileEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(path, []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	pid, err := readPIDFile(path)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if pid != 0 {
		t.Errorf("pid=%d, want 0", pid)
	}
}

func TestWriteAndReadPIDFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "svc.pid")
	if err := writePIDFile(path, 42); err != nil {
		t.Fatal(err)
	}
	pid, err := readPIDFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if pid != 42 {
		t.Errorf("pid=%d, want 42", pid)
	}
}

// TestFindMatchingPIDsSelfExec proves the match logic against a real
// running process: our own /proc/self/exe.
func TestFindMatchingPIDsSelfExec(t *testing.T) {
	self, err := os.Readlink("/proc/self/exe")
	if err != nil {
		t.Skipf("cannot read /proc/self/exe: %v", err)
	}
	pids, err := FindMatchingPIDs(MatchCriteria{Exec: self, UID: -1})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	me := os.Getpid()
	for _, p := range pids {
		if p == me {
			// The scan excludes self by design; a match should still be
			// impossible for our own pid.
			found = true
		}
	}
	if found {
		t.Error("scan returned our own pid, but self-exclusion should have hidden it")
	}
}

func TestFindMatchingPIDsPidFileStale(t *testing.T) {
	// Pidfile pointing at a pid we can be certain is missing.
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(path, []byte(strconv.Itoa(999_999)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	pids, err := FindMatchingPIDs(MatchCriteria{PidFile: path, UID: -1})
	if err != nil {
		t.Fatal(err)
	}
	if len(pids) != 0 {
		t.Errorf("stale pidfile should yield no matches, got %v", pids)
	}
}

func TestFindMatchingPIDsMissingPidFile(t *testing.T) {
	pids, err := FindMatchingPIDs(MatchCriteria{PidFile: "/nonexistent/path.pid", UID: -1})
	if err != nil {
		t.Fatal(err)
	}
	if len(pids) != 0 {
		t.Errorf("missing pidfile should yield no matches, got %v", pids)
	}
}

// TestFindMatchingPIDsNeverMatchesInit: with only --pidfile, whatever
// pid the file held was signalled — PID 1 included, where SIGTERM is
// a reboot under slinit. Neither init nor the caller's own process
// tree (our pid, our parent) may ever be a match.
func TestFindMatchingPIDsNeverMatchesInit(t *testing.T) {
	for _, pid := range []int{1, os.Getpid(), os.Getppid()} {
		path := filepath.Join(t.TempDir(), "svc.pid")
		if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chmod(path, 0o644) // umask-proof
		got, err := FindMatchingPIDs(MatchCriteria{PidFile: path, UID: -1})
		if err != nil {
			t.Fatalf("pid %d: %v", pid, err)
		}
		if len(got) != 0 {
			t.Errorf("pidfile holding %d matched %v", pid, got)
		}
	}
}

// TestFindMatchingPIDsRefusesWorldWritablePidfile: anyone could
// write a world-writable pidfile and choose what we signal. Debian's
// start-stop-daemon refuses it ("matching on world-writable pidfile
// is insecure"); so do we.
func TestFindMatchingPIDsRefusesWorldWritablePidfile(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	path := filepath.Join(t.TempDir(), "svc.pid")
	if err := os.WriteFile(path, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := FindMatchingPIDs(MatchCriteria{PidFile: path, UID: -1}); err != nil || len(got) != 1 {
		t.Fatalf("0644 pidfile: got %v, %v; want the sleep pid", got, err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if got, err := FindMatchingPIDs(MatchCriteria{PidFile: path, UID: -1}); err == nil {
		t.Errorf("world-writable pidfile accepted: matched %v", got)
	}
}

// TestExecMatchesDeletedBinary: after a package upgrade replaces the
// binary, /proc/PID/exe of the running daemon reads "<path> (deleted)".
// An exact compare found nothing: --stop left it running and --start
// launched a second instance. OpenRC and Debian strip the suffix.
func TestExecMatchesDeletedBinary(t *testing.T) {
	src, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Skip(err)
	}
	bin := filepath.Join(t.TempDir(), "mydaemon")
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "30")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	pid := cmd.Process.Pid
	// Start can return just before /proc/PID/exe is the new program.
	for deadline := time.Now().Add(10 * time.Second); !processMatches(pid, MatchCriteria{Exec: bin, UID: -1}); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("did not match the live binary")
		}
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if !processMatches(pid, MatchCriteria{Exec: bin, UID: -1}) {
		exe, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
		t.Errorf("--exec %s did not match after the binary was replaced (exe=%q)", bin, exe)
	}
	if processMatches(pid, MatchCriteria{Exec: bin + "2", UID: -1}) {
		t.Error("matched a different path")
	}
}

// sleeperEnv makes a copy of this test binary sleep instead of running
// tests: startCopiedSleep's daemon. sleep(1) itself is not usable there:
// copied under another name, a multi-call build (busybox, uutils
// coreutils) dispatches on argv[0], finds no "mydaemon" applet and exits
// at once, and the tests then looked at a process that was already gone.
const sleeperEnv = "SLINIT_SSD_TEST_SLEEPER"

func init() {
	if os.Getenv(sleeperEnv) == "1" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

// startCopiedSleep copies this test binary, in sleeper mode, into
// dir/bin/<name>, makes dir/sbin a symlink to bin (the merged-/usr
// layout) and starts it through the sbin spelling. Returns the pid and
// the sbin path.
func startCopiedSleep(t *testing.T, name string) (int, string) {
	t.Helper()
	src, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bin", filepath.Join(dir, "sbin")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", name), data, 0755); err != nil {
		t.Fatal(err)
	}
	viaSbin := filepath.Join(dir, "sbin", name)
	cmd := exec.Command(viaSbin)
	cmd.Env = append(os.Environ(), sleeperEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("copied sleeper does not run: %v", err)
	}
	pid := cmd.Process.Pid
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	// Wait for the exec to land so /proc/PID/exe is the copy, and make
	// sure it is still running: the tests below need a live process.
	for i := 0; i < 100; i++ {
		select {
		case <-exited:
			t.Fatal("copied sleeper exited at once")
		default:
		}
		if l, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); filepath.Base(l) == name {
			return pid, viaSbin
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("copied sleeper never exec'd")
	return 0, ""
}

// TestExecMatchThroughSymlinkedDir is the merged-/usr case: the daemon
// was started as dir/sbin/foo, the kernel reports dir/bin/foo, and
// --exec dir/sbin/foo must still find it (Debian compares dev+inode).
func TestExecMatchThroughSymlinkedDir(t *testing.T) {
	pid, viaSbin := startCopiedSleep(t, "mydaemon")
	pids, err := FindMatchingPIDs(MatchCriteria{Exec: viaSbin, UID: -1})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pids {
		if p == pid {
			found = true
		}
	}
	if !found {
		t.Fatalf("--exec %s did not match pid %d (exe=%s); got %v",
			viaSbin, pid, mustReadlink("/proc/"+strconv.Itoa(pid)+"/exe"), pids)
	}

	// A different file with the same content is NOT the same executable.
	other := filepath.Join(t.TempDir(), "mydaemon")
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(viaSbin)), "bin", "mydaemon"))
	if err := os.WriteFile(other, data, 0755); err != nil {
		t.Fatal(err)
	}
	if processMatches(pid, MatchCriteria{Exec: other, UID: -1}) {
		t.Error("a copy at another inode must not match")
	}
}

// TestExecMatchReplacedBinary: an upgrade replaced the binary, so the
// running image is a deleted inode no stat of --exec reaches; the
// string fallback (" (deleted)" stripped) must still match it.
func TestExecMatchReplacedBinary(t *testing.T) {
	pid, viaSbin := startCopiedSleep(t, "mydaemon")
	binPath := filepath.Join(filepath.Dir(filepath.Dir(viaSbin)), "bin", "mydaemon")
	data, _ := os.ReadFile(binPath)
	if err := os.Remove(binPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, data, 0755); err != nil {
		t.Fatal(err)
	}
	if !processMatches(pid, MatchCriteria{Exec: binPath, UID: -1}) {
		t.Errorf("replaced binary: --exec %s should still match (exe=%s)",
			binPath, mustReadlink("/proc/"+strconv.Itoa(pid)+"/exe"))
	}
}

func mustReadlink(p string) string {
	s, _ := os.Readlink(p)
	return s
}

// The kernel keeps 15 bytes of a task name, so a longer --name never
// equalled any /proc/PID/comm: --stop found nothing and --start
// launched duplicates. It now matches on the stored prefix.
func TestNameLongerThanCommMatches(t *testing.T) {
	const long = "longdaemonname-xyz"
	pid, _ := startCopiedSleep(t, long)
	if c := commOf(pid); c != long[:15] {
		t.Skipf("comm = %q, not the 15-byte truncation this test is about", c)
	}
	if !processMatches(pid, MatchCriteria{Name: long, UID: -1}) {
		t.Errorf("--name %s did not match comm %q", long, commOf(pid))
	}
	if !processMatches(pid, MatchCriteria{Name: long[:15], UID: -1}) {
		t.Errorf("--name %s did not match", long[:15])
	}
	if processMatches(pid, MatchCriteria{Name: "longdaemonnamX-xyz", UID: -1}) {
		t.Error("a name differing in the first 15 bytes matched")
	}
}

func TestNameLengthWarning(t *testing.T) {
	if w := nameLengthWarning("sshd"); w != "" {
		t.Errorf("short name warned: %q", w)
	}
	if w := nameLengthWarning("exactly15chars!"); w != "" {
		t.Errorf("15-byte name warned: %q", w)
	}
	w := nameLengthWarning("longdaemonname-xyz")
	if !strings.Contains(w, "longdaemonname-") || !strings.Contains(w, "--exec") {
		t.Errorf("warning = %q", w)
	}
}

// TestExecSymlinkAppletNotMatchedByInode: on busybox systems an applet
// is a symlink to the multi-call binary (/usr/sbin/crond ->
// /bin/busybox). --exec naming the applet must not match every other
// process running that binary, as an inode compare would.
func TestExecSymlinkAppletNotMatchedByInode(t *testing.T) {
	pid, viaSbin := startCopiedSleep(t, "multicall")
	applet := filepath.Join(t.TempDir(), "crond")
	if err := os.Symlink(viaSbin, applet); err != nil {
		t.Fatal(err)
	}
	if processMatches(pid, MatchCriteria{Exec: applet, UID: -1}) {
		t.Errorf("--exec %s (a symlink to the running binary) matched pid %d", applet, pid)
	}
}

// A FIFO at the pidfile's path, which the owner of the directory can
// leave there, is refused; opening it used to block --stop.
func TestPidFileFIFODoesNotBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.pid")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := FindMatchingPIDs(MatchCriteria{PidFile: path, UID: -1})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("err %v, want not a regular file", err)
		}
	case <-time.After(5 * time.Second):
		if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			f.Close()
		}
		<-done
		t.Fatal("blocked on a FIFO")
	}
}

// The pidfile is read again once the daemon is gone, which may have put a
// FIFO there on its way out.
func TestStopPidFileTurnedFIFO(t *testing.T) {
	dir := t.TempDir()
	path, ready := filepath.Join(dir, "svc.pid"), filepath.Join(dir, "ready")
	cmd := exec.Command("/bin/sh", "-c",
		`trap 'rm "$0"; mkfifo "$0"; exit 0' TERM; : > "$1"; while :; do sleep 0.1; done`, path, ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go cmd.Wait() // reaped, so that --stop sees it go
	defer cmd.Process.Kill()
	for i := 0; ; i++ {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if i == 500 {
			t.Fatal("the daemon did not get ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := writePIDFile(path, cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- cmdStop(Options{PidFile: path, Signal: syscall.SIGTERM, Quiet: true}) }()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("exit %d, want %d", code, exitOK)
		}
	case <-time.After(8 * time.Second):
		if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			f.Close()
		}
		<-done
		t.Fatal("--stop blocked on the FIFO")
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("the daemon left no FIFO, the test proves nothing: %v, %v", fi, err)
	}
}

// TestExecNameIsLookedUpInPath: --exec foo starts the foo that PATH has,
// and was then compared as "foo" with a full path: --start ran one more
// each time, --stop found none.
func TestExecNameIsLookedUpInPath(t *testing.T) {
	dir := t.TempDir()
	bin := copySelf(t, filepath.Join(dir, "pathdaemon"))
	pid := startSleeper(t, bin, nil)
	t.Setenv("PATH", dir)
	crit, err := matchCriteriaFrom(Options{Exec: "pathdaemon"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := FindMatchingPIDs(crit); err != nil || len(got) != 1 || got[0] != pid {
		t.Errorf("--exec pathdaemon matched %v, %v; want %d", got, err, pid)
	}
	if got := findExec("no-such-program-here"); got != "no-such-program-here" {
		t.Errorf("a name that is not in PATH became %q", got)
	}
}
