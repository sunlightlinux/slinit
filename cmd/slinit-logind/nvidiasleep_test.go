package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// nvidiaWorld points the driver file, the VT switch and the session list
// at stand-ins. It returns the driver file and the VTs switched to; the
// slinitctl stub records, for each sleep, what the driver had been told
// by then.
func nvidiaWorld(t *testing.T, recs []SessionRecord) (driver string, vts *[]uint32, log string) {
	t.Helper()
	dir := t.TempDir()
	driver = filepath.Join(dir, "suspend")
	os.WriteFile(driver, nil, 0o644)
	log = filepath.Join(dir, "args")
	bin := filepath.Join(dir, "slinitctl")
	os.WriteFile(bin, []byte("#!/bin/sh\necho \"$* driver=$(tr '\\n' , < "+driver+")\" >> "+log+"\n"), 0o755)

	var mu sync.Mutex
	vts = new([]uint32)
	pp, pc, ps, pb := nvidiaSuspendPath, nvidiaChvt, nvidiaSessions, slinitctlSuspendPath
	nvidiaSuspendPath, slinitctlSuspendPath = driver, bin
	nvidiaChvt = func(vt uint32) error { mu.Lock(); *vts = append(*vts, vt); mu.Unlock(); return nil }
	nvidiaSessions = func() []SessionRecord { return recs }
	prevVT := currentVT.Load()
	currentVT.Store(2)
	t.Cleanup(func() {
		nvidiaSuspendPath, nvidiaChvt, nvidiaSessions, slinitctlSuspendPath = pp, pc, ps, pb
		currentVT.Store(prevVT)
	})
	return driver, vts, log
}

func nvidiaManager(on bool) *manager {
	c := defaultSleepConfig()
	c.HandleNvidiaSleep = on
	return &manager{inhibitors: newInhibitRegistry(), sleepCfg: &c}
}

// The driver is told "suspend" (or "hibernate") before PID 1 is asked,
// and "resume" after; the console is parked on VT 63 meanwhile and given
// back to the session that was in front.
func TestHandleNvidiaSleep(t *testing.T) {
	desk := SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0", VTNr: 2}
	for _, tc := range []struct {
		v     sleepVerb
		word  string
		state string
	}{
		{sleepVerb{method: "Suspend", state: "mem", caller: &sleepCaller{uid: 1000}}, "suspend", "mem"},
		{sleepVerb{method: "Hibernate", state: "disk"}, "hibernate", "disk"},
		{sleepVerb{method: "HybridSleep", state: "hybrid"}, "hibernate", "hybrid"},
	} {
		driver, vts, log := nvidiaWorld(t, []SessionRecord{desk})
		m := nvidiaManager(true)
		if err := m.sleep(tc.v); err != nil {
			t.Fatalf("%s: %v", tc.v.method, err)
		}
		if got := strings.TrimSpace(readArgs(log)); !strings.HasSuffix(got, " "+tc.state+" driver="+tc.word+",") {
			t.Errorf("%s: PID 1 asked %q, want %s with the driver told %s", tc.v.method, got, tc.state, tc.word)
		}
		if b, _ := os.ReadFile(driver); string(b) != tc.word+"\nresume\n" {
			t.Errorf("%s: driver told %q", tc.v.method, b)
		}
		if !slices.Equal(*vts, []uint32{63, 2}) {
			t.Errorf("%s: VT switches %v, want [63 2]", tc.v.method, *vts)
		}
	}
}

// Off (the default), the driver file is not even opened; on, a driver
// file that cannot be opened refuses the sleep before PID 1 is asked,
// as elogind refuses it, and the console stays where it is.
func TestHandleNvidiaSleepRefusals(t *testing.T) {
	driver, vts, log := nvidiaWorld(t, []SessionRecord{{ID: "c1", UserID: 1000, SeatID: "seat0", VTNr: 2}})
	os.Remove(driver)
	if err := nvidiaManager(false).sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatalf("off: %v", err)
	}
	if readArgs(log) == "" || len(*vts) != 0 {
		t.Errorf("off: PID 1 not asked, or the VT switched (%v)", *vts)
	}
	os.Remove(log)

	m := nvidiaManager(true)
	err := m.sleep(sleepVerb{method: "Suspend", state: "mem"})
	if err == nil || err.Name != "org.freedesktop.login1.SleepVerbNotSupported" {
		t.Fatalf("no driver file: %v", err)
	}
	if readArgs(log) != "" || len(*vts) != 0 || m.preparingForSleepNow() {
		t.Errorf("no driver file: PID 1 asked, a VT switched (%v), or still announced", *vts)
	}
}

// A driver that does not answer within the bound refuses the sleep and
// gives the console back; when it answers later, it is told "resume", as
// the machine never slept.
func TestHandleNvidiaSleepTimeout(t *testing.T) {
	driver, vts, log := nvidiaWorld(t, []SessionRecord{{ID: "c1", UserID: 0, SeatID: "seat0", VTNr: 2}})
	release := make(chan struct{})
	var mu sync.Mutex
	var words []string
	pw, pt := nvidiaWriteString, nvidiaWriteTimeout
	nvidiaWriteTimeout = 50 * time.Millisecond
	nvidiaWriteString = func(f *os.File, s string) error {
		if s == "suspend\n" {
			<-release
		}
		mu.Lock()
		words = append(words, s)
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { nvidiaWriteString, nvidiaWriteTimeout = pw, pt })
	_ = driver

	err := nvidiaManager(true).sleep(sleepVerb{method: "Suspend", state: "mem"})
	if err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("err %v, want the timeout", err)
	}
	if readArgs(log) != "" {
		t.Error("PID 1 was asked to sleep while the driver had not answered")
	}
	if !slices.Equal(*vts, []uint32{63, 2}) {
		t.Errorf("VT switches %v, want [63 2]", *vts)
	}
	// While that write is unanswered, another sleep is refused: its
	// "suspend" could land before the late "resume".
	if err := nvidiaManager(true).sleep(sleepVerb{method: "Suspend", state: "mem"}); err == nil ||
		!strings.Contains(err.Error(), "not answered") {
		t.Errorf("a sleep during the late write: %v, want refused", err)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := slices.Clone(words)
		mu.Unlock()
		if slices.Equal(got, []string{"suspend\n", "resume\n"}) && nvidiaIdle.Load() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("driver told %q after its late answer, want suspend then resume", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The VT to come back to is elogind's choice: the caller's active
// session with a VT; for root or no caller, root's, else the first
// user's. A session in the background, or on VT 63 and up, is not it.
func TestNvidiaSleepVT(t *testing.T) {
	prev := currentVT.Load()
	currentVT.Store(3)
	t.Cleanup(func() { currentVT.Store(prev) })
	recs := []SessionRecord{
		{ID: "c1", UserID: 1000, SeatID: "seat0", VTNr: 2}, // background
		{ID: "c2", UserID: 1001, SeatID: "seat0", VTNr: 3}, // in front
		{ID: "c3", UserID: 1002},                           // no VT
	}
	for _, tc := range []struct {
		uid  uint32
		want uint32
	}{{1001, 3}, {1000, 0}, {1002, 0}, {0, 3}} {
		if got := nvidiaSleepVT(recs, tc.uid); got != tc.want {
			t.Errorf("uid %d: VT %d, want %d", tc.uid, got, tc.want)
		}
	}
	currentVT.Store(64)
	if got := nvidiaSleepVT([]SessionRecord{{UserID: 0, SeatID: "seat0", VTNr: 64}}, 0); got != 0 {
		t.Errorf("VT 64 chosen: %d", got)
	}
	c := defaultSleepConfig()
	c.parse("[Sleep]\nHandleNvidiaSleep=yes\n", "s.conf")
	if !c.HandleNvidiaSleep || defaultSleepConfig().HandleNvidiaSleep {
		t.Error("HandleNvidiaSleep not read, or on by default")
	}
}
