package service

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// oomMonitor is slinit's oomd-lite: systemd-oomd's per-unit ManagedOOM*
// handling, done by PID 1 for the services that set managed-oom-* =
// kill. One goroutine for the whole set, not one per service, ticking
// every oomdInterval (oomd's own interval for memory pressure) while at
// least one monitored service is STARTED; it exits when the last one
// stops and is started again by the next.
//
// Each tick:
//
//   - memory pressure: for every service with managed-oom-memory-pressure
//     = kill, read "full avg10" of its cgroup's memory.pressure. Above the
//     limit, remember since when; back under it, forget. Above it for the
//     duration, kill the service's cgroup — at most one per tick, then
//     none for oomdPostActionDelay, as oomd waits for the lagging pressure
//     averages to come down before it judges again.
//   - swap, when no pressure kill happened: when memory and swap are both
//     more than ManagedOOMSwapUsedLimit used (/proc/meminfo), kill the
//     managed-oom-swap = kill service using the most swap
//     (memory.swap.current), above 5% of the swap there is, and avoid
//     only when no other qualifies. One per tick.
//
// omit services are never killed. What oomd does and this does not: it
// picks a descendant cgroup of the monitored one by reclaim rate, and
// checks for recent reclaim activity first; a slinit service is the
// cgroup it monitors, and is the one killed.
//
// Locking: mu guards entries and running and is a leaf — taken under
// queueMu (register from Started, unregister from the stop path, the
// kill's checks), never the other way round. The reads that measure
// (memory.pressure, memory.swap.current, /proc/meminfo) take no lock.
// The kill itself is done under queueMu, as the stop path's KillCgroup
// is: the write to cgroup.kill is one kernfs write, and holding the
// lock means the service cannot be started again between the check
// that it is still the instance measured and the kill. The fallback
// for kernels without cgroup.kill (< 5.14) signals the pids in rounds,
// each under queueMu, with the lock released between them.
type oomMonitor struct {
	mu      sync.Mutex
	entries map[*ServiceRecord]*oomEntry
	running bool

	// Tick goroutine only (or a test calling tick directly).
	lastPressureKill time.Time

	// Test hooks. manual keeps register from starting the goroutine, so
	// a test drives tick with its own clock; meminfo replaces
	// /proc/meminfo.
	manual  bool
	meminfo string
}

// oomEntry is one STARTED service the monitor watches: its settings and
// cgroup as they were when it started.
type oomEntry struct {
	rec    *ServiceRecord
	name   string
	cgPath string
	cfg    ManagedOOM

	// Tick goroutine only.
	hitStart  time.Time // when the pressure went above the limit; zero when below
	killed    bool      // killed once already; its restart registers anew
	readErrOK bool      // a read error has been logged
}

const (
	oomdInterval        = time.Second      // MEM_PRESSURE_INTERVAL_USEC
	oomdPostActionDelay = 15 * time.Second // POST_ACTION_DELAY_USEC
	// oomdSwapThresholdPercent: a swap candidate must use more than this
	// share of the swap there is (THRESHOLD_SWAP_USED_PERCENT).
	oomdSwapThresholdPercent = 5
	// The fallback kill: rounds of reading the subtree's pids and
	// SIGKILLing them, until the cgroup is empty.
	oomdKillRounds     = 10
	oomdKillRoundDelay = 20 * time.Millisecond
	// oomdMaxCgroups bounds the fallback's walk of a subtree.
	oomdMaxCgroups = 4096
)

// registerManagedOOM puts a STARTED service under the monitor. Called
// from Started with queueMu held. A service whose cgroup is not its own
// is refused: the loader rejects such a configuration, so this only
// catches a cgroup another service has come to share since.
func (sr *ServiceRecord) registerManagedOOM() {
	if !sr.managedOOM.Monitored() {
		return
	}
	if !sr.exclusiveCgroup() {
		sr.services.logger.Error("Service '%s': managed-oom not monitored: its cgroup %q is not its own",
			sr.serviceName, sr.EffectiveCgroupPath())
		return
	}
	sr.services.managedOOM.register(sr.services, &oomEntry{
		rec:    sr,
		name:   sr.serviceName,
		cgPath: sr.OwnCgroupPath(),
		cfg:    sr.managedOOM,
	})
}

// unregisterManagedOOM takes the service off the monitor; idempotent.
func (sr *ServiceRecord) unregisterManagedOOM() {
	sr.services.managedOOM.unregister(sr)
}

func (m *oomMonitor) register(set *ServiceSet, e *oomEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil {
		m.entries = make(map[*ServiceRecord]*oomEntry)
	}
	m.entries[e.rec] = e
	if !m.running && !m.manual {
		m.running = true
		crashguard.Go1("service.register/loop", m.loop, set)
	}
}

func (m *oomMonitor) unregister(sr *ServiceRecord) {
	m.mu.Lock()
	delete(m.entries, sr)
	m.mu.Unlock()
}

// current reports e as the entry registered for its service: the
// instance that was measured is still the one running.
func (m *oomMonitor) current(e *oomEntry) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[e.rec] == e
}

func (m *oomMonitor) snapshot() []*oomEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*oomEntry, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, e)
	}
	// Map order is random; a stable order makes "one kill per tick"
	// pick the same service each time for the same readings.
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (m *oomMonitor) loop(set *ServiceSet) {
	defer func() {
		// PID 1: a bug here must not take the system down. The monitor
		// stops; the next service to start under it starts it again.
		if r := recover(); r != nil {
			m.mu.Lock()
			m.running = false
			m.mu.Unlock()
			set.logger.Error("managed-oom monitor stopped after an internal error: %v", r)
		}
	}()
	t := time.NewTicker(oomdInterval)
	defer t.Stop()
	for now := range t.C {
		m.mu.Lock()
		if len(m.entries) == 0 {
			m.running = false
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		m.tick(set, now)
	}
}

// tick is one round of measuring and, at most, one kill.
func (m *oomMonitor) tick(set *ServiceSet, now time.Time) {
	entries := m.snapshot()
	if len(entries) == 0 {
		return
	}
	inDelay := !m.lastPressureKill.IsZero() && now.Sub(m.lastPressureKill) < oomdPostActionDelay
	for _, e := range entries {
		if e.cfg.MemoryPressure != ManagedOOMKill || e.killed {
			continue
		}
		p, err := readFullAvg10(e.cgPath + "/memory.pressure")
		if err != nil {
			e.hitStart = time.Time{}
			if !e.readErrOK {
				e.readErrOK = true
				set.logger.Error("Service '%s': managed-oom-memory-pressure: %v", e.name, err)
			}
			continue
		}
		limit := e.cfg.EffectiveLimit()
		if p <= limit {
			e.hitStart = time.Time{}
			continue
		}
		if e.hitStart.IsZero() {
			e.hitStart = now
		}
		dur := e.cfg.EffectiveDuration()
		if now.Sub(e.hitStart) < dur || inDelay || e.cfg.Preference == ManagedOOMPreferenceOmit {
			continue
		}
		why := fmt.Sprintf("memory pressure %s > %s for more than %s", FormatPermyriad(p),
			FormatPermyriad(limit), dur)
		if m.kill(set, e, now, why) {
			m.lastPressureKill = now
			return
		}
	}
	m.swapTick(set, entries, now)
}

// swapTick kills the swap candidate using the most swap, when memory and
// swap are both more than ManagedOOMSwapUsedLimit used.
func (m *oomMonitor) swapTick(set *ServiceSet, entries []*oomEntry, now time.Time) {
	var cands []*oomEntry
	for _, e := range entries {
		if e.cfg.Swap == ManagedOOMKill && !e.killed && e.cfg.Preference != ManagedOOMPreferenceOmit {
			cands = append(cands, e)
		}
	}
	if len(cands) == 0 {
		return
	}
	path := m.meminfo
	if path == "" {
		path = "/proc/meminfo"
	}
	mi, err := readMeminfo(path)
	if err != nil || !mi.overSwapLimit(ManagedOOMSwapUsedLimit) {
		return
	}
	threshold := mi.swapThresholdBytes()
	type cand struct {
		e    *oomEntry
		swap uint64
	}
	var list []cand
	for _, e := range cands {
		v, err := readUintFile(e.cgPath + "/memory.swap.current")
		if err != nil || v <= threshold {
			continue
		}
		list = append(list, cand{e, v})
	}
	// none before avoid, then the most swap first (oomd's
	// compare_swap_usage); the name breaks a tie.
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.e.cfg.Preference != b.e.cfg.Preference {
			return a.e.cfg.Preference < b.e.cfg.Preference
		}
		if a.swap != b.swap {
			return a.swap > b.swap
		}
		return a.e.name < b.e.name
	})
	for _, c := range list {
		why := fmt.Sprintf("memory used %s and swap used %s, both above %s; the service used %d KiB of swap, the most",
			FormatPermyriad(mi.memUsedPermyriad()), FormatPermyriad(mi.swapUsedPermyriad()),
			FormatPermyriad(ManagedOOMSwapUsedLimit), c.swap/1024)
		if m.kill(set, c.e, now, why) {
			return
		}
	}
}

// kill SIGKILLs every process in e's cgroup, if e is still the running
// instance, and records why on the service. The service's process
// exits are what stop it; its restart policy then applies.
func (m *oomMonitor) kill(set *ServiceSet, e *oomEntry, now time.Time, why string) bool {
	// Each locked section is a function with a deferred unlock: loop's
	// recover keeps a panic in here from taking PID 1 down, which would
	// be no help with queueMu left locked and every start and stop
	// waiting on it for good.
	sr := e.rec
	var err error
	if !func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		if !m.current(e) || sr.state.Load() != StateStarted {
			return false
		}
		e.killed = true
		// systemd's SERVICE_FAILURE_OOM_KILL: the run failed, whatever
		// the kill leaves as its exit status.
		sr.markFailedBySlinitAs("oom-kill")
		sr.managedOOMKills++
		sr.managedOOMLast = now
		sr.managedOOMLastDetail = why
		logWarn(set.logger, "Service '%s': killed by the managed-oom monitor: %s", e.name, why)
		err = writeCgroupKill(e.cgPath)
		return true
	}() {
		return false
	}
	if err == nil {
		return true
	}
	set.logger.Info("Service '%s': cgroup.kill: %v; signalling the cgroup's processes instead", e.name, err)
	for i := 0; i < oomdKillRounds; i++ {
		var n int
		var kerr error
		newInstance := func() bool {
			set.queueMu.Lock()
			defer set.queueMu.Unlock()
			// Stop at a new instance: one being started, or started and
			// registered anew. STOPPING and STOPPED are still this one's
			// leftovers.
			st := sr.state.Load()
			if st == StateStarting || (st == StateStarted && !m.current(e)) {
				return true
			}
			kerr = process.WithDescriptorReserve(func() (err error) {
				n, err = sigkillCgroupProcs(e.cgPath)
				return err
			})
			return false
		}()
		if newInstance {
			break
		}
		if kerr != nil {
			set.logger.Error("Service '%s': managed-oom kill: %v", e.name, kerr)
		}
		if n == 0 {
			break
		}
		time.Sleep(oomdKillRoundDelay)
	}
	return true
}

func logWarn(l ServiceLogger, format string, args ...interface{}) {
	if w, ok := l.(interface{ Warn(string, ...interface{}) }); ok {
		w.Warn(format, args...)
		return
	}
	l.Error(format, args...)
}

// cgroupHoldsSelf is a variable for the tests.
var cgroupHoldsSelf = process.CgroupMayHoldSelf

// writeCgroupKill writes "1" to <cgroup>/cgroup.kill (Linux >= 5.14),
// which SIGKILLs the whole subtree. The file is not created: one that
// does not exist means a kernel without it. Not for a cgroup slinit is in.
func writeCgroupKill(cgPath string) error {
	if cgroupHoldsSelf(cgPath) {
		return errors.New("slinit is in this cgroup, or cannot tell")
	}
	return process.WithDescriptorReserve(func() error {
		f, err := os.OpenFile(cgPath+"/cgroup.kill", os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, werr := f.Write([]byte("1"))
		return errors.Join(werr, f.Close())
	})
}

// readOomdProcs is a variable for the tests, which have no threaded cgroup.
var readOomdProcs = os.ReadFile

// sigkillCgroupProcs SIGKILLs every pid listed in a cgroup.procs of the
// subtree at root and reports how many it found. Never pid 1 or slinit
// itself, which a cgroup of the service's own cannot hold anyway.
func sigkillCgroupProcs(root string) (int, error) {
	self := os.Getpid()
	n, dirs := 0, 0
	var lastErr error
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			lastErr = err
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if dirs++; dirs > oomdMaxCgroups {
			return filepath.SkipAll
		}
		data, rerr := readOomdProcs(filepath.Join(p, "cgroup.procs"))
		if rerr != nil {
			// A threaded cgroup's processes are in the list of the one
			// above it that is not threaded; its own cannot be read. Of
			// root nothing above is read here.
			if !errors.Is(rerr, fs.ErrNotExist) && (p == root || !errors.Is(rerr, syscall.EOPNOTSUPP)) {
				lastErr = rerr
			}
			return nil
		}
		for _, line := range strings.Split(string(data), "\n") {
			pid, perr := strconv.Atoi(strings.TrimSpace(line))
			if perr != nil || pid <= 1 || pid == self {
				continue
			}
			n++
			if kerr := syscall.Kill(pid, syscall.SIGKILL); kerr != nil && kerr != syscall.ESRCH {
				lastErr = kerr
			}
		}
		return nil
	})
	if err != nil && lastErr == nil {
		lastErr = err
	}
	return n, lastErr
}

// readFullAvg10 reads "full avg10=" of a PSI file, in hundredths of a
// percent. The kernel prints it with two decimals.
func readFullAvg10(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "full" {
			continue
		}
		for _, f := range fields[1:] {
			v, ok := strings.CutPrefix(f, "avg10=")
			if !ok {
				continue
			}
			p, perr := ParsePercentPermyriad(v + "%")
			if perr != nil {
				return 0, fmt.Errorf("%s: malformed avg10 %q", path, v)
			}
			return p, nil
		}
	}
	return 0, fmt.Errorf("%s: no full avg10", path)
}

// readUintFile reads a cgroup file holding one number (memory.swap.current).
func readUintFile(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
}

// meminfo is what the swap kill reads of /proc/meminfo, in KiB. Each
// value is bounded (maxMeminfoKiB) so that value*10000 cannot overflow.
type meminfo struct {
	memTotal, memAvailable, swapTotal, swapFree uint64
}

const maxMeminfoKiB = 1 << 48 // 256 PiB

// overSwapLimit is oomd's condition: available memory and free swap both
// below (100% - limit) of their totals. With no swap it never holds.
func (mi meminfo) overSwapLimit(limit int) bool {
	free := uint64(10000 - limit)
	return mi.memAvailable*10000 < mi.memTotal*free && mi.swapFree*10000 < mi.swapTotal*free
}

// swapThresholdBytes is the swap a candidate must use more than.
func (mi meminfo) swapThresholdBytes() uint64 {
	return mi.swapTotal * 1024 * oomdSwapThresholdPercent / 100
}

func usedPermyriad(total, free uint64) int {
	if total == 0 || free >= total {
		return 0
	}
	return int((total - free) * 10000 / total)
}

func (mi meminfo) memUsedPermyriad() int  { return usedPermyriad(mi.memTotal, mi.memAvailable) }
func (mi meminfo) swapUsedPermyriad() int { return usedPermyriad(mi.swapTotal, mi.swapFree) }

func readMeminfo(path string) (meminfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return meminfo{}, err
	}
	defer f.Close()
	var mi meminfo
	var seen int
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		var dst *uint64
		switch fields[0] {
		case "MemTotal:":
			dst = &mi.memTotal
		case "MemAvailable:":
			dst = &mi.memAvailable
		case "SwapTotal:":
			dst = &mi.swapTotal
		case "SwapFree:":
			dst = &mi.swapFree
		default:
			continue
		}
		v, perr := strconv.ParseUint(fields[1], 10, 64)
		if perr != nil || v > maxMeminfoKiB {
			return meminfo{}, fmt.Errorf("%s: malformed %s", path, fields[0])
		}
		*dst = v
		seen++
	}
	if err := sc.Err(); err != nil {
		return meminfo{}, err
	}
	if seen < 4 {
		return meminfo{}, fmt.Errorf("%s: MemTotal, MemAvailable, SwapTotal or SwapFree missing", path)
	}
	if mi.memAvailable > mi.memTotal || mi.swapFree > mi.swapTotal {
		return meminfo{}, fmt.Errorf("%s: free above total", path)
	}
	return mi, nil
}
