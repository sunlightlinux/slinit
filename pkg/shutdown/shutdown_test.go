package shutdown

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func testLogger() *logging.Logger {
	return logging.New(logging.LevelError)
}

// fakeFileInfo is a minimal os.FileInfo for snapshot-presence tests.
type fakeFileInfo struct{}

func (fakeFileInfo) Name() string       { return "snapshot.json" }
func (fakeFileInfo) Size() int64        { return 0 }
func (fakeFileInfo) Mode() os.FileMode  { return 0o600 }
func (fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (fakeFileInfo) IsDir() bool        { return false }
func (fakeFileInfo) Sys() any           { return nil }

func TestKillAllProcesses(t *testing.T) {
	// KillAllProcesses refuses kill(-1) unless it is PID 1, so a test
	// that means to exercise the sweep has to say it is. Everything
	// else in this package is refused by that guard, which is the
	// point: it exists because adding the sweep to the soft-reboot path
	// made five tests signal the developer's own session.
	origGetpid := getpidFunc
	getpidFunc = func() int { return 1 }
	defer func() { getpidFunc = origGetpid }()

	// Track syscall invocations
	var calls []struct {
		pid int
		sig syscall.Signal
	}

	origKill := killFunc
	killFunc = func(pid int, sig syscall.Signal) error {
		calls = append(calls, struct {
			pid int
			sig syscall.Signal
		}{pid, sig})
		return syscall.ESRCH // No processes to signal
	}
	defer func() { killFunc = origKill }()

	// Zero grace period for fast test
	origGrace := killGracePeriod
	killGracePeriod = 0
	defer func() { killGracePeriod = origGrace }()

	KillAllProcesses(testLogger())

	if len(calls) != 2 {
		t.Fatalf("Expected 2 kill calls, got %d", len(calls))
	}

	// First call: SIGTERM to all processes
	if calls[0].pid != -1 || calls[0].sig != syscall.SIGTERM {
		t.Fatalf("Expected kill(-1, SIGTERM), got kill(%d, %v)", calls[0].pid, calls[0].sig)
	}

	// Second call: SIGKILL to remaining processes
	if calls[1].pid != -1 || calls[1].sig != syscall.SIGKILL {
		t.Fatalf("Expected kill(-1, SIGKILL), got kill(%d, %v)", calls[1].pid, calls[1].sig)
	}
}

func TestSetKillGracePeriod(t *testing.T) {
	orig := killGracePeriod
	defer func() { killGracePeriod = orig }()

	SetKillGracePeriod(5 * time.Second)
	if KillGracePeriod() != 5*time.Second {
		t.Errorf("KillGracePeriod() = %v, want 5s", KillGracePeriod())
	}

	// Negative clamps to 0.
	SetKillGracePeriod(-1 * time.Second)
	if KillGracePeriod() != 0 {
		t.Errorf("KillGracePeriod() = %v, want 0 for negative input", KillGracePeriod())
	}
}

func TestRebootSystemHalt(t *testing.T) {
	var receivedCmd int
	origReboot := rebootFunc
	rebootFunc = func(cmd int) error {
		receivedCmd = cmd
		return nil
	}
	defer func() { rebootFunc = origReboot }()

	err := rebootSystem(service.ShutdownHalt)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if receivedCmd != syscall.LINUX_REBOOT_CMD_HALT {
		t.Fatalf("Expected HALT cmd, got %d", receivedCmd)
	}
}

func TestRebootSystemPoweroff(t *testing.T) {
	var receivedCmd int
	origReboot := rebootFunc
	rebootFunc = func(cmd int) error {
		receivedCmd = cmd
		return nil
	}
	defer func() { rebootFunc = origReboot }()

	err := rebootSystem(service.ShutdownPoweroff)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if receivedCmd != syscall.LINUX_REBOOT_CMD_POWER_OFF {
		t.Fatalf("Expected POWER_OFF cmd, got %d", receivedCmd)
	}
}

func TestRebootSystemReboot(t *testing.T) {
	var receivedCmd int
	origReboot := rebootFunc
	rebootFunc = func(cmd int) error {
		receivedCmd = cmd
		return nil
	}
	defer func() { rebootFunc = origReboot }()

	err := rebootSystem(service.ShutdownReboot)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if receivedCmd != syscall.LINUX_REBOOT_CMD_RESTART {
		t.Fatalf("Expected RESTART cmd, got %d", receivedCmd)
	}
}

func TestShutdownTypeMapping(t *testing.T) {
	origReboot := rebootFunc
	defer func() { rebootFunc = origReboot }()

	tests := []struct {
		shutType    service.ShutdownType
		expectedCmd int
	}{
		{service.ShutdownHalt, syscall.LINUX_REBOOT_CMD_HALT},
		{service.ShutdownPoweroff, syscall.LINUX_REBOOT_CMD_POWER_OFF},
		{service.ShutdownReboot, syscall.LINUX_REBOOT_CMD_RESTART},
		{service.ShutdownKexec, 0x45584543},                   // LINUX_REBOOT_CMD_KEXEC
		{service.ShutdownNone, syscall.LINUX_REBOOT_CMD_HALT}, // default fallback
	}

	for _, tt := range tests {
		var receivedCmd int
		rebootFunc = func(cmd int) error {
			receivedCmd = cmd
			return nil
		}

		err := rebootSystem(tt.shutType)
		if err != nil {
			t.Errorf("ShutdownType %s: unexpected error: %v", tt.shutType, err)
		}
		if receivedCmd != tt.expectedCmd {
			t.Errorf("ShutdownType %s: expected cmd %d, got %d", tt.shutType, tt.expectedCmd, receivedCmd)
		}
	}
}

func TestShutdownTypeArg(t *testing.T) {
	tests := []struct {
		st       service.ShutdownType
		expected string
	}{
		{service.ShutdownReboot, "reboot"},
		{service.ShutdownHalt, "halt"},
		{service.ShutdownPoweroff, "poweroff"},
		{service.ShutdownSoftReboot, "soft"},
		{service.ShutdownKexec, "kexec"},
		{service.ShutdownNone, "halt"},
	}

	for _, tt := range tests {
		got := shutdownTypeArg(tt.st)
		if got != tt.expected {
			t.Errorf("shutdownTypeArg(%s) = %q, want %q", tt.st, got, tt.expected)
		}
	}
}

func TestRunShutdownHookSuccess(t *testing.T) {
	// Create a temporary hook script that exits 0
	dir := t.TempDir()
	hookPath := filepath.Join(dir, "shutdown-hook")
	err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 0\n"), 0755)
	if err != nil {
		t.Fatalf("Failed to create hook: %v", err)
	}

	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{hookPath}
	defer func() { shutdownHookPaths = origPaths }()

	logger := logging.New(logging.LevelDebug)
	result := runShutdownHook(service.ShutdownReboot, logger)
	if !result {
		t.Error("Expected hook to return true (success)")
	}
}

func TestRunShutdownHookFailure(t *testing.T) {
	// Create a hook that exits non-zero
	dir := t.TempDir()
	hookPath := filepath.Join(dir, "shutdown-hook")
	err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0755)
	if err != nil {
		t.Fatalf("Failed to create hook: %v", err)
	}

	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{hookPath}
	defer func() { shutdownHookPaths = origPaths }()

	logger := logging.New(logging.LevelDebug)
	result := runShutdownHook(service.ShutdownHalt, logger)
	if result {
		t.Error("Expected hook to return false (failure)")
	}
}

func TestRunShutdownHookNotFound(t *testing.T) {
	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{"/nonexistent/path/shutdown-hook"}
	defer func() { shutdownHookPaths = origPaths }()

	logger := logging.New(logging.LevelDebug)
	result := runShutdownHook(service.ShutdownPoweroff, logger)
	if result {
		t.Error("Expected false when no hook found")
	}
}

func TestRunShutdownHookNotExecutable(t *testing.T) {
	// Create a hook that is NOT executable
	dir := t.TempDir()
	hookPath := filepath.Join(dir, "shutdown-hook")
	err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 0\n"), 0644)
	if err != nil {
		t.Fatalf("Failed to create hook: %v", err)
	}

	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{hookPath}
	defer func() { shutdownHookPaths = origPaths }()

	logger := logging.New(logging.LevelDebug)
	result := runShutdownHook(service.ShutdownReboot, logger)
	if result {
		t.Error("Expected false when hook is not executable")
	}
}

func TestRunShutdownHookReceivesArg(t *testing.T) {
	// Create a hook that writes its argument to a file
	dir := t.TempDir()
	hookPath := filepath.Join(dir, "shutdown-hook")
	outFile := filepath.Join(dir, "arg.txt")
	script := "#!/bin/sh\necho \"$1\" > " + outFile + "\n"
	err := os.WriteFile(hookPath, []byte(script), 0755)
	if err != nil {
		t.Fatalf("Failed to create hook: %v", err)
	}

	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{hookPath}
	defer func() { shutdownHookPaths = origPaths }()

	logger := logging.New(logging.LevelDebug)
	runShutdownHook(service.ShutdownPoweroff, logger)

	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("Failed to read arg file: %v", err)
	}
	got := string(data)
	if got != "poweroff\n" {
		t.Errorf("Hook received arg %q, want %q", got, "poweroff\n")
	}
}

// TestShutdownHookPathsIncludeDinitCompat locks in the dinit-migrant
// UX contract: a fresh install ships with both slinit-native paths
// and dinit fallback paths, in that order (slinit-native wins).
// Mirrors the /etc/dinit/environment fallback wired into
// cmd/slinit/main.go so a dinit → slinit switch keeps working
// silently regardless of whether the operator has moved their hook
// under /etc/slinit yet.
func TestShutdownHookPathsIncludeDinitCompat(t *testing.T) {
	want := []string{
		"/etc/slinit/shutdown-hook",
		"/lib/slinit/shutdown-hook",
		"/etc/dinit/shutdown-hook",
		"/lib/dinit/shutdown-hook",
	}
	if len(productionShutdownHookPaths) != len(want) {
		t.Fatalf("productionShutdownHookPaths length = %d, want %d (paths: %v)",
			len(productionShutdownHookPaths), len(want), productionShutdownHookPaths)
	}
	for i, p := range want {
		if productionShutdownHookPaths[i] != p {
			t.Errorf("productionShutdownHookPaths[%d] = %q, want %q", i, productionShutdownHookPaths[i], p)
		}
	}
}

// TestRunShutdownHookDinitFallback: slinit paths absent, dinit path
// present → hook still runs. Regression against the pre-fix state
// where a dinit migrant's hook was silently skipped.
func TestRunShutdownHookDinitFallback(t *testing.T) {
	dir := t.TempDir()
	slinitPath := filepath.Join(dir, "etc-slinit-shutdown-hook") // won't exist
	dinitPath := filepath.Join(dir, "etc-dinit-shutdown-hook")
	marker := filepath.Join(dir, "hook-ran")
	script := "#!/bin/sh\ntouch " + marker + "\n"
	if err := os.WriteFile(dinitPath, []byte(script), 0755); err != nil {
		t.Fatalf("write dinit hook: %v", err)
	}

	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{slinitPath, dinitPath}
	defer func() { shutdownHookPaths = origPaths }()

	logger := logging.New(logging.LevelDebug)
	if !runShutdownHook(service.ShutdownReboot, logger) {
		t.Fatal("dinit-compat hook should have run and returned true")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("dinit hook marker not written: %v", err)
	}
}

// TestRunShutdownHookSlinitWinsOverDinit: when both paths exist, the
// slinit-native path is chosen. Guarantees dinit-compat doesn't
// shadow a properly-installed slinit hook.
func TestRunShutdownHookSlinitWinsOverDinit(t *testing.T) {
	dir := t.TempDir()
	slinitPath := filepath.Join(dir, "slinit-hook")
	dinitPath := filepath.Join(dir, "dinit-hook")
	marker := filepath.Join(dir, "which-ran")
	slinitScript := "#!/bin/sh\necho slinit > " + marker + "\n"
	dinitScript := "#!/bin/sh\necho dinit > " + marker + "\n"
	if err := os.WriteFile(slinitPath, []byte(slinitScript), 0755); err != nil {
		t.Fatalf("write slinit hook: %v", err)
	}
	if err := os.WriteFile(dinitPath, []byte(dinitScript), 0755); err != nil {
		t.Fatalf("write dinit hook: %v", err)
	}

	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{slinitPath, dinitPath}
	defer func() { shutdownHookPaths = origPaths }()

	logger := logging.New(logging.LevelDebug)
	if !runShutdownHook(service.ShutdownReboot, logger) {
		t.Fatal("expected hook success")
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if got := string(data); got != "slinit\n" {
		t.Errorf("hook winner = %q, want slinit (dinit path must not shadow)", got)
	}
}

// runExecuteWithMocks runs Execute with a mocked reboot/hook/kill/sync
// stack and returns whether sync + logShutdown ran. Used by the
// SetSyncEnabled / SetWtmpEnabled tests below.
func runExecuteWithMocks(t *testing.T) (syncRan, wtmpRan bool) {
	t.Helper()
	return runExecuteWithMocksHook(t, nil)
}

// runExecuteWithMocksHook is runExecuteWithMocks with hook run after the
// mocks are in place, to replace some of them.
func runExecuteWithMocksHook(t *testing.T, hook func()) (syncRan, wtmpRan bool) {
	t.Helper()
	origKill, origSync, origReboot, origHook := killFunc, syncFunc, rebootFunc, runHookFunc
	origLogout, origLogshut, origGrace := logoutAllUsersFunc, logShutdownFunc, killGracePeriod
	killFunc = func(int, syscall.Signal) error { return syscall.ESRCH }
	syncFunc = func() { syncRan = true }
	rebootFunc = func(int) error { return nil }
	runHookFunc = func(service.ShutdownType, *logging.Logger) bool { return true }
	logoutAllUsersFunc = func() int { return 0 }
	logShutdownFunc = func() bool { wtmpRan = true; return true }
	killGracePeriod = 0
	defer func() {
		killFunc, syncFunc, rebootFunc, runHookFunc = origKill, origSync, origReboot, origHook
		logoutAllUsersFunc, logShutdownFunc, killGracePeriod = origLogout, origLogshut, origGrace
	}()
	if hook != nil {
		hook()
	}

	done := make(chan struct{})
	go func() {
		rebootFunc = func(int) error {
			close(done)
			select {}
		}
		Execute(service.ShutdownReboot, testLogger())
	}()
	<-done
	return syncRan, wtmpRan
}

func TestExecuteRespectsSyncEnabled(t *testing.T) {
	orig := syncEnabled
	defer func() { syncEnabled = orig }()

	SetSyncEnabled(false)
	syncRan, _ := runExecuteWithMocks(t)
	if syncRan {
		t.Error("syncFunc called despite SetSyncEnabled(false)")
	}

	SetSyncEnabled(true)
	syncRan, _ = runExecuteWithMocks(t)
	if !syncRan {
		t.Error("syncFunc not called despite SetSyncEnabled(true)")
	}
}

func TestExecuteRespectsWtmpEnabled(t *testing.T) {
	orig := wtmpEnabled
	defer func() { wtmpEnabled = orig }()

	SetWtmpEnabled(false)
	_, wtmpRan := runExecuteWithMocks(t)
	if wtmpRan {
		t.Error("logShutdownFunc called despite SetWtmpEnabled(false)")
	}

	SetWtmpEnabled(true)
	_, wtmpRan = runExecuteWithMocks(t)
	if !wtmpRan {
		t.Error("logShutdownFunc not called despite SetWtmpEnabled(true)")
	}
}

// TestExecuteHonoursFinalSleep verifies that Execute calls the sleep
// primitive with the configured duration between the SIGKILL wave
// and the umount step. Uses the sleepFunc mock so the test doesn't
// actually sleep — asserts on the recorded duration.
func TestExecuteHonoursFinalSleep(t *testing.T) {
	origSleep, origFS := sleepFunc, finalSleep
	defer func() { sleepFunc, finalSleep = origSleep, origFS }()

	var slept time.Duration
	sleepFunc = func(d time.Duration) { slept = d }
	SetFinalSleep(750 * time.Millisecond)

	runExecuteWithMocks(t)

	if slept != 750*time.Millisecond {
		t.Errorf("finalSleep applied: got %v, want 750ms", slept)
	}
}

// TestExecuteSkipsFinalSleepWhenZero: the default fast path must
// NOT call sleepFunc at all when finalSleep is 0. Guards against a
// regression where a zero duration would still take the branch.
func TestExecuteSkipsFinalSleepWhenZero(t *testing.T) {
	origSleep, origFS := sleepFunc, finalSleep
	defer func() { sleepFunc, finalSleep = origSleep, origFS }()

	var called bool
	sleepFunc = func(time.Duration) { called = true }
	SetFinalSleep(0)

	runExecuteWithMocks(t)

	if called {
		t.Error("sleepFunc invoked with finalSleep=0; want fast path")
	}
}

func TestExecuteWithHook(t *testing.T) {
	// Mock all syscalls to prevent real shutdown
	origKill := killFunc
	origSync := syncFunc
	origReboot := rebootFunc
	origHook := runHookFunc
	origGrace := killGracePeriod

	killFunc = func(pid int, sig syscall.Signal) error { return syscall.ESRCH }
	syncFunc = func() {}
	rebootFunc = func(cmd int) error { return nil }
	killGracePeriod = 0

	// Hook returns true → swapoff/umount should NOT be called
	hookCalled := false
	runHookFunc = func(st service.ShutdownType, l *logging.Logger) bool {
		hookCalled = true
		return true
	}

	defer func() {
		killFunc = origKill
		syncFunc = origSync
		rebootFunc = origReboot
		runHookFunc = origHook
		killGracePeriod = origGrace
	}()

	// Execute won't return (InfiniteHold) but rebootFunc returns nil
	// which leads to InfiniteHold - we can't test that, but we can
	// verify the hook was called by running in a goroutine with a timeout
	done := make(chan struct{})
	go func() {
		// Override rebootFunc to signal completion instead of holding
		rebootFunc = func(cmd int) error {
			close(done)
			// Block forever to prevent InfiniteHold from being reached
			select {}
		}
		Execute(service.ShutdownReboot, logging.New(logging.LevelError))
	}()

	<-done
	if !hookCalled {
		t.Error("Expected shutdown hook to be called")
	}
}

func TestSoftReboot(t *testing.T) {
	// Mock all syscall functions
	origKill := killFunc
	origSync := syncFunc
	origExec := execFunc

	killFunc = func(pid int, sig syscall.Signal) error { return syscall.ESRCH }
	syncFunc = func() {}

	var execCalled bool
	var execPath string
	execFunc = func(argv0 string, argv []string, envv []string) error {
		execCalled = true
		execPath = argv0
		return nil // In reality, Exec never returns on success
	}

	defer func() {
		killFunc = origKill
		syncFunc = origSync
		execFunc = origExec
	}()

	err := SoftReboot(testLogger(), nil)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !execCalled {
		t.Fatal("Expected exec to be called")
	}
	if execPath == "" {
		t.Fatal("Expected non-empty exec path")
	}
}

func TestSoftRebootArgvNoSnapshot(t *testing.T) {
	// Snapshot file absent → argv unchanged.
	orig := statFunc
	statFunc = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	defer func() { statFunc = orig }()

	args := []string{"/sbin/slinit", "-s"}
	got := softRebootArgv(args, "/run/slinit/x.json")
	if !reflect.DeepEqual(got, args) {
		t.Errorf("argv = %v, want unchanged %v", got, args)
	}
}

// parseSoftRebootArgv runs argv through flag parsing the way cmd/slinit
// does, and reports what the new generation would actually see.
//
// Asserting on this instead of on argv's layout is the point. The tests
// these replaced compared against an exact slice with the flags
// appended, which is precisely the arrangement that does not work: the
// kernel hands init its command-line words as positional arguments, Go's
// flag package stops at the first one, and both injected flags were
// silently ignored on every real installation. The layout was pinned;
// the requirement was not.
func parseSoftRebootArgv(t *testing.T, argv []string) (snapPath, runMode string) {
	t.Helper()
	fs := flag.NewFlagSet("slinit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&snapPath, "restore-from-snapshot", "", "")
	fs.StringVar(&runMode, "run-mode", "mount", "")
	// slinit has many more flags than the two under test; declaring the
	// ones that appear in these argvs keeps the harness from failing on
	// its own incompleteness instead of on the code.
	fs.Bool("s", false, "system mode")
	if err := fs.Parse(argv[1:]); err != nil {
		t.Fatalf("parsing %v: %v", argv, err)
	}
	return snapPath, runMode
}

func TestSoftRebootArgvFlagsAreParseable(t *testing.T) {
	orig := statFunc
	statFunc = func(string) (os.FileInfo, error) { return fakeFileInfo{}, nil }
	defer func() { statFunc = orig }()

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"flags only", []string{"/sbin/slinit", "-s"}},
		// The shape every real install has: the kernel passes its own
		// cmdline words to init as positionals. Observed on hardware as
		// `slinit slinit.debug quiet loglevel=3 fbcon=nodefer`.
		{"kernel positionals", []string{
			"/usr/bin/slinit", "slinit.debug", "quiet", "loglevel=3", "fbcon=nodefer",
		}},
		// A second soft reboot inherits the previous generation's argv.
		{"second soft reboot", []string{
			"/usr/bin/slinit", "quiet",
			"--restore-from-snapshot=/run/slinit/old.json", "--run-mode=keep",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := softRebootArgv(tc.args, "/run/slinit/x.json")
			snapPath, runMode := parseSoftRebootArgv(t, got)
			if snapPath != "/run/slinit/x.json" {
				t.Errorf("restore-from-snapshot = %q, want the snapshot path; argv = %v",
					snapPath, got)
			}
			// run-mode=keep is what stops slinit re-staging /run and
			// stacking a fresh tmpfs over the snapshot it just wrote.
			if runMode != "keep" {
				t.Errorf("run-mode = %q, want \"keep\"; argv = %v", runMode, got)
			}
		})
	}
}

func TestSoftRebootArgvKeepsKernelPositionals(t *testing.T) {
	// slinit reads the kernel's words via flag.Args(), so injecting must
	// not drop them.
	orig := statFunc
	statFunc = func(string) (os.FileInfo, error) { return fakeFileInfo{}, nil }
	defer func() { statFunc = orig }()

	args := []string{"/usr/bin/slinit", "slinit.debug", "quiet", "fbcon=nodefer"}
	got := softRebootArgv(args, "/run/slinit/x.json")
	for _, want := range []string{"slinit.debug", "quiet", "fbcon=nodefer"} {
		found := false
		for _, a := range got {
			if a == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("kernel argument %q was dropped; argv = %v", want, got)
		}
	}
	if got[0] != args[0] {
		t.Errorf("argv[0] = %q, want %q", got[0], args[0])
	}
}

func TestSoftRebootArgvDoesNotDuplicateFlags(t *testing.T) {
	// A stale copy from the previous generation must be removed, not
	// left in place: replacing in position would leave the flag exactly
	// where flag.Parse cannot reach it.
	orig := statFunc
	statFunc = func(string) (os.FileInfo, error) { return fakeFileInfo{}, nil }
	defer func() { statFunc = orig }()

	args := []string{
		"/sbin/slinit",
		"--restore-from-snapshot=/old.json",
		"--run-mode=mount",
		"-s",
	}
	got := softRebootArgv(args, "/run/slinit/new.json")
	counts := map[string]int{}
	for _, a := range got {
		switch {
		case strings.HasPrefix(a, "--restore-from-snapshot="):
			counts["snap"]++
		case strings.HasPrefix(a, "--run-mode="):
			counts["mode"]++
		}
	}
	if counts["snap"] != 1 || counts["mode"] != 1 {
		t.Errorf("flags duplicated: snap=%d mode=%d; argv = %v",
			counts["snap"], counts["mode"], got)
	}
	if strings.Contains(strings.Join(got, " "), "/old.json") {
		t.Errorf("stale snapshot path survived; argv = %v", got)
	}
}

func TestSoftRebootRunsShutdownHook(t *testing.T) {
	origKill := killFunc
	origSync := syncFunc
	origExec := execFunc
	origHook := runHookFunc

	killFunc = func(pid int, sig syscall.Signal) error { return syscall.ESRCH }
	syncFunc = func() {}
	execFunc = func(argv0 string, argv []string, envv []string) error { return nil }

	hookCalled := false
	var hookShutType service.ShutdownType
	runHookFunc = func(st service.ShutdownType, l *logging.Logger) bool {
		hookCalled = true
		hookShutType = st
		return true
	}

	defer func() {
		killFunc = origKill
		syncFunc = origSync
		execFunc = origExec
		runHookFunc = origHook
	}()

	err := SoftReboot(testLogger(), nil)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !hookCalled {
		t.Fatal("Expected shutdown hook to be called during soft reboot")
	}
	if hookShutType != service.ShutdownSoftReboot {
		t.Fatalf("Expected hook type ShutdownSoftReboot, got %v", hookShutType)
	}
}

// TestExecuteKexecFallsBackToNormalReboot verifies the ergonomic fix
// for the "shutdown kexec without a preloaded kernel" trap: instead
// of leaving the box in InfiniteHold with an EINVAL error, Execute
// should retry with LINUX_REBOOT_CMD_RESTART so the operator's
// intent (get the box back) is honored.
func TestExecuteKexecFallsBackToNormalReboot(t *testing.T) {
	origKill, origSync, origReboot, origHook := killFunc, syncFunc, rebootFunc, runHookFunc
	origLogout, origLogshut, origGrace := logoutAllUsersFunc, logShutdownFunc, killGracePeriod

	killFunc = func(int, syscall.Signal) error { return nil }
	syncFunc = func() {}
	runHookFunc = func(service.ShutdownType, *logging.Logger) bool { return true }
	logoutAllUsersFunc = func() int { return 0 }
	logShutdownFunc = func() bool { return true }
	killGracePeriod = 0
	defer func() {
		killFunc, syncFunc, rebootFunc, runHookFunc = origKill, origSync, origReboot, origHook
		logoutAllUsersFunc, logShutdownFunc, killGracePeriod = origLogout, origLogshut, origGrace
	}()

	const kexecCmd = 0x45584543
	var seen []int
	done := make(chan struct{})
	go func() {
		rebootFunc = func(cmd int) error {
			seen = append(seen, cmd)
			// First call is the kexec attempt — simulate the
			// kernel's "no kexec kernel loaded" response.
			if cmd == kexecCmd {
				return syscall.EINVAL
			}
			// Second call is the fallback RESTART — succeed
			// visibly so the test goroutine hangs where the real
			// path would too, then signal.
			close(done)
			select {}
		}
		Execute(service.ShutdownKexec, testLogger())
	}()
	<-done

	if len(seen) < 2 {
		t.Fatalf("expected two reboot syscalls (kexec + fallback), got %d: %v", len(seen), seen)
	}
	if seen[0] != kexecCmd {
		t.Errorf("first call: got 0x%x, want 0x%x (kexec)", seen[0], kexecCmd)
	}
	if seen[1] != syscall.LINUX_REBOOT_CMD_RESTART {
		t.Errorf("fallback: got 0x%x, want 0x%x (RESTART)", seen[1], syscall.LINUX_REBOOT_CMD_RESTART)
	}
}

// The grace is a limit, not a delay: with nothing left it ends at once, and
// with a survivor it runs out, then SIGKILL still goes.
func TestKillAllProcessesStopsWaitingWhenNothingIsLeft(t *testing.T) {
	origGetpid, origKill, origGrace, origPoll := getpidFunc, killFunc, killGracePeriod, killPollInterval
	origSurvivors := survivorsFunc
	defer func() {
		getpidFunc, killFunc, killGracePeriod, killPollInterval = origGetpid, origKill, origGrace, origPoll
		survivorsFunc = origSurvivors
	}()
	getpidFunc = func() int { return 1 }
	killGracePeriod, killPollInterval = 400*time.Millisecond, 5*time.Millisecond

	for _, c := range []struct {
		name     string
		survives int // probes that still find a process; -1 is all of them
		fast     bool
	}{{"nothing left", 0, true}, {"exits soon", 3, true}, {"survivor", -1, false}} {
		var sigkill bool
		probes := 0
		killFunc = func(pid int, sig syscall.Signal) error {
			if sig == syscall.SIGKILL {
				sigkill = true
			}
			return nil
		}
		survivorsFunc = func() bool {
			probes++
			return c.survives < 0 || probes <= c.survives
		}
		begin := time.Now()
		KillAllProcesses(testLogger())
		d := time.Since(begin)
		if c.fast && d >= 300*time.Millisecond {
			t.Errorf("%s: waited %v", c.name, d)
		}
		if !c.fast && d < 400*time.Millisecond {
			t.Errorf("%s: gave up after %v, before the grace", c.name, d)
		}
		if !sigkill {
			t.Errorf("%s: no SIGKILL", c.name)
		}
	}
}

func TestStatNeedsWait(t *testing.T) {
	line := func(comm, state string, flags uint) string {
		return fmt.Sprintf("42 (%s) %s 1 42 42 0 -1 %d 0 0 0", comm, state, flags)
	}
	for _, c := range []struct {
		name, stat string
		want       bool
	}{
		{"running", line("sshd", "S", 0x400100), true},
		{"name with space and paren", line("a) Z (b", "R", 0x400100), true},
		{"uninterruptible", line("sync", "D", 0x400100), true},
		{"kernel thread", line("kworker/0:1", "I", 0x208040), false},
		{"zombie", line("sh", "Z", 0x400100), false},
		{"unparsable", "garbage", true},
		{"short", "42 (sh) S 1", true},
	} {
		if got := statNeedsWait(c.stat); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// A /proc that does not show this process is not to be believed.
func TestUserProcessesLeftNeedsToSeeItself(t *testing.T) {
	orig := getpidFunc
	defer func() { getpidFunc = orig }()
	getpidFunc = func() int { return 1 << 30 }
	if !userProcessesLeft() {
		t.Error("did not see itself, yet reported nothing left")
	}
}

// TestRunShutdownHookBackgroundChild: a hook that leaves a child
// running holds the output pipe open after it exits. Waiting for EOF
// on it wedged shutdown for as long as the child lived — forever for
// a daemon — with no timer left at that stage.
func TestRunShutdownHookBackgroundChild(t *testing.T) {
	dir := t.TempDir()
	hookPath := filepath.Join(dir, "shutdown-hook")
	pidPath := filepath.Join(dir, "child.pid")
	script := "#!/bin/sh\necho cleaning up\nsleep 60 &\necho $! > " + pidPath + "\nexit 0\n"
	if err := os.WriteFile(hookPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidPath); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	origPaths := shutdownHookPaths
	shutdownHookPaths = []string{hookPath}
	defer func() { shutdownHookPaths = origPaths }()

	done := make(chan bool, 1)
	go func() { done <- runShutdownHook(service.ShutdownReboot, logging.New(logging.LevelDebug)) }()
	select {
	case ok := <-done:
		if !ok {
			t.Error("hook exited 0 but was reported failed")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("runShutdownHook still waiting on a pipe held by the hook's background child")
	}
}

// The service set writes utmp clears on a queue of its own. Execute must
// let them land before it marks the remaining sessions closed and writes
// the shutdown record; they used to land after it, or not at all.
func TestExecuteFlushesQueuedUtmpFirst(t *testing.T) {
	origFlush, origWtmp := flushUtmp, wtmpEnabled
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	SetUtmpFlusher(func(time.Duration) bool { note("flush"); return true })
	wtmpEnabled = true
	defer func() { flushUtmp, wtmpEnabled = origFlush, origWtmp }()

	runExecuteWithMocksHook(t, func() {
		logoutAllUsersFunc = func() int { note("logout"); return 0 }
	})
	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 || order[0] != "flush" || order[1] != "logout" {
		t.Fatalf("utmp order = %v, want the queued writes flushed before the logout", order)
	}
}

// A soft reboot execs the next generation: queued utmp clears must be
// written before that, or they are lost with this process image.
func TestSoftRebootFlushesQueuedUtmp(t *testing.T) {
	origSync, origExec, origFlush := syncFunc, execFunc, flushUtmp
	var flushed, flushedBeforeExec bool
	syncFunc = func() {}
	SetUtmpFlusher(func(time.Duration) bool { flushed = true; return true })
	execFunc = func(string, []string, []string) error { flushedBeforeExec = flushed; return nil }
	t.Cleanup(func() { syncFunc, execFunc, flushUtmp = origSync, origExec, origFlush })

	if err := SoftReboot(testLogger(), nil); err != nil {
		t.Fatalf("SoftReboot: %v", err)
	}
	if !flushedBeforeExec {
		t.Fatal("queued utmp writes were not flushed before the soft-reboot exec")
	}
}

// slinit takes an option with one dash or two, and its value after '='
// or as the next word. injectFlag dropped only the "--name=value"
// spelling, so an operator's `--run-mode remount` or `-run-mode=remount`
// stayed in argv after the injected --run-mode=keep and, coming later,
// won: the new generation unmounted /run, and the snapshot on it, before
// reading it - the operator intent the soft reboot exists to carry was
// lost.
func TestSoftRebootArgvOverridesEverySpelling(t *testing.T) {
	orig := statFunc
	statFunc = func(string) (os.FileInfo, error) { return fakeFileInfo{}, nil }
	defer func() { statFunc = orig }()

	for _, args := range [][]string{
		{"/sbin/slinit", "--run-mode", "remount"},
		{"/sbin/slinit", "-run-mode", "remount"},
		{"/sbin/slinit", "-run-mode=remount"},
		{"/sbin/slinit", "-restore-from-snapshot", "/old.json"},
		{"/sbin/slinit", "-restore-from-snapshot=/old.json"},
	} {
		got := softRebootArgv(args, "/run/slinit/x.json")
		snapPath, runMode := parseSoftRebootArgv(t, got)
		if snapPath != "/run/slinit/x.json" || runMode != "keep" {
			t.Errorf("args %q: restore-from-snapshot = %q, run-mode = %q; argv = %q",
				args[1:], snapPath, runMode, got)
		}
	}
}
