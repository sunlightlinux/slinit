package main

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// credsBus is a bus daemon that gives a caller's credentials: the pid it
// had when it connected and, from newer ones, a pidfd (-1 for none).
type credsBus struct {
	uid, pid uint32
	fd       int
}

func (b *credsBus) GetConnectionCredentials(string) (map[string]dbus.Variant, *dbus.Error) {
	c := map[string]dbus.Variant{"UnixUserID": dbus.MakeVariant(b.uid), "ProcessID": dbus.MakeVariant(b.pid)}
	if b.fd >= 0 {
		c["ProcessFD"] = dbus.MakeVariant(dbus.UnixFD(b.fd))
	}
	return c, nil
}

func (b *credsBus) GetConnectionUnixUser(string) (uint32, *dbus.Error) { return b.uid, nil }

func (b *credsBus) GetConnectionUnixProcessID(string) (uint32, *dbus.Error) { return b.pid, nil }

// onCredsBus connects m to b as main does.
func onCredsBus(t *testing.T, m *manager, b *credsBus) {
	t.Helper()
	server, client := dbustest.Pair(t, dbusservice.CloseReceivedFDs()...)
	if err := client.Export(b, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	m.conn = server
}

func testPidfd(t *testing.T, pid int) int {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// exitedPidfd is a pidfd of a process that has exited and been reaped.
func exitedPidfd(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start helper: %v", err)
	}
	fd := testPidfd(t, cmd.Process.Pid)
	in.Close()
	_ = cmd.Wait()
	return fd
}

// A bus daemon that gives a pidfd with the credentials names the
// controller by it. The answer was lost to the closing of received
// descriptors, and no controller was remembered over a restart.
func TestBusNameOwnerByProcessFD(t *testing.T) {
	me := pidfdID(uint32(os.Getpid()))
	if me == 0 {
		t.Skip("no pidfs on this kernel")
	}
	m := &manager{}
	// The pid is another process's by now.
	onCredsBus(t, m, &credsBus{uid: 1000, pid: uint32(os.Getppid()), fd: testPidfd(t, os.Getpid())})
	got, err := busNameOwner(m, ":1.5", busNameTimeout)
	if want := (nameOwner{1000, me}); err != nil || got != want {
		t.Errorf("owner %+v %v, want %+v", got, err, want)
	}
}

// callerWorld has the session c1 of uid 1000, on seat0, led by this test's
// process, and a bus on which every caller is b, which had that pid.
func callerWorld(t *testing.T, b *credsBus) *manager {
	t.Helper()
	idleWorld(t)
	b.uid, b.pid = 1000, uint32(os.Getpid())
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, UserName: "alice", Class: "user", SeatID: "seat0", VTNr: 2, LeaderPID: b.pid})
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	onCredsBus(t, m, b)
	return m
}

// callerAnswers is what the daemon makes of the caller ":1.5", for every
// question that goes by its process.
func callerAnswers(m *manager) map[string]bool {
	const who = dbus.Sender(":1.5")
	ans := map[string]bool{}
	_, err := m.GetSessionByPID(who, 0)
	ans["GetSessionByPID"] = err == nil
	_, err = m.GetUserByPID(who, 0)
	ans["GetUserByPID"] = err == nil
	_, ans["self"] = m.resolveAlias(who, "self")
	_, ans["auto"] = m.resolveAlias(who, "auto")
	_, ans["own session"] = callerOwnSession(m, who)
	rec, _ := m.callerLocalSession(who, 1000)
	ans["local session"] = rec != nil
	return ans
}

// A caller that has exited does not become the process that has its pid
// now: here the session's leader. Where the bus daemon gives no pidfd the
// number is all there is.
func TestCallerIsNotWhoHasItsPidNow(t *testing.T) {
	for name, c := range map[string]struct {
		fd   func(*testing.T) int
		want bool
	}{
		"exited":   {exitedPidfd, false},
		"alive":    {func(t *testing.T) int { return testPidfd(t, os.Getpid()) }, true},
		"no pidfd": {func(*testing.T) int { return -1 }, true},
	} {
		t.Run(name, func(t *testing.T) {
			m := callerWorld(t, &credsBus{fd: c.fd(t)})
			for what, got := range callerAnswers(m) {
				if got != c.want {
					t.Errorf("%s: found %v, want %v", what, got, c.want)
				}
			}
			derr := m.ReleaseSession(":1.5", "c1")
			if released := derr == nil; released != c.want {
				t.Errorf("ReleaseSession: %v; want it done: %v", derr, c.want)
			}
		})
	}
}

// dyingCaller is a process that exits and is reaped when its cgroup is
// read; what is read is then of the process that has the pid next, one in
// session c1.
func dyingCaller(t *testing.T) int {
	t.Helper()
	orig := readProcCgroup
	t.Cleanup(func() { readProcCgroup = orig })
	cmd := exec.Command("cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start helper: %v", err)
	}
	t.Cleanup(func() { in.Close(); _ = cmd.Wait() })
	fd := testPidfd(t, cmd.Process.Pid)
	readProcCgroup = func(pid uint32) ([]byte, error) {
		if pid != uint32(cmd.Process.Pid) {
			t.Errorf("read the cgroup of %d, not of the pidfd's process", pid)
		}
		in.Close()
		_ = cmd.Wait()
		return []byte("0::/c1\n"), nil
	}
	return fd
}

// Nor when it exits while /proc is read.
func TestCallerExitsWhileLookedAt(t *testing.T) {
	const who = dbus.Sender(":1.5")
	for name, found := range map[string]func(*manager) bool{
		"GetSessionByPID": func(m *manager) bool { _, err := m.GetSessionByPID(who, 0); return err == nil },
		"GetUserByPID":    func(m *manager) bool { _, err := m.GetUserByPID(who, 0); return err == nil },
		"self":            func(m *manager) bool { _, ok := m.resolveAlias(who, "self"); return ok },
		"auto":            func(m *manager) bool { _, ok := m.resolveAlias(who, "auto"); return ok },
		"local session":   func(m *manager) bool { rec, _ := m.callerLocalSession(who, 1000); return rec != nil },
	} {
		t.Run(name, func(t *testing.T) {
			if found(callerWorld(t, &credsBus{fd: dyingCaller(t)})) {
				t.Error("found by what was read of another process")
			}
		})
	}
}

// The leader of a session had the caller's pid before it, and the daemon
// has not yet heard that it exited: the caller leads nothing.
func TestCallerWithAnOldLeadersPid(t *testing.T) {
	me := pidfdID(uint32(os.Getpid()))
	if me == 0 {
		t.Skip("no pidfs on this kernel")
	}
	m := callerWorld(t, &credsBus{fd: testPidfd(t, os.Getpid())})
	for id, want := range map[uint64]bool{me: true, me + 1: false} {
		rec := readRec(t, "c1")
		rec.LeaderPIDFDID = id
		putSession(t, rec)
		if _, err := m.GetSessionByPID(":1.5", 0); (err == nil) != want {
			t.Errorf("leader's pidfd id %d, the caller's %d: %v", id, me, err)
		}
	}
}

// An inhibitor lock is its taker's: what holds it is recorded from the
// pidfd, and a taker that has exited gets none.
func TestInhibitTakerByProcessFD(t *testing.T) {
	const who = dbus.Sender(":1.5")
	m := callerWorld(t, &credsBus{fd: testPidfd(t, os.Getpid())})
	inhibit := func() *dbus.Error {
		fd, err := m.Inhibit(who, dbus.Message{}, "sleep", "test", "test", "delay")
		if err == nil {
			dbusservice.CloseUnsent(int(fd))
		}
		return err
	}
	if err := inhibit(); err != nil {
		t.Fatal(err)
	}
	for _, in := range m.inhibitors.list() {
		if in.PID != uint32(os.Getpid()) || in.PIDFDID != pidfdID(in.PID) {
			t.Errorf("lock of pid %d, pidfd id %d", in.PID, in.PIDFDID)
		}
	}
	m = callerWorld(t, &credsBus{fd: exitedPidfd(t)})
	if err := inhibit(); err == nil {
		t.Error("a caller that has exited took a lock")
	}
}

// A CreateSession for pid 0 is the caller's: one that has exited gets no
// session, and one that exits while it is made does not leave it to
// whatever has its pid next.
func TestCreateSessionCallerExits(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	onCredsBus(t, m, &credsBus{pid: uint32(os.Getpid()), fd: exitedPidfd(t)})
	if _, err := createFor(m, 0); err == nil || !strings.Contains(err.Error(), "caller's PID") {
		t.Errorf("a caller that has exited: %v", err)
	}
	leaderGoneMeanwhile(t, m, func(pid int) uint32 {
		onCredsBus(t, m, &credsBus{pid: uint32(pid), fd: testPidfd(t, pid)})
		return 0
	})
}

// leaderGoneMeanwhile makes a session for a leader that exits before it is
// looked at for the last time; ask is given its pid and returns the one to
// ask for.
func leaderGoneMeanwhile(t *testing.T, m *manager, ask func(pid int) uint32) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	leader := ask(cmd.Process.Pid)
	orig := leaderStillPinned
	t.Cleanup(func() { leaderStillPinned = orig })
	asked := false
	leaderStillPinned = func(fd int, pid uint32) bool {
		asked = true
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return orig(fd, pid)
	}
	_, err := createFor(m, leader)
	if derr, ok := err.(*dbus.Error); !asked || !ok || derr.Name != "org.freedesktop.DBus.Error.UnixProcessIdUnknown" {
		t.Errorf("a leader that exits meanwhile: %v (asked again: %v)", err, asked)
	}
	if recs := loadSessionRecords(); len(recs) != 0 {
		t.Errorf("sessions left: %v", recs)
	}
}

// The same for a leader given by its pid, and for a caller known by its
// pid alone.
func TestCreateSessionLeaderGoneMeanwhile(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	leaderGoneMeanwhile(t, m, func(pid int) uint32 { return uint32(pid) })
	leaderGoneMeanwhile(t, m, func(pid int) uint32 {
		onCredsBus(t, m, &credsBus{pid: uint32(pid), fd: -1})
		return 0
	})
}

// A record whose leader has exited is not of the process that has its pid
// now, whoever asks for a process's session by the number.
func TestOldLeadersPidLeadsNothing(t *testing.T) {
	pid := uint32(os.Getpid())
	me := pidfdID(pid)
	if me == 0 {
		t.Skip("no pidfs on this kernel")
	}
	idleWorld(t)
	m := &manager{}
	for id, want := range map[uint64]bool{0: true, me: true, me + 1: false} {
		rec := SessionRecord{ID: "c1", UserID: 1000, LeaderPID: pid, LeaderPIDFDID: id}
		putSession(t, rec)
		if _, err := m.GetSessionByPID("", pid); (err == nil) != want {
			t.Errorf("GetSessionByPID, recorded id %d of %d: %v", id, me, err)
		}
		if got := vlSessionOfPID(pid, []SessionRecord{rec}); (got != "") != want {
			t.Errorf("over Varlink, recorded id %d of %d: %q", id, me, got)
		}
		// Such a process may open a session of its own.
		if why := busyReason(pid, "", 0, "user", nil); (why != "") != want {
			t.Errorf("busy, recorded id %d of %d: %q", id, me, why)
		}
	}
}

// The holder of a lock exits while its session is looked up: what is found
// is of the process with its pid now, one in a session in the background.
func TestInhibitorHolderExitsWhileLookedAt(t *testing.T) {
	idleWorld(t)
	prev := currentVT.Load()
	currentVT.Store(1)
	t.Cleanup(func() { currentVT.Store(prev) })
	rec := SessionRecord{ID: "c1", UserID: 1000, Class: "user", SeatID: "seat0", VTNr: 2}
	putSession(t, rec)
	if sessionIsActive(rec) {
		t.Fatal("the session is not in the background")
	}
	pid, err := pidFromPidfd(dyingCaller(t))
	if err != nil {
		t.Fatal(err)
	}
	in := &inhibitor{PID: pid, PIDFDID: pidfdID(pid)}
	if in.PIDFDID == 0 {
		t.Skip("no pidfs on this kernel")
	}
	if !inhibitorHolderActive(in) {
		t.Error("the lock counts as held from another process's session")
	}
}

// KillSession("leader") does not signal a process of the session that has
// the pid of its leader, which has exited.
func TestKillLeaderIsNotWhoHasItsPidNow(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	done := startInSession(t, cmd)
	pid := uint32(cmd.Process.Pid)
	id := pidfdID(pid)
	if id == 0 {
		t.Skip("no pidfs on this kernel")
	}
	orig := readProcCgroup
	t.Cleanup(func() { readProcCgroup = orig })
	readProcCgroup = func(uint32) ([]byte, error) { return []byte("0::/c1\n"), nil }
	rec := SessionRecord{ID: "c1", LeaderPID: pid, LeaderPIDFDID: id + 1, Scope: "/sys/fs/cgroup/c1"}
	if err := killLeader(rec, int32(unix.SIGTERM)); !errors.Is(err, unix.ESRCH) {
		t.Errorf("another process with the leader's pid: %v, want ESRCH", err)
	}
	rec.LeaderPIDFDID = id
	if err := killLeader(rec, int32(unix.SIGKILL)); err != nil {
		t.Errorf("the leader: %v", err)
	}
	<-done
	// Only the second signal reached it.
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
		t.Errorf("ended by %v, want SIGKILL", cmd.ProcessState)
	}
}

// endedBy is the signal that ended cmd, which startInSession started.
func endedBy(t *testing.T, cmd *exec.Cmd, done chan struct{}) syscall.Signal {
	t.Helper()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("not signalled")
	}
	ws, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	return ws.Signal()
}

// A pid that was in the scope when it was listed and is another process's
// when the signals are sent: that one gets none. The last of many
// processes does, and no descriptor stays open.
func TestSignalProcsIsNotForWhoHasThePidNow(t *testing.T) {
	member, stranger := exec.Command("sleep", "60"), exec.Command("sleep", "60")
	memberDone, strangerDone := startInSession(t, member), startInSession(t, stranger)
	testPidfd(t, member.Process.Pid) // or skip
	pids := []int{stranger.Process.Pid}
	for len(pids) < 2*signalBatch {
		pids = append(pids, fakeBusPID) // nobody's
	}
	for range 5 { // as when it moves between cgroups meanwhile
		pids = append(pids, member.Process.Pid)
	}
	before := openFDCount(t)
	listed := 0
	signalProcs("/sys/fs/cgroup/c1", func(string) []int {
		if listed++; listed == 1 {
			return pids
		}
		return pids[1:]
	}, unix.SIGTERM)
	if !settle(func() bool { return openFDCount(t) <= before }) {
		t.Errorf("%d descriptors left open", openFDCount(t)-before)
	}
	if sig := endedBy(t, member, memberDone); sig != syscall.SIGTERM {
		t.Errorf("the scope's process ended by %v", sig)
	}
	_ = stranger.Process.Kill()
	if sig := endedBy(t, stranger, strangerDone); sig != syscall.SIGKILL {
		t.Errorf("a process outside the scope was sent %v", sig)
	}
}

// With no descriptor free the processes are signalled all the same.
func TestSignalProcsWithoutADescriptor(t *testing.T) {
	orig := openPidfd
	t.Cleanup(func() { openPidfd = orig })
	openPidfd = func(int) (int, error) { return -1, unix.EMFILE }
	cmd := exec.Command("sleep", "60")
	done := startInSession(t, cmd)
	signalProcs("/sys/fs/cgroup/c1", func(string) []int { return []int{cmd.Process.Pid} }, unix.SIGTERM)
	if sig := endedBy(t, cmd, done); sig != syscall.SIGTERM {
		t.Errorf("ended by %v", sig)
	}
}

// The descriptors of processes that are not in the scope any more are
// closed too. No child ends while they are counted.
func TestSignalProcsClosesWhatItDoesNotSignal(t *testing.T) {
	var pids []int
	for range 5 {
		cmd := exec.Command("sleep", "60")
		startInSession(t, cmd)
		pids = append(pids, cmd.Process.Pid)
	}
	testPidfd(t, pids[0]) // or skip
	before := openFDCount(t)
	listed := 0
	signalProcs("/sys/fs/cgroup/c1", func(string) []int {
		if listed++; listed == 1 {
			return pids
		}
		return nil
	}, unix.SIGTERM)
	if !settle(func() bool { return openFDCount(t) <= before }) {
		t.Errorf("%d descriptors left open", openFDCount(t)-before)
	}
}

// A pid of the scope that is by now a thread's of a process outside it, here
// this test's: kill(2) would signal the process.
func TestSignalProcsIsNotForAThreadsProcess(t *testing.T) {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, unix.SIGUSR1, unix.SIGUSR2)
	t.Cleanup(func() { signal.Stop(ch) })
	tids, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Skip(err)
	}
	var threads []int
	for _, e := range tids {
		if tid, _ := strconv.Atoi(e.Name()); tid != os.Getpid() {
			threads = append(threads, tid)
		}
	}
	if len(threads) == 0 {
		t.Skip("a process of one thread")
	}
	signalProcs("/sys/fs/cgroup/c1", func(string) []int { return threads }, unix.SIGUSR1)
	if err := unix.Kill(os.Getpid(), unix.SIGUSR2); err != nil {
		t.Fatal(err)
	}
	if got := <-ch; got != unix.SIGUSR2 {
		t.Errorf("the process of a thread was sent %v", got)
	}
	// Newer kernels say so with another error.
	orig := openPidfd
	t.Cleanup(func() { openPidfd = orig })
	openPidfd = func(int) (int, error) { return -1, unix.ENOENT }
	signalProcs("/sys/fs/cgroup/c1", func(string) []int { return threads }, unix.SIGUSR1)
	if err := unix.Kill(os.Getpid(), unix.SIGUSR2); err != nil {
		t.Fatal(err)
	}
	if got := <-ch; got != unix.SIGUSR2 {
		t.Errorf("on ENOENT, the process of a thread was sent %v", got)
	}
}

// A process of a pid namespace not seen from here is listed as 0, which is
// no process to signal. (The signal is 0 as well: it would reach the test's
// own process group.)
func TestSignalProcsSkipsPidZero(t *testing.T) {
	orig := openPidfd
	t.Cleanup(func() { openPidfd = orig })
	openPidfd = func(pid int) (int, error) {
		t.Errorf("pid %d was to be signalled", pid)
		return -1, unix.ESRCH
	}
	signalProcs("/sys/fs/cgroup/c1", func(string) []int { return []int{0, 0} }, 0)
}

// What the scope's processes start meanwhile is signalled too, each one
// once, and one that never stops starting others does not hold the daemon.
func TestSignalProcsReachesWhatIsForkedMeanwhile(t *testing.T) {
	parent, child := exec.Command("sleep", "60"), exec.Command("sleep", "60")
	parentDone, childDone := startInSession(t, parent), startInSession(t, child)
	listed := 0
	signalProcs("/sys/fs/cgroup/c1", func(string) []int {
		if listed++; listed == 1 {
			return []int{parent.Process.Pid}
		}
		return []int{parent.Process.Pid, child.Process.Pid}
	}, unix.SIGTERM)
	for _, sig := range []syscall.Signal{endedBy(t, parent, parentDone), endedBy(t, child, childDone)} {
		if sig != syscall.SIGTERM {
			t.Errorf("ended by %v", sig)
		}
	}

	orig := openPidfd
	t.Cleanup(func() { openPidfd = orig })
	asked := map[int]int{}
	openPidfd = func(pid int) (int, error) { asked[pid]++; return -1, unix.EMFILE }
	var pids []int
	signalProcs("/sys/fs/cgroup/c1", func(string) []int {
		if len(pids) > 1000 {
			t.Fatal("no end to it")
		}
		pids = append(pids, fakeBusPID+len(pids)) // nobody's
		return pids
	}, unix.SIGTERM)
	if len(asked) != signalRounds {
		t.Errorf("%d processes signalled, want one in each of %d rounds", len(asked), signalRounds)
	}
	for pid, n := range asked {
		if n != 1 {
			t.Errorf("pid %d was signalled %d times", pid, n)
		}
	}
}

// The holder of a lock exits before the lock is made: it is still the one
// recorded, not whoever has the pid by then.
func TestInhibitHolderExitsBeforeTheLock(t *testing.T) {
	fd := exitedPidfd(t)
	id := pidfdInode(fd)
	if id == 0 {
		t.Skip("no pidfs on this kernel")
	}
	r := newInhibitRegistry()
	end, in, err := r.addFor("sleep", "test", "test", "delay", 1000, callerProc{pid: uint32(os.Getpid()), fd: fd, held: true})
	if err != nil {
		t.Fatal(err)
	}
	defer end.Close()
	if in.PIDFDID != id {
		t.Errorf("recorded pidfd id %d, the holder's is %d", in.PIDFDID, id)
	}
}

// The leader exits while its terminal is looked up: what was read may be of
// the process with its pid now.
func TestTTYIdleLeaderExitsWhileRead(t *testing.T) {
	used, fake := leaderCttyWorld(t)
	cmd := exec.Command("sleep", "60")
	done := startInSession(t, cmd)
	pid := uint32(cmd.Process.Pid)
	id := pidfdID(pid)
	if id == 0 {
		t.Skip("no pidfs on this kernel")
	}
	if err := os.Rename(filepath.Join(procDir, strconv.Itoa(int(fake))), filepath.Join(procDir, strconv.Itoa(int(pid)))); err != nil {
		t.Fatal(err)
	}
	rec := SessionRecord{ID: "c1", UserID: 1000, Type: "tty", LeaderPID: pid, LeaderPIDFDID: id}
	if at, ok := leaderTTYAtime(rec); !ok || !at.Equal(used) {
		t.Fatalf("the leader's terminal: %v %v, want %v", at, ok, used)
	}
	stat := ttyLstat // leaderCttyWorld restores it
	ttyLstat = func(path string, st *unix.Stat_t) error {
		_ = cmd.Process.Kill()
		<-done
		return stat(path, st)
	}
	if at, ok := leaderTTYAtime(rec); ok {
		t.Errorf("read %v of a leader that has exited", at)
	}
}
