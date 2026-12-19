package service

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

func TestParsePercentPermyriad(t *testing.T) {
	for in, want := range map[string]int{
		"0%": 0, "60%": 6000, "12.5%": 1250, "33.33%": 3333, "100%": 10000, "100.00%": 10000,
		" 7% ": 700, "0.01%": 1, "05%": 500,
	} {
		if got, err := ParsePercentPermyriad(in); err != nil || got != want {
			t.Errorf("ParsePercentPermyriad(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "%", "60", "60 %", "-1%", "100.01%", "101%", "1000%", "12.345%",
		"12.%", ".5%", "1e2%", "50‰", "0x10%", "+5%", "5%%", "1.2.3%"} {
		if got, err := ParsePercentPermyriad(in); err == nil {
			t.Errorf("ParsePercentPermyriad(%q) = %d, want an error", in, got)
		}
	}
	for p, want := range map[int]string{0: "0.00%", 6000: "60.00%", 1250: "12.50%", 1: "0.01%", 10000: "100.00%"} {
		if got := FormatPermyriad(p); got != want {
			t.Errorf("FormatPermyriad(%d) = %q, want %q", p, got, want)
		}
	}
}

func TestParseManagedOOMValues(t *testing.T) {
	for in, want := range map[string]time.Duration{"1s": time.Second, "30s": 30 * time.Second, "1m30s": 90 * time.Second, "1500ms": 1500 * time.Millisecond} {
		if got, err := ParseManagedOOMDuration(in); err != nil || got != want {
			t.Errorf("ParseManagedOOMDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "30", "0", "999ms", "-5s", "1min", "infinity"} {
		if got, err := ParseManagedOOMDuration(in); err == nil {
			t.Errorf("ParseManagedOOMDuration(%q) = %v, want an error", in, got)
		}
	}
	for in, want := range map[string]ManagedOOMMode{"auto": ManagedOOMAuto, "kill": ManagedOOMKill} {
		if got, err := ParseManagedOOMMode(in); err != nil || got != want || got.String() != in {
			t.Errorf("ParseManagedOOMMode(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "yes", "Kill", "stop"} {
		if _, err := ParseManagedOOMMode(in); err == nil {
			t.Errorf("ParseManagedOOMMode(%q) accepted", in)
		}
	}
	for in, want := range map[string]ManagedOOMPreference{"none": ManagedOOMPreferenceNone,
		"avoid": ManagedOOMPreferenceAvoid, "omit": ManagedOOMPreferenceOmit} {
		if got, err := ParseManagedOOMPreference(in); err != nil || got != want || got.String() != in {
			t.Errorf("ParseManagedOOMPreference(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "auto", "Avoid", "never"} {
		if _, err := ParseManagedOOMPreference(in); err == nil {
			t.Errorf("ParseManagedOOMPreference(%q) accepted", in)
		}
	}
	var zero ManagedOOM
	if zero.Monitored() || zero.EffectiveLimit() != 6000 || zero.EffectiveDuration() != 30*time.Second {
		t.Errorf("zero ManagedOOM: monitored=%v limit=%d duration=%v", zero.Monitored(), zero.EffectiveLimit(), zero.EffectiveDuration())
	}
}

func TestReadFullAvg10(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "memory.pressure")
	for body, want := range map[string]int{
		"some avg10=90.00 avg60=1.00 avg300=0.00 total=5\nfull avg10=72.31 avg60=0.50 avg300=0.00 total=3\n": 7231,
		"some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n":   0,
		"full avg10=100.00 avg60=0.00 avg300=0.00 total=9\n":                                                 10000,
	} {
		os.WriteFile(p, []byte(body), 0o644)
		if got, err := readFullAvg10(p); err != nil || got != want {
			t.Errorf("%q: %d, %v; want %d", body, got, err, want)
		}
	}
	for _, body := range []string{"", "some avg10=90.00 avg60=0.00 avg300=0.00 total=0\n", "full avg10=x avg60=0.00\n", "full avg60=1.00\n"} {
		os.WriteFile(p, []byte(body), 0o644)
		if got, err := readFullAvg10(p); err == nil {
			t.Errorf("%q: %d, want an error", body, got)
		}
	}
	if _, err := readFullAvg10(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file read as no pressure")
	}
}

func TestReadMeminfo(t *testing.T) {
	p := filepath.Join(t.TempDir(), "meminfo")
	writeMeminfo(t, p, 1000, 50, 2000, 100)
	mi, err := readMeminfo(p)
	if err != nil {
		t.Fatal(err)
	}
	if mi != (meminfo{1000, 50, 2000, 100}) {
		t.Errorf("read %+v", mi)
	}
	if !mi.overSwapLimit(9000) || mi.memUsedPermyriad() != 9500 || mi.swapUsedPermyriad() != 9500 {
		t.Errorf("95%% used: over=%v mem=%d swap=%d", mi.overSwapLimit(9000), mi.memUsedPermyriad(), mi.swapUsedPermyriad())
	}
	// Either one below the limit, exactly at it, or no swap at all: no action.
	for _, c := range []meminfo{{1000, 200, 2000, 100}, {1000, 50, 2000, 400}, {1000, 100, 2000, 200}, {1000, 0, 0, 0}} {
		if c.overSwapLimit(9000) {
			t.Errorf("%+v over the limit", c)
		}
	}
	for _, body := range []string{"MemTotal: 10 kB\n", "MemTotal: 10 kB\nMemAvailable: 20 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n",
		"MemTotal: x kB\nMemAvailable: 1 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n",
		"MemTotal: 999999999999999999 kB\nMemAvailable: 1 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n"} {
		os.WriteFile(p, []byte(body), 0o644)
		if _, err := readMeminfo(p); err == nil {
			t.Errorf("%q accepted", body)
		}
	}
}

func writeMeminfo(t *testing.T, path string, memTotal, memAvail, swapTotal, swapFree uint64) {
	t.Helper()
	body := "MemTotal:       " + strconv.FormatUint(memTotal, 10) + " kB\n" +
		"MemFree:        1 kB\n" +
		"MemAvailable:   " + strconv.FormatUint(memAvail, 10) + " kB\n" +
		"SwapTotal:      " + strconv.FormatUint(swapTotal, 10) + " kB\n" +
		"SwapFree:       " + strconv.FormatUint(swapFree, 10) + " kB\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writePressure(t *testing.T, cg string, fullAvg10 string) {
	t.Helper()
	body := "some avg10=" + fullAvg10 + " avg60=0.00 avg300=0.00 total=1\n" +
		"full avg10=" + fullAvg10 + " avg60=0.00 avg300=0.00 total=1\n"
	if err := os.WriteFile(filepath.Join(cg, "memory.pressure"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// oomdService starts an internal service in a fake cgroup (a temp dir
// with an empty cgroup.kill) under a monitor driven by hand.
func oomdService(t *testing.T, set *ServiceSet, name string, m ManagedOOM) (Service, string) {
	t.Helper()
	cg := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "cgroup.kill"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	writePressure(t, cg, "0.00")
	svc := NewInternalService(set, name)
	set.AddService(svc)
	svc.Record().SetCgroupPath(cg)
	svc.Record().SetManagedOOM(m)
	set.managedOOM.manual = true
	set.StartService(svc)
	if svc.State() != StateStarted {
		t.Fatalf("%s: state %v", name, svc.State())
	}
	return svc, cg
}

func killed(t *testing.T, cg string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(cg, "cgroup.kill"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b) == "1"
}

func TestManagedOOMPressure(t *testing.T) {
	set, _ := newTestSet()
	svc, cg := oomdService(t, set, "hog", ManagedOOM{MemoryPressure: ManagedOOMKill,
		MemoryPressureLimit: 5000, MemoryPressureDuration: 10 * time.Second})
	m := &set.managedOOM
	t0 := time.Unix(1_000_000, 0)

	// At the limit is not above it.
	writePressure(t, cg, "50.00")
	for i := 0; i < 30; i++ {
		m.tick(set, t0.Add(time.Duration(i)*time.Second))
	}
	if killed(t, cg) {
		t.Fatal("killed at the limit")
	}

	// Above it, but back under before the duration: the clock restarts.
	writePressure(t, cg, "50.01")
	m.tick(set, t0.Add(100*time.Second))
	m.tick(set, t0.Add(109*time.Second))
	writePressure(t, cg, "10.00")
	m.tick(set, t0.Add(110*time.Second))
	writePressure(t, cg, "80.00")
	m.tick(set, t0.Add(111*time.Second))
	m.tick(set, t0.Add(120*time.Second))
	if killed(t, cg) {
		t.Fatal("killed before the pressure held for the duration")
	}
	if n, _, _ := svc.Record().ManagedOOMKills(); n != 0 {
		t.Fatalf("kills = %d", n)
	}

	// For the full duration: killed, and recorded.
	m.tick(set, t0.Add(121*time.Second))
	if !killed(t, cg) {
		t.Fatal("not killed after the pressure held above the limit for the duration")
	}
	n, when, why := svc.Record().ManagedOOMKills()
	if n != 1 || !when.Equal(t0.Add(121*time.Second)) || !strings.Contains(why, "memory pressure 80.00% > 50.00% for more than 10s") {
		t.Errorf("recorded %d, %v, %q", n, when, why)
	}
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{
		"ManagedOOMMemoryPressure":             "kill",
		"ManagedOOMMemoryPressureLimit":        "50.00%",
		"ManagedOOMMemoryPressureDurationUSec": "10000000",
		"ManagedOOMSwap":                       "auto",
		"ManagedOOMPreference":                 "none",
		"ManagedOOMKills":                      "1",
		"ManagedOOMLastKillReason":             why,
	})

	// Killed once per instance: the same one is not killed again.
	os.WriteFile(filepath.Join(cg, "cgroup.kill"), nil, 0o644)
	m.tick(set, t0.Add(200*time.Second))
	if killed(t, cg) {
		t.Error("the same instance killed twice")
	}

	// Stopped: off the monitor.
	set.StopService(svc)
	if len(m.snapshot()) != 0 {
		t.Error("a stopped service is still monitored")
	}
}

// Not monitored, not killed: auto, omit, a service stopped, and one
// whose cgroup is not its own.
func TestManagedOOMPressureNoKill(t *testing.T) {
	set, _ := newTestSet()
	t0 := time.Unix(1_000_000, 0)
	_, cgAuto := oomdService(t, set, "auto", ManagedOOM{MemoryPressureLimit: 100})
	_, cgOmit := oomdService(t, set, "omit", ManagedOOM{MemoryPressure: ManagedOOMKill, MemoryPressureLimit: 100,
		MemoryPressureDuration: time.Second, Preference: ManagedOOMPreferenceOmit})
	stopped, cgStopped := oomdService(t, set, "stopped", ManagedOOM{MemoryPressure: ManagedOOMKill,
		MemoryPressureLimit: 100, MemoryPressureDuration: time.Second})
	set.StopService(stopped)

	// The daemon's shared default cgroup is not the service's own.
	shared := t.TempDir()
	os.WriteFile(filepath.Join(shared, "cgroup.kill"), nil, 0o644)
	writePressure(t, shared, "99.00")
	set.SetDefaultCgroupPath(shared)
	sh := NewInternalService(set, "shared")
	set.AddService(sh)
	sh.Record().SetCgroupPath(shared)
	sh.Record().SetManagedOOM(ManagedOOM{MemoryPressure: ManagedOOMKill, MemoryPressureDuration: time.Second})
	set.StartService(sh)

	for _, cg := range []string{cgAuto, cgOmit, cgStopped} {
		writePressure(t, cg, "99.00")
	}
	for i := 0; i < 5; i++ {
		set.managedOOM.tick(set, t0.Add(time.Duration(i)*time.Second))
	}
	for name, cg := range map[string]string{"auto": cgAuto, "omit": cgOmit, "stopped": cgStopped, "shared": shared} {
		if killed(t, cg) {
			t.Errorf("%s killed", name)
		}
	}
	if got := len(set.managedOOM.snapshot()); got != 1 {
		t.Errorf("%d services monitored, want 1 (omit)", got)
	}
}

// After a pressure kill, oomd waits 15s before judging pressure again.
func TestManagedOOMPostActionDelay(t *testing.T) {
	set, _ := newTestSet()
	cfg := ManagedOOM{MemoryPressure: ManagedOOMKill, MemoryPressureLimit: 1000, MemoryPressureDuration: time.Second}
	_, a := oomdService(t, set, "a", cfg)
	_, b := oomdService(t, set, "b", cfg)
	writePressure(t, a, "90.00")
	writePressure(t, b, "90.00")
	t0 := time.Unix(1_000_000, 0)
	set.managedOOM.tick(set, t0)
	set.managedOOM.tick(set, t0.Add(time.Second))
	if !killed(t, a) || killed(t, b) {
		t.Fatalf("first kill: a=%v b=%v, want a only (one per tick)", killed(t, a), killed(t, b))
	}
	set.managedOOM.tick(set, t0.Add(15*time.Second))
	if killed(t, b) {
		t.Fatal("b killed within the post-action delay")
	}
	set.managedOOM.tick(set, t0.Add(16*time.Second))
	if !killed(t, b) {
		t.Fatal("b not killed after the post-action delay")
	}
}

func TestManagedOOMSwap(t *testing.T) {
	set, _ := newTestSet()
	mem := filepath.Join(t.TempDir(), "meminfo")
	set.managedOOM.meminfo = mem
	swapCfg := func(p ManagedOOMPreference) ManagedOOM { return ManagedOOM{Swap: ManagedOOMKill, Preference: p} }
	_, small := oomdService(t, set, "small", swapCfg(ManagedOOMPreferenceNone))
	_, mid := oomdService(t, set, "mid", swapCfg(ManagedOOMPreferenceNone))
	_, big := oomdService(t, set, "big", swapCfg(ManagedOOMPreferenceAvoid))
	_, huge := oomdService(t, set, "huge", swapCfg(ManagedOOMPreferenceOmit))
	_, unwatched := oomdService(t, set, "unwatched", ManagedOOM{})
	swap := func(cg string, kib uint64) {
		os.WriteFile(filepath.Join(cg, "memory.swap.current"), []byte(strconv.FormatUint(kib*1024, 10)+"\n"), 0o644)
	}
	// 1 GiB of swap: the threshold is 5%, ~52 MiB.
	swap(small, 40<<10)
	swap(mid, 200<<10)
	swap(big, 400<<10)
	swap(huge, 900<<10)
	swap(unwatched, 950<<10)
	t0 := time.Unix(1_000_000, 0)

	// Memory 95% used but swap 85%: no action.
	writeMeminfo(t, mem, 1<<20, 50<<10, 1<<20, 150<<10)
	set.managedOOM.tick(set, t0)
	for _, cg := range []string{small, mid, big, huge, unwatched} {
		if killed(t, cg) {
			t.Fatalf("%s killed below the swap limit", cg)
		}
	}

	// Both above 90%: mid, the most swap among the none ones above the
	// threshold — not avoid's big, omit's huge or the unmonitored one.
	writeMeminfo(t, mem, 1<<20, 50<<10, 1<<20, 50<<10)
	set.managedOOM.tick(set, t0.Add(time.Second))
	if !killed(t, mid) || killed(t, small) || killed(t, big) || killed(t, huge) || killed(t, unwatched) {
		t.Fatalf("first swap kill: small=%v mid=%v big=%v huge=%v unwatched=%v", killed(t, small), killed(t, mid),
			killed(t, big), killed(t, huge), killed(t, unwatched))
	}
	// Next tick: small is under the threshold, so avoid is the last resort.
	set.managedOOM.tick(set, t0.Add(2*time.Second))
	if !killed(t, big) || killed(t, small) || killed(t, huge) {
		t.Fatalf("second swap kill: small=%v big=%v huge=%v", killed(t, small), killed(t, big), killed(t, huge))
	}
	set.managedOOM.tick(set, t0.Add(3*time.Second))
	if killed(t, small) || killed(t, huge) {
		t.Fatal("killed a service under the threshold or omit")
	}
}

// A real child, on a kernel without cgroup.kill: its pids are SIGKILLed.
func TestManagedOOMKillFallbackSignalsProcesses(t *testing.T) {
	set, _ := newTestSet()
	_, cg := oomdService(t, set, "legacy", ManagedOOM{MemoryPressure: ManagedOOMKill, MemoryPressureDuration: time.Second})
	os.Remove(filepath.Join(cg, "cgroup.kill"))

	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	sub := filepath.Join(cg, "sub")
	os.Mkdir(sub, 0o755)
	if err := os.WriteFile(filepath.Join(sub, "cgroup.procs"), []byte(strconv.Itoa(child.Process.Pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Never pid 1 or the test itself.
	os.WriteFile(filepath.Join(cg, "cgroup.procs"), []byte("1\n"+strconv.Itoa(os.Getpid())+"\n"), 0o644)

	writePressure(t, cg, "70.00")
	t0 := time.Unix(1_000_000, 0)
	start := time.Now()
	set.managedOOM.tick(set, t0)
	set.managedOOM.tick(set, t0.Add(time.Second))
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the fallback kill took %v; it must be bounded", d)
	}
	select {
	case err := <-exited:
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Errorf("child ended with %v, want SIGKILL", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the child in the cgroup was not killed")
	}
}

// End to end: a process service killed by the monitor's own goroutine
// (fallback kill, its pid listed in the fake cgroup) is restarted by its
// restart policy, and the kill shows.
func TestManagedOOMKilledServiceRestarts(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for real monitor ticks")
	}
	set, _ := newTestSet()
	cg := filepath.Join(t.TempDir(), "svc")
	os.Mkdir(cg, 0o755)
	writePressure(t, cg, "95.00")
	svc := NewProcessService(set, "victim")
	svc.SetCommand([]string{"sleep", "60"})
	svc.SetRestartDelay(10 * time.Millisecond)
	svc.Record().SetAutoRestart(RestartAlways)
	set.AddService(svc)
	set.StartService(svc)
	if got := waitState(t, svc, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("state %v", got)
	}
	first := svc.PID()
	os.WriteFile(filepath.Join(cg, "cgroup.procs"), []byte(strconv.Itoa(first)+"\n"), 0o644)
	// Put it under the monitor as a start with these settings would.
	set.queueMu.Lock()
	svc.Record().SetCgroupPath(cg)
	svc.Record().runCgroup.Store(nil)
	svc.Record().enterCgroup()
	svc.Record().SetManagedOOM(ManagedOOM{MemoryPressure: ManagedOOMKill, MemoryPressureDuration: time.Second})
	svc.Record().registerManagedOOM()
	set.queueMu.Unlock()
	defer set.StopService(svc)

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		set.queueMu.RLock()
		n, _, _ := svc.Record().ManagedOOMKills()
		set.queueMu.RUnlock()
		if n > 0 && svc.State() == StateStarted && svc.PID() != first && svc.PID() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	set.queueMu.RLock()
	n, _, why := svc.Record().ManagedOOMKills()
	set.queueMu.RUnlock()
	if n == 0 {
		t.Fatal("the monitor never killed the service")
	}
	if svc.State() != StateStarted || svc.PID() == first {
		t.Fatalf("not restarted: state %v pid %d (first %d)", svc.State(), svc.PID(), first)
	}
	if !strings.Contains(why, "memory pressure 95.00% > 60.00%") {
		t.Errorf("reason %q", why)
	}
	if processAlive(first) {
		t.Errorf("the killed instance %d is alive", first)
	}
	// The restarted instance is a new registration: not the killed one.
	set.managedOOM.mu.Lock()
	e := set.managedOOM.entries[svc.Record()]
	set.managedOOM.mu.Unlock()
	if e != nil && e.killed {
		t.Error("the restarted instance inherited the killed flag")
	}
}
