package process

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// --- Namespace / clone flags tests ---

func TestStartProcessWithUserNamespace(t *testing.T) {
	// CLONE_NEWUSER doesn't require CAP_SYS_ADMIN for unprivileged users
	params := ExecParams{
		Command:    []string{"/bin/id", "-u"},
		Cloneflags: syscall.CLONE_NEWUSER,
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Skipf("user namespace not supported: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if exit.ExecErr != nil {
		t.Skipf("exec failed in user ns: %v", exit.ExecErr)
	}
	// Process ran with default 1:1 UID mapping (ContainerID=0, HostID=current)
	if !exit.Status.Exited() {
		t.Errorf("process did not exit normally")
	}
}

func TestStartProcessWithCustomUidGidMappings(t *testing.T) {
	uid := os.Getuid()
	gid := os.Getgid()

	params := ExecParams{
		Command:    []string{"/bin/true"},
		Cloneflags: syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: uid, Size: 1},
		},
		GidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: gid, Size: 1},
		},
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Skipf("user namespace not supported: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if exit.ExecErr != nil {
		t.Fatalf("exec failed: %v", exit.ExecErr)
	}
	if !exit.ExitedClean() {
		t.Errorf("process did not exit cleanly: %v", exit.Status)
	}
}

func TestStartProcessDefaultUidMappingWhenUserNS(t *testing.T) {
	// When CLONE_NEWUSER is set but no explicit mappings, default 1:1 should be used
	params := ExecParams{
		Command:    []string{"/bin/true"},
		Cloneflags: syscall.CLONE_NEWUSER,
		// No UidMappings/GidMappings — defaults should kick in
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Skipf("user namespace not supported: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if exit.ExecErr != nil {
		t.Fatalf("exec failed: %v", exit.ExecErr)
	}
	if !exit.ExitedClean() {
		t.Errorf("process did not exit cleanly")
	}
}

func TestStartProcessNoCloneflags(t *testing.T) {
	// Zero cloneflags should work normally
	params := ExecParams{
		Command: []string{"/bin/true"},
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if !exit.ExitedClean() {
		t.Errorf("process did not exit cleanly")
	}
}

// --- Lock file tests ---

func TestStartProcessLockFile(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "test.lock")

	params := ExecParams{
		Command:  []string{"/bin/true"},
		LockFile: lockPath,
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess with lock-file failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if !exit.ExitedClean() {
		t.Errorf("process with lock-file did not exit cleanly")
	}

	// Lock file should exist
	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("lock file should exist: %v", err)
	}
}

func TestStartProcessLockFileContention(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "contended.lock")

	// Hold the lock ourselves
	lockFD, err := os.OpenFile(lockPath, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	defer lockFD.Close()

	if err := syscall.Flock(int(lockFD.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock: %v", err)
	}

	// Try to start a process that needs the same lock — should fail
	params := ExecParams{
		Command:  []string{"/bin/true"},
		LockFile: lockPath,
	}

	_, _, err = StartProcess(params)
	if err == nil {
		t.Fatal("expected error when lock is held, got nil")
	}
}

// --- Chroot test ---

// chroot needs CAP_SYS_CHROOT: not root, the test runs as root of a user
// namespace, which has it.
func TestStartProcessChroot(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{}) {
		return
	}

	// Into an empty directory the command cannot be found: the chroot was
	// applied before exec.
	if _, _, err := StartProcess(ExecParams{Command: []string{"/bin/true"}, Chroot: t.TempDir()}); err == nil {
		t.Fatal("StartProcess into an empty chroot succeeded; the chroot was not applied")
	}

	// Into / the command is where it always is.
	params := ExecParams{
		Command: []string{"/bin/true"},
		Chroot:  "/",
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess with chroot failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if !exit.ExitedClean() {
		t.Errorf("process with chroot did not exit cleanly")
	}
}

// --- Working directory test ---

func TestStartProcessWorkingDir(t *testing.T) {
	dir := t.TempDir()

	params := ExecParams{
		Command:    []string{"/bin/pwd"},
		WorkingDir: dir,
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess with working dir failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if !exit.ExitedClean() {
		t.Errorf("process with working dir did not exit cleanly")
	}
}

// --- New session test ---

func TestStartProcessNewSession(t *testing.T) {
	params := ExecParams{
		Command:    []string{"/bin/true"},
		NewSession: true,
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess with new session failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if !exit.ExitedClean() {
		t.Errorf("process with new session did not exit cleanly")
	}
}

// --- Environment test ---

func TestStartProcessEnv(t *testing.T) {
	params := ExecParams{
		Command: []string{"/bin/sh", "-c", "test \"$MY_TEST_VAR\" = hello"},
		Env:     []string{"MY_TEST_VAR=hello"},
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if !exit.ExitedClean() {
		t.Errorf("env var check failed, exit status: %d", exit.Status.ExitStatus())
	}
}

// --- Signal handling test ---

func TestStartProcessSignalGroup(t *testing.T) {
	// Start a sleep process and kill its process group
	params := ExecParams{
		Command: []string{"/bin/sleep", "60"},
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	// Kill the process group
	syscall.Kill(-pid, syscall.SIGTERM)

	exit := <-ch
	if !exit.Signaled() {
		t.Errorf("expected signaled exit, got %v", exit.Status)
	}
}

// --- Umask test ---

func TestStartProcessUmask(t *testing.T) {
	mask := uint32(0o077)
	params := ExecParams{
		// The child reports its inherited umask; exit 0 only if it
		// matches what we configured. Shells print umask either as
		// "077" or "0077" depending on implementation — accept both.
		Command: []string{"/bin/sh", "-c", `case "$(umask)" in 0077|077) exit 0 ;; *) exit 1 ;; esac`},
		Umask:   &mask,
	}

	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("StartProcess with umask failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	exit := <-ch
	if !exit.ExitedClean() {
		t.Errorf("child did not see umask 0077 (exit status %d)", exit.Status.ExitStatus())
	}
}

func TestStartProcessUmaskNilLeavesProcessUmask(t *testing.T) {
	// With Umask unset, slinit must not touch its own umask. Set a
	// distinctive mask, start a child, confirm slinit's mask is unchanged
	// afterwards.
	old := syscall.Umask(0o123)
	defer syscall.Umask(old)

	_, ch, err := StartProcess(ExecParams{Command: []string{"/bin/true"}})
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	<-ch

	cur := syscall.Umask(0o123)
	if cur != 0o123 {
		t.Errorf("slinit umask changed to %#o, want 0o123", cur)
	}
}

// --- Empty command test ---

func TestStartProcessEmptyCommand(t *testing.T) {
	params := ExecParams{
		Command: []string{},
	}

	_, _, err := StartProcess(params)
	if err == nil {
		t.Fatal("expected error for empty command")
	}
}

func TestStartProcessNonexistentBinary(t *testing.T) {
	params := ExecParams{
		Command: []string{"/nonexistent/binary/path"},
	}

	_, _, err := StartProcess(params)
	if err == nil {
		t.Fatal("expected error for nonexistent binary")
	}
}

// TestStartProcessArgv0Override verifies the runit chpst -b analogue:
// the child sees params.Argv0 as its argv[0] while the kernel still
// exec's Command[0]. The child prints $0 (its argv[0]) which we read
// through the OutputPipe.
func TestStartProcessArgv0Override(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()

	params := ExecParams{
		Command:    []string{"/bin/sh", "-c", "printf %s \"$0\""},
		Argv0:      "my-fake-name",
		OutputPipe: w,
	}

	pid, ch, err := StartProcess(params)
	w.Close() // parent's copy — child kept one via cmd.Stdout
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("expected positive PID, got %d", pid)
	}

	buf := make([]byte, 128)
	n, _ := r.Read(buf)
	exit := <-ch
	if !exit.ExitedClean() {
		t.Fatalf("child did not exit cleanly: %v", exit.Status)
	}

	got := string(buf[:n])
	if got != "my-fake-name" {
		t.Errorf("argv[0] = %q, want %q", got, "my-fake-name")
	}
}

// TestStartProcessArgv0Empty confirms the default: with Argv0 unset,
// the child's argv[0] equals Command[0].
func TestStartProcessArgv0Empty(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()

	params := ExecParams{
		Command:    []string{"/bin/sh", "-c", "printf %s \"$0\""},
		OutputPipe: w,
	}

	_, ch, err := StartProcess(params)
	w.Close()
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	buf := make([]byte, 128)
	n, _ := r.Read(buf)
	<-ch

	got := string(buf[:n])
	if got != "/bin/sh" {
		t.Errorf("argv[0] = %q, want %q (Command[0])", got, "/bin/sh")
	}
}

// TestWrapWithRunnerEmitsArgv0 checks that when the runner wrap is
// active, Argv0 becomes --argv0=<value> so the override survives the
// runner's own exec.
func TestWrapWithRunnerEmitsArgv0(t *testing.T) {
	p := ExecParams{
		RunnerPath: "/usr/lib/slinit/slinit-runner",
		Command:    []string{"/usr/sbin/sshd", "-D"},
		Argv0:      "sshd: main",
		NoNewPrivs: true, // any flag that triggers needsRunnerWrap
	}
	if !needsRunnerWrap(p) {
		t.Fatal("needsRunnerWrap = false; test premise broken")
	}
	argv := wrapWithRunner(p)

	found := false
	for _, a := range argv {
		if a == "--argv0=sshd: main" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("--argv0=sshd: main missing from wrapped argv: %v", argv)
	}

	// Trailing "-- Command..." block must still contain the real binary.
	sepIdx := -1
	for i, a := range argv {
		if a == "--" {
			sepIdx = i
			break
		}
	}
	if sepIdx < 0 || sepIdx+1 >= len(argv) || argv[sepIdx+1] != "/usr/sbin/sshd" {
		t.Errorf("real binary should follow --; argv = %v", argv)
	}
}

// TestWrapWithRunnerOmitsArgv0WhenUnset guards against the flag
// leaking in when the operator did not configure command-argv0.
func TestWrapWithRunnerOmitsArgv0WhenUnset(t *testing.T) {
	p := ExecParams{
		RunnerPath: "/usr/lib/slinit/slinit-runner",
		Command:    []string{"/usr/sbin/sshd"},
		NoNewPrivs: true,
	}
	argv := wrapWithRunner(p)
	if len(argv) < 2 || argv[0] != p.RunnerPath {
		t.Fatalf("not wrapped: %v", argv)
	}
	for _, a := range argv {
		if len(a) >= 8 && a[:8] == "--argv0=" {
			t.Errorf("--argv0 leaked into wrapped argv: %v", argv)
		}
	}
}

// Without slinit-runner, everything the runner would apply used to be
// skipped in silence: no error, no log, and a service running with none of
// the seccomp, LSM confinement or capability bounds its configuration asked
// for, looking perfectly healthy. no-new-privs already refused to start in
// that situation; the rest did not.
//
// Confinement now fails closed, because a service whose configuration says
// it is sandboxed and is not is worse than one that does not start — the
// first is a hole nobody sees, the second an error somebody fixes.
func TestConfinementFailsClosedWithoutTheRunner(t *testing.T) {
	cases := []struct {
		name  string
		apply func(*ExecParams)
		want  string
	}{
		{"seccomp", func(p *ExecParams) { p.SeccompFilter = []string{"@system-service"} }, "seccomp filter"},
		{"hardening", func(p *ExecParams) { p.RestrictRealtime = true }, "hardening"},
		{"sandbox", func(p *ExecParams) { p.PrivateTmp = true }, "sandbox"},
		{"apparmor", func(p *ExecParams) { p.AppArmorProfile = "slinit-test" }, "AppArmor"},
		{"selinux", func(p *ExecParams) { p.SELinuxContext = "system_u:system_r:t" }, "SELinux"},
		{"smack", func(p *ExecParams) { p.SMACKProcessLabel = "web" }, "SMACK"},
		{"bounding caps", func(p *ExecParams) { p.BoundingCaps = []uintptr{10} }, "capability bounding set"},
		{"no-new-privs", func(p *ExecParams) { p.NoNewPrivs = true }, "no-new-privs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := ExecParams{
				ServiceName: "confined",
				Command:     []string{"/bin/true"},
				// RunnerPath deliberately empty.
			}
			tc.apply(&params)

			pid, ch, err := StartProcess(params)
			if err == nil {
				t.Fatalf("started pid %d unconfined; %s was requested and silently dropped", pid, tc.name)
			}
			if ch != nil {
				t.Error("an exit channel was returned for a start that failed")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name the missing %s", err, tc.want)
			}
			if !strings.Contains(err.Error(), "slinit-runner") {
				t.Errorf("error %q does not say what is missing or where to put it", err)
			}
		})
	}
}

// The other half of the decision: options that are not confinement must not
// stop a service from starting. Losing mlockall costs performance; refusing
// to boot over it would be the larger harm. They are reported instead.
func TestNonConfinementStartsWithoutTheRunner(t *testing.T) {
	cases := []struct {
		name  string
		apply func(*ExecParams)
	}{
		{"mlockall", func(p *ExecParams) { p.MlockallFlags = 1 }},
		{"numa mempolicy", func(p *ExecParams) { p.NumaMempolicySet = true }},
		{"memory thp", func(p *ExecParams) { p.MemoryTHP = "always" }},
		{"debug stop", func(p *ExecParams) { p.DebugStop = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := ExecParams{
				ServiceName: "unconfined-but-fine",
				Command:     []string{"/bin/true"},
			}
			tc.apply(&params)

			pid, ch, err := StartProcess(params)
			if err != nil {
				t.Fatalf("refused to start over %s, which is not confinement: %v", tc.name, err)
			}
			if pid <= 0 {
				t.Errorf("pid = %d", pid)
			}
			if ch != nil {
				<-ch
			}
		})
	}
}

// With the runner present nothing changes: the wrap happens as before and no
// error is produced. This is the guard that the new check only fires when the
// runner is genuinely absent.
func TestConfinementStartsNormallyWithARunner(t *testing.T) {
	params := ExecParams{
		ServiceName: "confined",
		Command:     []string{"/bin/true"},
		RunnerPath:  "/bin/true", // stands in for slinit-runner
		PrivateTmp:  true,
	}
	pid, ch, err := StartProcess(params)
	if err != nil {
		t.Fatalf("refused to start with a runner available: %v", err)
	}
	if pid <= 0 {
		t.Errorf("pid = %d", pid)
	}
	if ch != nil {
		<-ch
	}
}

// With mlockall the runner raises RLIMIT_MEMLOCK to unlimited, which
// would undo an explicit rlimit-memlock: slinit applies that before the
// runner gets there. --keep-memlock tells it not to, and only then.
func TestWrapWithRunnerKeepsExplicitMemlock(t *testing.T) {
	memlock := Rlimit{Resource: unix.RLIMIT_MEMLOCK, Soft: 1 << 20, Hard: 1 << 20}
	nofile := Rlimit{Resource: unix.RLIMIT_NOFILE, Soft: 1024, Hard: 1024}
	for _, c := range []struct {
		name    string
		mlock   int
		limits  []Rlimit
		wantArg bool
	}{
		{"mlockall+memlock", 3, []Rlimit{nofile, memlock}, true},
		{"mlockall-only", 3, []Rlimit{nofile}, false},
	} {
		p := ExecParams{
			RunnerPath:    "/usr/lib/slinit/slinit-runner",
			Command:       []string{"/bin/true"},
			MlockallFlags: c.mlock,
			Rlimits:       c.limits,
		}
		got := false
		for _, a := range wrapWithRunner(p) {
			if a == "--keep-memlock" {
				got = true
			}
		}
		if got != c.wantArg {
			t.Errorf("%s: --keep-memlock present = %v, want %v", c.name, got, c.wantArg)
		}
	}
}

// What is no group of a service is never signalled as one.
func TestIsGroup(t *testing.T) {
	for pgid, want := range map[int]bool{-1: false, 0: false, 1: false, 2: true, 4711: true} {
		if got := isGroup(pgid); got != want {
			t.Errorf("isGroup(%d) = %t", pgid, got)
		}
	}
}
