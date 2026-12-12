package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// stuckEmitter is an emitter whose sender is stuck writing one ordinary
// signal, its ordinary queue of size full behind it, and extra more
// dropped: a bus that has stopped reading.
func stuckEmitter(t *testing.T, size, extra int) (*busEmitter, *sink) {
	t.Helper()
	s := &sink{}
	s.gate.Lock()
	e, _ := quietEmitter(t, s.send, size)
	e.emit("/p", "a.b.S", "stuck")
	for len(e.q) > 0 {
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < size+extra; i++ {
		e.emit("/p", "a.b.S", i)
	}
	if d := e.dropped.Load(); d != uint64(extra) {
		t.Fatalf("dropped %d, want %d", d, extra)
	}
	return e, s
}

func lockSig(id string, lock bool) busSignal {
	name := "Unlock"
	if lock {
		name = "Lock"
	}
	return busSignal{sessionPath(id), sessionIface + "." + name, nil}
}

func sleepSig(v bool) busSignal {
	return busSignal{"/m", "a.b.PrepareForSleep", []any{v}}
}

// With the ordinary queue full and dropping, critical signals are still
// taken, without blocking, and every one is written once the bus reads,
// ahead of the ordinary ones queued before them.
func TestBusEmitterCriticalNeverDropped(t *testing.T) {
	e, s := stuckEmitter(t, 8, 50)
	done := make(chan []*sentTicket)
	go func() {
		var ts []*sentTicket
		for i := 0; i < 100; i++ {
			id := fmt.Sprint(i)
			ts = append(ts, e.emitCritical(lockKey(id), true, lockSig(id, true)))
		}
		ts = append(ts, e.emitCritical("sleep", true, sleepSig(true)))
		done <- ts
	}()
	var ts []*sentTicket
	select {
	case ts = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("emitCritical blocked on a bus that is not reading")
	}
	if ts[0].wait(50 * time.Millisecond) {
		t.Fatal("a ticket said written while the bus was not reading")
	}
	if d := e.dropped.Load(); d != 50 {
		t.Errorf("dropped %d, want only the 50 ordinary", d)
	}
	s.gate.Unlock()
	for i, tk := range ts {
		if !tk.wait(5 * time.Second) {
			t.Fatalf("critical %d not written", i)
		}
	}
	e.close()
	got := s.sent()
	if len(got) != 1+100+1+8 {
		t.Fatalf("sent %d: %v", len(got), got)
	}
	if got[0] != "/p a.b.S [stuck]" {
		t.Errorf("first %q", got[0])
	}
	for i := 0; i < 100; i++ {
		if want := fmt.Sprintf("%s %s.Lock []", sessionPath(fmt.Sprint(i)), sessionIface); got[1+i] != want {
			t.Fatalf("sent[%d] = %q, want %q", 1+i, got[1+i], want)
		}
	}
	if got[101] != "/m a.b.PrepareForSleep [true]" {
		t.Errorf("sent[101] = %q", got[101])
	}
	for i := 0; i < 8; i++ {
		if want := fmt.Sprintf("/p a.b.S [%d]", i); got[102+i] != want {
			t.Errorf("sent[%d] = %q, want %q", 102+i, got[102+i], want)
		}
	}
}

// A key keeps its last two changes; a repeat of the latest state takes
// its place, and its waiter waits for the newer signals.
func TestBusEmitterCriticalCoalesces(t *testing.T) {
	e, s := stuckEmitter(t, 1, 0)
	a := e.emitCritical(lockKey("1"), true, lockSig("1", true))
	b := e.emitCritical(lockKey("1"), false, lockSig("1", false))
	c := e.emitCritical(lockKey("1"), true, lockSig("1", true)) // [Unlock Lock]
	// Sleep: true, false, then true and false of a second sleep.
	e.emitCritical("sleep", true, sleepSig(true))
	e.emitCritical("sleep", false, sleepSig(false))
	e.emitCritical("sleep", true, sleepSig(true))
	e.emitCritical("sleep", false, sleepSig(false))
	// Shutdown: true, true again with newer metadata.
	d := e.emitCritical("shutdown", true, busSignal{"/m", "a.b.PrepareForShutdown", []any{true, "poweroff"}})
	d2 := e.emitCritical("shutdown", true, busSignal{"/m", "a.b.PrepareForShutdown", []any{true, "reboot"}})
	if d != d2 {
		t.Error("a repeated state did not take over the waiting ticket")
	}
	e.critMu.Lock()
	n := len(e.crit)
	e.critMu.Unlock()
	if n != 2+2+1 {
		t.Errorf("lane holds %d entries, want 5", n)
	}
	select {
	case <-a.done:
		if a.ok {
			t.Error("a superseded Lock said written")
		}
	default:
		t.Error("the superseded Lock's waiter was left waiting")
	}
	s.gate.Unlock()
	if !b.wait(5*time.Second) || !c.wait(5*time.Second) || !d.wait(5*time.Second) {
		t.Fatal("kept entries not written")
	}
	e.close()
	want := []string{
		"/p a.b.S [stuck]",
		string(sessionPath("1")) + " " + sessionIface + ".Unlock []",
		string(sessionPath("1")) + " " + sessionIface + ".Lock []",
		"/m a.b.PrepareForSleep [true]",
		"/m a.b.PrepareForSleep [false]",
		"/m a.b.PrepareForShutdown [true reboot]",
		"/p a.b.S [0]",
	}
	if got := s.sent(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The signals of one entry go out together and in order, even when the
// critical lane is fed while the sender is writing it.
func TestBusEmitterCriticalGroupOrder(t *testing.T) {
	s := &sink{}
	e, _ := quietEmitter(t, s.send, 4096)
	for i := 0; i < 200; i++ {
		e.emit("/p", "a.b.S", i)
		e.emitCritical(fmt.Sprint("k", i), true,
			busSignal{"/m", "a.b.One", []any{i}},
			busSignal{"/m", "a.b.Two", []any{i}})
	}
	e.close()
	got := s.sent()
	if len(got) != 600 {
		t.Fatalf("sent %d", len(got))
	}
	ord, crit := 0, 0
	for i := 0; i < len(got); i++ {
		if strings.HasPrefix(got[i], "/p ") {
			if want := fmt.Sprintf("/p a.b.S [%d]", ord); got[i] != want {
				t.Fatalf("ordinary out of order: %q, want %q", got[i], want)
			}
			ord++
			continue
		}
		want1 := fmt.Sprintf("/m a.b.One [%d]", crit)
		want2 := fmt.Sprintf("/m a.b.Two [%d]", crit)
		if got[i] != want1 || i+1 >= len(got) || got[i+1] != want2 {
			t.Fatalf("critical entry %d split or out of order at %d: %q", crit, i, got[i:min(i+2, len(got))])
		}
		crit++
		i++
	}
}

// forget drops a gone session's pending Lock and frees its waiter.
func TestBusEmitterForget(t *testing.T) {
	e, s := stuckEmitter(t, 1, 0)
	gone := e.emitCritical(lockKey("1"), true, lockSig("1", true))
	kept := e.emitCritical(lockKey("2"), true, lockSig("2", true))
	e.forget(lockKey("1"))
	if gone.wait(time.Second) {
		t.Error("forgotten entry said written")
	}
	s.gate.Unlock()
	if !kept.wait(5 * time.Second) {
		t.Fatal("kept Lock not written")
	}
	e.close()
	for _, g := range s.sent() {
		if strings.HasPrefix(g, string(sessionPath("1"))) {
			t.Errorf("forgotten Lock sent: %q", g)
		}
	}
}

// close writes the critical lane too; closeWithin gives up on a bus that
// is not reading, and emitCritical after close takes nothing.
func TestBusEmitterCloseFlushesCritical(t *testing.T) {
	e, s := stuckEmitter(t, 2, 0)
	e.emitCritical("sleep", true, sleepSig(true))
	start := time.Now()
	if e.closeWithin(100 * time.Millisecond) {
		t.Error("closeWithin said flushed with the bus stuck")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("closeWithin took %s", el)
	}
	if e.emitCritical("sleep", false, sleepSig(false)) != nil {
		t.Error("emitCritical after close queued")
	}
	s.gate.Unlock()
	if !e.closeWithin(5 * time.Second) {
		t.Fatal("not flushed once the bus reads")
	}
	got := s.sent()
	if len(got) != 4 || got[1] != "/m a.b.PrepareForSleep [true]" {
		t.Errorf("sent %v", got)
	}
}

// sleepTestManager is emitTestManager set up to suspend through a stub
// slinitctl with the given delay.
func sleepTestManager(t *testing.T, s *sink, delay time.Duration) (*manager, string) {
	t.Helper()
	m := emitTestManager(t, s)
	return m, sleepTestSetup(t, m, delay)
}

// sleepTestSetup gives m what a sleep needs: the inhibitors, the delay,
// and a slinitctl that logs its arguments to the file named.
func sleepTestSetup(t *testing.T, m *manager, delay time.Duration) string {
	t.Helper()
	m.inhibitors = newInhibitRegistry()
	cfg := defaultButtonConfig()
	cfg.InhibitDelayMax = delay
	m.buttons = cfg
	dir := t.TempDir()
	bin := filepath.Join(dir, "slinitctl")
	log := filepath.Join(dir, "args")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := slinitctlSuspendPath
	slinitctlSuspendPath = bin
	t.Cleanup(func() { slinitctlSuspendPath = prev })
	return log
}

// A suspend waits for PrepareForSleep(true) to be written before it asks
// PID 1, so a locker is told before the machine sleeps.
func TestSleepWaitsForPrepareForSleepWritten(t *testing.T) {
	s := &sink{}
	m, log := sleepTestManager(t, s, 10*time.Second)
	s.gate.Lock()
	done := make(chan *dbus.Error)
	go func() { done <- m.sleep(sleepVerb{method: "Suspend", state: "mem"}) }()
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(log); err == nil {
		t.Fatal("suspended before PrepareForSleep(true) was written")
	}
	s.gate.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the sleep did not go on once the bus read")
	}
	if _, err := os.Stat(log); err != nil {
		t.Fatal("PID 1 was not asked")
	}
	m.emitter.close()
	var sleeps []string
	for _, g := range s.sent() {
		if strings.Contains(g, "PrepareForSleep") {
			sleeps = append(sleeps, g)
		}
	}
	want := []string{
		"/org/freedesktop/login1 org.freedesktop.login1.Manager.PrepareForSleep [true]",
		"/org/freedesktop/login1 org.freedesktop.login1.Manager.PrepareForSleep [false]",
	}
	if strings.Join(sleeps, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent\n%s", strings.Join(s.sent(), "\n"))
	}
}

// A bus stuck for the whole delay does not hold the suspend up: it goes
// on after the delay, and both signals are written once the bus reads.
func TestSleepProceedsWhenBusStuck(t *testing.T) {
	s := &sink{}
	m, log := sleepTestManager(t, s, 200*time.Millisecond)
	s.gate.Lock()
	start := time.Now()
	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 200*time.Millisecond || el > 3*time.Second {
		t.Errorf("sleep took %s with a 200ms delay", el)
	}
	if _, err := os.Stat(log); err != nil {
		t.Fatal("PID 1 was not asked")
	}
	s.gate.Unlock()
	m.emitter.close()
	if n := strings.Count(strings.Join(s.sent(), "\n"), "PrepareForSleep ["); n != 2 {
		t.Errorf("%d PrepareForSleep written, want 2:\n%s", n, strings.Join(s.sent(), "\n"))
	}
}

// Lock, PrepareForSleep and PrepareForShutdown, with the property
// changes that mirror them, are written even when the manager's ordinary
// queue is full and dropping.
func TestManagerCriticalSignalsSurviveFullQueue(t *testing.T) {
	s := &sink{}
	m := emitTestManager(t, s)
	s.gate.Lock()
	m.emit("/p", "a.b.S", "stuck")
	for len(m.emitter.q) > 0 {
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 64+10; i++ {
		m.emit("/p", "a.b.S", i)
	}
	if m.droppedSignals() != 10 {
		t.Fatalf("dropped %d", m.droppedSignals())
	}
	m.sendSessionLock("7", true)
	m.announceSleep(true)
	m.announceShutdown(true, "poweroff")
	s.gate.Unlock()
	m.emitter.close()
	all := strings.Join(s.sent(), "\n")
	for _, want := range []string{
		string(sessionPath("7")) + " " + sessionIface + ".Lock []",
		iface + ".PrepareForSleep [true]",
		"PreparingForSleep:true",
		iface + ".PrepareForShutdownWithMetadata [true map[type:\"poweroff\"]]",
		iface + ".PrepareForShutdown [true]",
		"PreparingForShutdown:true",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("%q not written:\n%s", want, all)
		}
	}
	if m.droppedSignals() != 10 {
		t.Errorf("dropped %d, want only the 10 ordinary", m.droppedSignals())
	}
}

// An entry queued just before close is written: close waits for the
// critical lane as for the ordinary queue.
func TestBusEmitterCloseRacesCritical(t *testing.T) {
	for i := 0; i < 300; i++ {
		s := &sink{}
		e, _ := quietEmitter(t, s.send, 4)
		tk := e.emitCritical("sleep", true, sleepSig(true))
		e.close()
		if !tk.wait(time.Second) || len(s.sent()) != 1 {
			t.Fatalf("round %d: the entry queued before close was not written", i)
		}
	}
}

// A shutdown waits for PrepareForShutdown(true) to be written before it
// hands over to PID 1, and goes on after InhibitDelayMaxSec when the bus
// does not read.
func TestShutdownWaitsForPrepareForShutdownWritten(t *testing.T) {
	log := stubShutdown(t, 0)
	s := &sink{}
	m, _ := sleepTestManager(t, s, 10*time.Second)
	s.gate.Lock()
	if err := m.shutdown("poweroff"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if readArgs(log) != "" {
		t.Fatal("handed over before PrepareForShutdown(true) was written")
	}
	s.gate.Unlock()
	waitUntil(t, 5*time.Second, "slinit-shutdown to run", func() bool { return readArgs(log) != "" })

	log = stubShutdown(t, 0)
	s2 := &sink{}
	m2, _ := sleepTestManager(t, s2, 200*time.Millisecond)
	s2.gate.Lock()
	defer s2.gate.Unlock()
	if err := m2.shutdown("reboot"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "slinit-shutdown to run with the bus stuck", func() bool { return readArgs(log) != "" })
}

// The wait for the bus counts against InhibitDelayMaxSec: a stuck bus and
// a delay lock held to the end hold a suspend up for the delay once, not
// twice.
func TestSleepDelayIsOneBudget(t *testing.T) {
	s := &sink{}
	m, _ := sleepTestManager(t, s, 400*time.Millisecond)
	client := addDirect(t, m.inhibitors, "sleep", "delay")
	defer client.Close()
	s.gate.Lock()
	defer s.gate.Unlock()
	start := time.Now()
	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 400*time.Millisecond || el > 750*time.Millisecond {
		t.Errorf("sleep took %s with a 400ms InhibitDelayMaxSec", el)
	}
}

// A ticket already written reports so with no time to wait, as
// InhibitDelayMaxSec=0 gives; one not written reports false at once.
func TestSentTicketWaitZero(t *testing.T) {
	for i := 0; i < 1000; i++ {
		w := newTicket()
		w.finish(true)
		if !w.wait(0) {
			t.Fatalf("round %d: a written ticket reported not written with d=0", i)
		}
	}
	p := newTicket()
	start := time.Now()
	if p.wait(0) || p.wait(-time.Second) {
		t.Error("a pending ticket reported written")
	}
	if time.Since(start) > 50*time.Millisecond {
		t.Error("d=0 waited")
	}
}

// InhibitDelayMaxSec=0 waits for no delay lock, but the sleep still does
// not start before PrepareForSleep(true) is written, as long as the bus
// reads within announceFloor.
func TestSleepWithNoDelayStillWaitsForTheSignal(t *testing.T) {
	s := &sink{}
	m, log := sleepTestManager(t, s, 0)
	s.gate.Lock()
	done := make(chan *dbus.Error)
	go func() { done <- m.sleep(sleepVerb{method: "Suspend", state: "mem"}) }()
	time.Sleep(80 * time.Millisecond) // under announceFloor
	if _, err := os.Stat(log); err == nil {
		t.Fatal("suspended before PrepareForSleep(true) was written")
	}
	s.gate.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the sleep did not go on")
	}
	m.emitter.close()
	if got := s.sent(); len(got) == 0 || !strings.Contains(got[0], "PrepareForSleep [true]") {
		t.Errorf("sent first: %v", got)
	}
}
