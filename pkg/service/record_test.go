package service

import (
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// testLogger is a minimal ServiceLogger for tests. The state machine
// calls it from more than one goroutine — a ready-notification watcher
// and the process monitor can both log an error for the same service —
// so the appends are locked; -race caught two of them colliding.
type testLogger struct {
	mu      sync.Mutex
	started []string
	stopped []string
	failed  []string
	errors  []string
}

func (l *testLogger) ServiceStarted(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.started = append(l.started, name)
}
func (l *testLogger) ServiceStopped(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = append(l.stopped, name)
}
func (l *testLogger) ServiceFailed(name string, _ bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed = append(l.failed, name)
}
func (l *testLogger) Error(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, format)
}
func (l *testLogger) Info(format string, args ...interface{}) {}

func newTestSet() (*ServiceSet, *testLogger) {
	logger := &testLogger{}
	set := NewServiceSet(logger)
	return set, logger
}

func TestInternalServiceStartStop(t *testing.T) {
	set, logger := newTestSet()

	svc := NewInternalService(set, "test-svc")
	set.AddService(svc)

	// Start the service
	set.StartService(svc)

	if svc.State() != StateStarted {
		t.Errorf("expected STARTED, got %v", svc.State())
	}
	if len(logger.started) != 1 || logger.started[0] != "test-svc" {
		t.Errorf("expected ServiceStarted to be called for 'test-svc'")
	}

	// Stop the service
	set.StopService(svc)

	if svc.State() != StateStopped {
		t.Errorf("expected STOPPED, got %v", svc.State())
	}
	if len(logger.stopped) != 1 || logger.stopped[0] != "test-svc" {
		t.Errorf("expected ServiceStopped to be called for 'test-svc'")
	}
}

func TestServiceWithDependency(t *testing.T) {
	set, _ := newTestSet()

	dep := NewInternalService(set, "dep-svc")
	set.AddService(dep)

	main := NewInternalService(set, "main-svc")
	set.AddService(main)

	// Add dependency: main depends on dep
	main.Record().AddDep(dep, DepRegular)

	// Start main service - should also start dependency
	set.StartService(main)

	if dep.State() != StateStarted {
		t.Errorf("dependency should be STARTED, got %v", dep.State())
	}
	if main.State() != StateStarted {
		t.Errorf("main service should be STARTED, got %v", main.State())
	}

	// Stop main - dependency should also stop (since nothing else requires it)
	set.StopService(main)

	if main.State() != StateStopped {
		t.Errorf("main service should be STOPPED, got %v", main.State())
	}
	if dep.State() != StateStopped {
		t.Errorf("dependency should be STOPPED, got %v", dep.State())
	}
}

func TestServiceChainDependencies(t *testing.T) {
	set, _ := newTestSet()

	svcA := NewInternalService(set, "svc-a")
	svcB := NewInternalService(set, "svc-b")
	svcC := NewInternalService(set, "svc-c")

	set.AddService(svcA)
	set.AddService(svcB)
	set.AddService(svcC)

	// C depends on B, B depends on A
	svcC.Record().AddDep(svcB, DepRegular)
	svcB.Record().AddDep(svcA, DepRegular)

	// Start C - should start entire chain
	set.StartService(svcC)

	if svcA.State() != StateStarted {
		t.Errorf("svc-a should be STARTED, got %v", svcA.State())
	}
	if svcB.State() != StateStarted {
		t.Errorf("svc-b should be STARTED, got %v", svcB.State())
	}
	if svcC.State() != StateStarted {
		t.Errorf("svc-c should be STARTED, got %v", svcC.State())
	}

	// Stop C - entire chain should stop
	set.StopService(svcC)

	if svcA.State() != StateStopped {
		t.Errorf("svc-a should be STOPPED, got %v", svcA.State())
	}
	if svcB.State() != StateStopped {
		t.Errorf("svc-b should be STOPPED, got %v", svcB.State())
	}
	if svcC.State() != StateStopped {
		t.Errorf("svc-c should be STOPPED, got %v", svcC.State())
	}
}

func TestServiceRequiredByMultiple(t *testing.T) {
	set, _ := newTestSet()

	dep := NewInternalService(set, "shared-dep")
	svcA := NewInternalService(set, "svc-a")
	svcB := NewInternalService(set, "svc-b")

	set.AddService(dep)
	set.AddService(svcA)
	set.AddService(svcB)

	// Both A and B depend on dep
	svcA.Record().AddDep(dep, DepRegular)
	svcB.Record().AddDep(dep, DepRegular)

	// Start both
	set.StartService(svcA)
	set.StartService(svcB)

	if dep.State() != StateStarted {
		t.Errorf("dep should be STARTED, got %v", dep.State())
	}

	// Stop A - dep should remain started because B still needs it
	set.StopService(svcA)

	if svcA.State() != StateStopped {
		t.Errorf("svc-a should be STOPPED, got %v", svcA.State())
	}
	if dep.State() != StateStarted {
		t.Errorf("dep should still be STARTED (needed by svc-b), got %v", dep.State())
	}

	// Stop B - now dep should also stop
	set.StopService(svcB)

	if dep.State() != StateStopped {
		t.Errorf("dep should be STOPPED, got %v", dep.State())
	}
}

func TestServicePinStart(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "pinned-svc")
	set.AddService(svc)

	// Start and pin
	set.StartService(svc)
	svc.PinStart()

	if svc.State() != StateStarted {
		t.Errorf("expected STARTED, got %v", svc.State())
	}

	// Try to stop - should remain started due to pin
	set.StopService(svc)

	if svc.State() != StateStarted {
		t.Errorf("pinned service should remain STARTED, got %v", svc.State())
	}

	// Unpin - should now stop after processing queues
	svc.Unpin()
	set.ProcessQueues()

	if svc.State() != StateStopped {
		t.Errorf("unpinned service should be STOPPED, got %v", svc.State())
	}
}

// TestPinStartServiceWrapperDrainsPropagation covers the wedged-STOPPING
// bug caught by Tier 3 FuzzStateMachine: PinStart adds propPinDpt to
// the queue but the caller must drain before any interleaved Stop on
// a dep observes IsStartPinned() correctly. Raw svc.Record().PinStart()
// leaves the dep chain in a half-propagated state; ServiceSet.
// PinStartService wraps PinStart + processQueuesLocked atomically.
func TestPinStartServiceWrapperDrainsPropagation(t *testing.T) {
	set, _ := newTestSet()

	svc0 := NewInternalService(set, "wedge-svc0")
	svc1 := NewInternalService(set, "wedge-svc1")
	svc2 := NewInternalService(set, "wedge-svc2")
	set.AddService(svc0)
	set.AddService(svc1)
	set.AddService(svc2)
	svc1.Record().AddDep(svc0, DepRegular)
	svc2.Record().AddDep(svc1, DepRegular)

	set.StartService(svc2)
	set.StartService(svc0)

	// Original fuzz sequence: PinStart via wrapper, then Stop the
	// deepest dep. Wrapper drains propPinDpt so Stop's IsStartPinned
	// check sees deptPinnedStarted=true on svc0.
	set.PinStartService(svc2)
	set.StopService(svc0)

	// Give any lingering settle a moment; wedge would show as STOPPING.
	set.ProcessQueues()

	if got := svc0.State(); got != StateStarted {
		t.Errorf("svc0: pinned via chain, expected STARTED, got %v", got)
	}
	if got := svc1.State(); got != StateStarted {
		t.Errorf("svc1: pinned via chain, expected STARTED, got %v", got)
	}
	if got := svc2.State(); got != StateStarted {
		t.Errorf("svc2: directly pinned, expected STARTED, got %v", got)
	}

	// After Unpin cascade, the deferred stop on svc0 (recorded via
	// desired=STOPPED at Stop time) fires and cascades up.
	set.UnpinService(svc2)
	set.ProcessQueues()

	if got := svc0.State(); got != StateStopped {
		t.Errorf("svc0: post-unpin, expected STOPPED, got %v", got)
	}
	if got := svc1.State(); got != StateStopped {
		t.Errorf("svc1: cascade post-unpin, expected STOPPED, got %v", got)
	}
	if got := svc2.State(); got != StateStopped {
		t.Errorf("svc2: cascade post-unpin, expected STOPPED, got %v", got)
	}
}

// TestRawPinStartLeavesRaceOpen documents the race: bypassing the
// wrapper triggers the wedge. This test intentionally reproduces the
// buggy sequence to lock in that ServiceSet.PinStartService — not raw
// svc.PinStart() — is the correct public API.
func TestRawPinStartLeavesRaceOpen(t *testing.T) {
	set, _ := newTestSet()

	svc0 := NewInternalService(set, "raw-svc0")
	svc1 := NewInternalService(set, "raw-svc1")
	svc2 := NewInternalService(set, "raw-svc2")
	set.AddService(svc0)
	set.AddService(svc1)
	set.AddService(svc2)
	svc1.Record().AddDep(svc0, DepRegular)
	svc2.Record().AddDep(svc1, DepRegular)

	set.StartService(svc2)
	set.StartService(svc0)
	svc2.Record().PinStart() // bypass wrapper — propagation NOT drained
	set.StopService(svc0)    // observes stale deptPinnedStarted=false

	set.ProcessQueues()

	// The wedge is the point — without the drain, svc0 ends up in
	// STOPPING because Stop's IsStartPinned check returned false
	// before the propPinDpt queue reached svc0. If someone accidentally
	// "fixes" PinStart to propagate synchronously, this test will
	// change shape — that's expected, update accordingly.
	if svc0.State() != StateStopping {
		t.Errorf("raw PinStart no longer wedges svc0 (state=%v) — "+
			"if PinStart was made synchronous, drop this test",
			svc0.State())
	}
}

func TestServicePinStop(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "pin-stopped-svc")
	set.AddService(svc)

	// Pin stopped
	svc.PinStop()

	// Try to start - should fail
	svc.Start()
	set.ProcessQueues()

	if svc.State() != StateStopped {
		t.Errorf("pin-stopped service should remain STOPPED, got %v", svc.State())
	}
}

func TestStopAllServices(t *testing.T) {
	set, _ := newTestSet()

	svcA := NewInternalService(set, "svc-a")
	svcB := NewInternalService(set, "svc-b")
	svcC := NewInternalService(set, "svc-c")

	set.AddService(svcA)
	set.AddService(svcB)
	set.AddService(svcC)

	set.StartService(svcA)
	set.StartService(svcB)
	set.StartService(svcC)

	// All should be started
	if set.CountActiveServices() != 3 {
		t.Errorf("expected 3 active services, got %d", set.CountActiveServices())
	}

	// Stop all
	set.StopAllServices(ShutdownHalt)

	if svcA.State() != StateStopped {
		t.Errorf("svc-a should be STOPPED, got %v", svcA.State())
	}
	if svcB.State() != StateStopped {
		t.Errorf("svc-b should be STOPPED, got %v", svcB.State())
	}
	if svcC.State() != StateStopped {
		t.Errorf("svc-c should be STOPPED, got %v", svcC.State())
	}
	if set.CountActiveServices() != 0 {
		t.Errorf("expected 0 active services, got %d", set.CountActiveServices())
	}
}

func TestServiceRestart(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "restart-svc")
	set.AddService(svc)

	set.StartService(svc)
	if svc.State() != StateStarted {
		t.Fatalf("expected STARTED, got %v", svc.State())
	}

	// Restart
	result := svc.Restart()
	set.ProcessQueues()

	if !result {
		t.Error("Restart() should return true for started service")
	}
	// After restart of an internal service, it should be started again
	if svc.State() != StateStarted {
		t.Errorf("expected STARTED after restart, got %v", svc.State())
	}
}

// testListener tracks service events.
type testListener struct {
	events []ServiceEvent
}

func (l *testListener) ServiceEvent(_ Service, event ServiceEvent) {
	l.events = append(l.events, event)
}

func TestServiceWakeWithActiveDependents(t *testing.T) {
	set, _ := newTestSet()

	// parent waits-for child (soft dep — parent stays active if child stops)
	parent := NewInternalService(set, "parent")
	child := NewInternalService(set, "child")
	set.AddService(parent)
	set.AddService(child)

	parent.Record().AddDep(child, DepWaitsFor)

	// Start parent → child starts too
	set.StartService(parent)

	if child.State() != StateStarted {
		t.Fatalf("child expected STARTED, got %v", child.State())
	}
	if parent.State() != StateStarted {
		t.Fatalf("parent expected STARTED, got %v", parent.State())
	}

	// Stop child — parent stays STARTED (soft dep)
	set.StopService(child)

	if child.State() != StateStopped {
		t.Fatalf("child expected STOPPED, got %v", child.State())
	}
	if parent.State() != StateStarted {
		t.Fatalf("parent should remain STARTED after soft dep stopped, got %v", parent.State())
	}

	// Now wake child — parent is still active, so wake should succeed
	ok := set.WakeService(child)

	if !ok {
		t.Fatal("WakeService should return true when active dependents exist")
	}
	if child.State() != StateStarted {
		t.Errorf("child expected STARTED after wake, got %v", child.State())
	}
	if child.Record().IsMarkedActive() {
		t.Error("child should NOT be marked active after wake")
	}
}

func TestServiceWakeNoDependents(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "lonely")
	set.AddService(svc)

	// No dependents at all — wake should fail
	ok := set.WakeService(svc)

	if ok {
		t.Fatal("WakeService should return false when no active dependents")
	}
	if svc.State() != StateStopped {
		t.Errorf("service should remain STOPPED, got %v", svc.State())
	}
}

func TestServiceListenerNotifications(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "listener-svc")
	set.AddService(svc)

	listener := &testListener{}
	svc.AddListener(listener)

	set.StartService(svc)

	if len(listener.events) != 1 || listener.events[0] != EventStarted {
		t.Errorf("expected [STARTED] event, got %v", listener.events)
	}

	set.StopService(svc)

	if len(listener.events) != 2 || listener.events[1] != EventStopped {
		t.Errorf("expected [STARTED, STOPPED] events, got %v", listener.events)
	}
}

func TestGlobalEnvPropagation(t *testing.T) {
	set, _ := newTestSet()
	set.SetGlobalEnv([]string{"GLOBAL_KEY=global_value", "SHARED=from_global"})

	svc := NewInternalService(set, "env-svc")
	set.AddService(svc)

	// Set per-service env
	svc.Record().SetEnvVar("LOCAL_KEY", "local_value")
	svc.Record().SetEnvVar("SHARED", "from_service")

	env := svc.Record().BuildFullEnv()

	hasGlobal := false
	hasLocal := false
	for _, e := range env {
		if e == "GLOBAL_KEY=global_value" {
			hasGlobal = true
		}
		if e == "LOCAL_KEY=local_value" {
			hasLocal = true
		}
	}

	if !hasGlobal {
		t.Error("expected GLOBAL_KEY in BuildFullEnv")
	}
	if !hasLocal {
		t.Error("expected LOCAL_KEY in BuildFullEnv")
	}
}

func TestGlobalEnvEmptyWhenUnset(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "no-env")
	set.AddService(svc)

	env := svc.Record().BuildFullEnv()
	if len(env) != 0 {
		t.Errorf("expected empty env, got %v", env)
	}
}

func TestDefaultCgroupPath(t *testing.T) {
	set, _ := newTestSet()
	set.SetDefaultCgroupPath("/sys/fs/cgroup/slinit")

	svc := NewInternalService(set, "cgroup-svc")
	set.AddService(svc)

	// No per-service cgroup — should use default
	params := &process.ExecParams{}
	svc.Record().ApplyProcessAttrs(params)

	if params.CgroupPath != "/sys/fs/cgroup/slinit" {
		t.Errorf("expected default cgroup path, got %q", params.CgroupPath)
	}

	// Set per-service cgroup — should override default
	svc.Record().SetCgroupPath("/sys/fs/cgroup/custom")
	params2 := &process.ExecParams{}
	svc.Record().ApplyProcessAttrs(params2)

	if params2.CgroupPath != "/sys/fs/cgroup/custom" {
		t.Errorf("expected per-service cgroup, got %q", params2.CgroupPath)
	}
}

func TestCloneflagsApplied(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "ns-svc")
	set.AddService(svc)

	flags := uintptr(syscall.CLONE_NEWPID | syscall.CLONE_NEWNS | syscall.CLONE_NEWNET)
	svc.Record().SetCloneflags(flags)

	params := &process.ExecParams{}
	svc.Record().ApplyProcessAttrs(params)

	if params.Cloneflags != flags {
		t.Errorf("expected Cloneflags = %x, got %x", flags, params.Cloneflags)
	}
}

func TestUidGidMappingsApplied(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "userns-svc")
	set.AddService(svc)

	uidMaps := []syscall.SysProcIDMap{
		{ContainerID: 0, HostID: 1000, Size: 65536},
	}
	gidMaps := []syscall.SysProcIDMap{
		{ContainerID: 0, HostID: 1000, Size: 1},
		{ContainerID: 1, HostID: 2000, Size: 100},
	}
	svc.Record().SetUidMappings(uidMaps)
	svc.Record().SetGidMappings(gidMaps)

	params := &process.ExecParams{}
	svc.Record().ApplyProcessAttrs(params)

	if len(params.UidMappings) != 1 {
		t.Fatalf("expected 1 uid mapping, got %d", len(params.UidMappings))
	}
	if params.UidMappings[0].HostID != 1000 || params.UidMappings[0].Size != 65536 {
		t.Errorf("uid mapping = %+v", params.UidMappings[0])
	}
	if len(params.GidMappings) != 2 {
		t.Fatalf("expected 2 gid mappings, got %d", len(params.GidMappings))
	}
	if params.GidMappings[1].HostID != 2000 {
		t.Errorf("second gid mapping = %+v", params.GidMappings[1])
	}
}

func TestCloneflagsZeroByDefault(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "no-ns-svc")
	set.AddService(svc)

	params := &process.ExecParams{}
	svc.Record().ApplyProcessAttrs(params)

	if params.Cloneflags != 0 {
		t.Errorf("expected Cloneflags = 0, got %x", params.Cloneflags)
	}
}

func TestQueryEnvVarsInjected(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "my-service")
	set.AddService(svc)
	svc.Record().SetServiceDir("/etc/slinit.d")

	params := &process.ExecParams{}
	svc.Record().ApplyProcessAttrs(params)

	hasName := false
	hasDir := false
	for _, e := range params.Env {
		if e == "SLINIT_SERVICENAME=my-service" {
			hasName = true
		}
		if e == "SLINIT_SERVICEDSCDIR=/etc/slinit.d" {
			hasDir = true
		}
	}

	if !hasName {
		t.Errorf("expected SLINIT_SERVICENAME in env, got %v", params.Env)
	}
	if !hasDir {
		t.Errorf("expected SLINIT_SERVICEDSCDIR in env, got %v", params.Env)
	}
}

func TestQueryEnvVarsNoDirWhenUnset(t *testing.T) {
	set, _ := newTestSet()

	svc := NewInternalService(set, "no-dir-svc")
	set.AddService(svc)
	// Don't set serviceDir

	params := &process.ExecParams{}
	svc.Record().ApplyProcessAttrs(params)

	if len(params.Env) == 0 {
		t.Error("no environment at all")
	}
	for _, e := range params.Env {
		if strings.HasPrefix(e, "SLINIT_SERVICEDSCDIR=") {
			t.Error("SLINIT_SERVICEDSCDIR should not be set when serviceDir is empty")
		}
	}
}

func TestBootReadyCallback(t *testing.T) {
	set, _ := newTestSet()
	set.SetBootServiceName("boot")

	called := make(chan struct{})
	set.OnBootReady = func() {
		close(called)
	}

	svc := NewInternalService(set, "boot")
	set.AddService(svc)
	set.StartService(svc)

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Error("OnBootReady callback should have been called")
	}
	if set.BootReadyTime().IsZero() {
		t.Error("bootReadyTime should be set")
	}
}

// The boot-ready callback runs the system-up hooks, ifup and rc.local,
// for minutes at worst. A `slinitctl start` from rc.local needs queueMu,
// so the callback must not run under it: it waited out the rc.local
// timeout, and a slow ifup froze every other service meanwhile.
func TestBootReadyCallbackRunsOffQueueMu(t *testing.T) {
	set, _ := newTestSet()
	boot := NewInternalService(set, "boot")
	other := NewInternalService(set, "other")
	set.AddService(boot)
	set.AddService(other)
	set.SetBootServiceName("boot")

	result := make(chan bool, 1)
	set.OnBootReady = func() {
		done := make(chan struct{})
		go func() { set.StartService(other); close(done) }()
		select {
		case <-done:
			result <- true
		case <-time.After(time.Second):
			result <- false
		}
	}
	set.StartService(boot)

	select {
	case ok := <-result:
		if !ok {
			t.Error("a StartService from the boot-ready callback blocked >1s: the callback runs under queueMu")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OnBootReady was not called")
	}
	if other.State() != StateStarted {
		t.Errorf("other: %v, want STARTED", other.State())
	}
}

// The starts-rwfs callback writes the utmp/wtmp boot record, which can
// wait up to 10 s for the utmp lock; it must not hold up the start.
func TestRWReadyCallbackRunsOffQueueMu(t *testing.T) {
	set, _ := newTestSet()
	rw := NewInternalService(set, "rw")
	rw.Flags.RWReady = true
	set.AddService(rw)

	release := make(chan struct{})
	ran := make(chan struct{})
	set.OnRWReady = func() {
		<-release
		close(ran)
	}
	started := make(chan struct{})
	go func() { set.StartService(rw); close(started) }()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Error("StartService blocked >1s on the starts-rwfs callback")
	}
	close(release)
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("OnRWReady was not called")
	}
	<-started
}

func TestReadyFDDefault(t *testing.T) {
	set, _ := newTestSet()
	if set.ReadyFD() != -1 {
		t.Errorf("expected default readyFD = -1, got %d", set.ReadyFD())
	}
}

// TestResetEnvDropsRuntimeMutations: per-service env reset must drop
// every entry populated via SetEnvVar so the next start falls back to
// env-file / global env defaults. Subsequent SetEnvVar must still work
// (no nil-map panic on the reused record).
func TestResetEnvDropsRuntimeMutations(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "reset-svc")
	set.AddService(svc)

	rec := svc.Record()
	rec.SetEnvVar("FOO", "1")
	rec.SetEnvVar("BAR", "2")
	if got := rec.GetAllEnv(); len(got) != 2 {
		t.Fatalf("setup: expected 2 vars, got %d (%v)", len(got), got)
	}

	rec.ResetEnv()

	if got := rec.GetAllEnv(); len(got) != 0 {
		t.Errorf("expected empty env after ResetEnv, got %v", got)
	}

	rec.SetEnvVar("AFTER", "ok")
	if got := rec.GetAllEnv(); got["AFTER"] != "ok" {
		t.Errorf("post-reset SetEnvVar lost: %v", got)
	}
}

func TestUmaskFlowsToExecParams(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "umask-svc")
	set.AddService(svc)
	rec := svc.Record()

	// Default: no umask configured → ExecParams.Umask stays nil so the
	// child inherits slinit's mask.
	var p process.ExecParams
	rec.ApplyProcessAttrs(&p)
	if p.Umask != nil {
		t.Errorf("expected nil Umask by default, got %#o", *p.Umask)
	}

	m := uint32(0o027)
	rec.SetUmask(&m)
	var p2 process.ExecParams
	rec.ApplyProcessAttrs(&p2)
	if p2.Umask == nil || *p2.Umask != 0o027 {
		t.Errorf("Umask did not propagate: got %v", p2.Umask)
	}
}

func TestStartOnPathSetterGetter(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "path-svc")
	set.AddService(svc)
	rec := svc.Record()

	// Default: nothing configured.
	if p, tr := rec.StartOnPath(); p != "" || tr != 0 {
		t.Errorf("default StartOnPath should be empty, got (%q, %d)", p, tr)
	}

	rec.SetStartOnPath("/var/lib/foo", 3)
	p, tr := rec.StartOnPath()
	if p != "/var/lib/foo" || tr != 3 {
		t.Errorf("StartOnPath mismatch: got (%q, %d), want (/var/lib/foo, 3)", p, tr)
	}

	// Clearing.
	rec.SetStartOnPath("", 0)
	if p, tr := rec.StartOnPath(); p != "" || tr != 0 {
		t.Errorf("after clear, got (%q, %d), want empty", p, tr)
	}

	// Several stanzas: StartOnPath is the first, StartOnPaths a copy.
	specs := []StartOnPathSpec{{"/a", 1}, {"/b", 2}}
	rec.SetStartOnPaths(specs)
	specs[0].Path = "/changed"
	got := rec.StartOnPaths()
	if len(got) != 2 || got[0] != (StartOnPathSpec{"/a", 1}) || got[1] != (StartOnPathSpec{"/b", 2}) {
		t.Errorf("StartOnPaths = %v", got)
	}
	got[1].Path = "/changed"
	if p, tr := rec.StartOnPath(); p != "/a" || tr != 1 || rec.StartOnPaths()[1].Path != "/b" {
		t.Errorf("the record shares its list with a caller")
	}
	rec.SetStartOnPaths(nil)
	if len(rec.StartOnPaths()) != 0 {
		t.Errorf("SetStartOnPaths(nil) did not clear")
	}
}

// The capability and namespace-restriction settings reach the child's
// ExecParams. Dropping one of these copies loses confinement silently:
// the runner never hears of it (a lost RestrictNamespacesAllow is
// stricter, but a lost BoundingCapsNone or BoundingCaps is not).
func TestApplyProcessAttrsCapsAndNamespaces(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "caps-svc")
	sr := svc.Record()
	sr.ambientCaps = []uintptr{12}
	sr.boundingCaps = []uintptr{10, 12}
	sr.hardening.RestrictNamespaces = true
	sr.hardening.RestrictNamespacesAllow = syscall.CLONE_NEWNET

	params := &process.ExecParams{}
	sr.ApplyProcessAttrs(params)
	if fmt.Sprint(params.AmbientCaps) != "[12]" || fmt.Sprint(params.BoundingCaps) != "[10 12]" {
		t.Errorf("AmbientCaps %v BoundingCaps %v; want [12] [10 12]", params.AmbientCaps, params.BoundingCaps)
	}
	if !params.RestrictNamespaces || params.RestrictNamespacesAllow != syscall.CLONE_NEWNET {
		t.Errorf("RestrictNamespaces %v allow %#x; want true %#x", params.RestrictNamespaces, params.RestrictNamespacesAllow, syscall.CLONE_NEWNET)
	}

	sr.boundingCaps = nil
	sr.boundingNone = true
	params = &process.ExecParams{}
	sr.ApplyProcessAttrs(params)
	if !params.BoundingCapsNone {
		t.Error("capability-bounding-set = none did not reach ExecParams.BoundingCapsNone")
	}
}
