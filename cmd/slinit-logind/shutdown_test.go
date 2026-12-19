package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stubShutdown installs a fake slinit-shutdown that records its argv and
// exits with exitCode.
func stubShutdown(t *testing.T, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "slinit-shutdown")
	log := filepath.Join(dir, "args")
	body := "#!/bin/sh\necho \"$@\" >> " + log + "\nexit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := slinitctlPath
	slinitctlPath = bin
	t.Cleanup(func() { slinitctlPath = prev })
	return log
}

func readArgs(log string) string {
	b, _ := os.ReadFile(log)
	return string(b)
}

// PowerOff, Reboot and Halt each reach slinit-shutdown with the flag it
// parses, and the warning stays up: the machine is on its way down.
func TestShutdownHandsOverWithTheRightFlag(t *testing.T) {
	for verb, flag := range map[string]string{"poweroff": "-p", "reboot": "-r", "halt": "-h", "kexec": "-k", "soft-reboot": "-s"} {
		t.Run(verb, func(t *testing.T) {
			log := stubShutdown(t, 0)
			m := &manager{inhibitors: newInhibitRegistry()}
			if err := m.shutdown(verb); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, "slinit-shutdown to run", func() bool { return readArgs(log) != "" })
			if got := strings.TrimSpace(readArgs(log)); got != flag {
				t.Errorf("slinit-shutdown got %q, want %q", got, flag)
			}
			p, kind := m.preparingForShutdownNow()
			if !p || kind != verb {
				t.Errorf("after a successful %s: preparing=%v type=%q", verb, p, kind)
			}
		})
	}
}

// A delay lock on "shutdown" gets its time: nothing reaches PID 1 until
// the holder lets go. Before the handshake existed the lock guarded
// nothing.
func TestShutdownWaitsForDelayLock(t *testing.T) {
	log := stubShutdown(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	client := addDirect(t, m.inhibitors, "shutdown", "delay")

	if err := m.shutdown("reboot"); err != nil {
		t.Fatal(err)
	}
	// The method has replied; the warning is up, the hand-over is not.
	if p, _ := m.preparingForShutdownNow(); !p {
		t.Error("PreparingForShutdown should be true once the method replied")
	}
	time.Sleep(150 * time.Millisecond)
	if readArgs(log) != "" {
		t.Fatal("slinit-shutdown ran while a delay lock on shutdown was held")
	}
	client.Close()
	waitUntil(t, 5*time.Second, "slinit-shutdown after the lock was released", func() bool { return readArgs(log) != "" })
}

// A delay lock nobody releases does not keep the machine up past
// InhibitDelayMaxSec.
func TestShutdownHonoursInhibitDelayMax(t *testing.T) {
	log := stubShutdown(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 100 * time.Millisecond
	client := addDirect(t, m.inhibitors, "shutdown", "delay")
	defer client.Close()

	if err := m.shutdown("poweroff"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, "slinit-shutdown despite a held delay lock", func() bool { return readArgs(log) != "" })
}

// When PID 1 refuses, the warning is withdrawn and the next request is
// accepted, instead of every later one being refused as "in progress"
// on a machine that stayed up.
func TestShutdownRefusedByInitClearsTheWarning(t *testing.T) {
	log := stubShutdown(t, 1)
	// The last thing a refused request does, in its goroutine: the test
	// waits for it, or it would run into the next one.
	old := queryScheduledFn
	var asked atomic.Int32
	queryScheduledFn = func() (ScheduledShutdown, bool) { asked.Add(1); return ScheduledShutdown{}, false }
	t.Cleanup(func() { queryScheduledFn = old })
	m := &manager{inhibitors: newInhibitRegistry()}
	if err := m.shutdown("reboot"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "the refusal to clear the warning", func() bool {
		p, _ := m.preparingForShutdownNow()
		return readArgs(log) != "" && !p
	})
	if err := m.shutdown("reboot"); err != nil {
		t.Errorf("a request after a refused one: %v", err)
	}
	waitUntil(t, 5*time.Second, "the second request to run", func() bool {
		return strings.Count(readArgs(log), "\n") == 2 && asked.Load() == 2
	})
}

// One shutdown at a time, as systemd-logind: the second request gets
// OperationInProgress and reaches nothing.
func TestOverlappingShutdownRefused(t *testing.T) {
	log := stubShutdown(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	client := addDirect(t, m.inhibitors, "shutdown", "delay")
	defer client.Close()

	if err := m.shutdown("reboot"); err != nil {
		t.Fatal(err)
	}
	err := m.shutdown("poweroff")
	if err == nil || err.Name != "org.freedesktop.login1.OperationInProgress" {
		t.Fatalf("second request: %v, want OperationInProgress", err)
	}
	client.Close()
	waitUntil(t, 5*time.Second, "the first shutdown to run", func() bool { return readArgs(log) != "" })
	time.Sleep(100 * time.Millisecond)
	if got := strings.TrimSpace(readArgs(log)); got != "-r" {
		t.Errorf("slinit-shutdown runs: %q, want only the first request's -r", got)
	}
	if _, kind := m.preparingForShutdownNow(); kind != "reboot" {
		t.Errorf("type = %q, the refused request must not overwrite it", kind)
	}
}

// No slinit-shutdown: the caller hears so, and nobody was warned.
func TestShutdownWithoutBinaryWarnsNobody(t *testing.T) {
	prev := slinitctlPath
	slinitctlPath = ""
	t.Cleanup(func() { slinitctlPath = prev })
	t.Setenv("PATH", t.TempDir())

	m := &manager{inhibitors: newInhibitRegistry()}
	if err := m.shutdown("poweroff"); err == nil {
		t.Fatal("expected an error with no slinit-shutdown on PATH")
	}
	if p, _ := m.preparingForShutdownNow(); p {
		t.Error("PreparingForShutdown went true for a shutdown that could not start")
	}
}

// The property carries "preparing" and the kind; the signal's dict only
// the kind, the flag being its first argument.
func TestShutdownMetadataShape(t *testing.T) {
	md := preparingMetadata(true, "reboot")
	if v, _ := md["preparing"].Value().(bool); !v {
		t.Errorf("preparing = %v", md["preparing"])
	}
	if v, _ := md["type"].Value().(string); v != "reboot" {
		t.Errorf("type = %v", md["type"])
	}
	if md := preparingMetadata(false, ""); len(md) != 1 {
		t.Errorf("idle metadata = %v, want only preparing=false", md)
	}
	if _, ok := shutdownMetadata("halt")["preparing"]; ok {
		t.Error("the signal's dict must not repeat preparing")
	}
}

// Shutdown and sleep are one queue, as systemd's single delayed action:
// a lid closed while a shutdown waits on delay locks does not suspend
// the machine halfway down, nor a power key shut it down mid-sleep.
func TestShutdownAndSleepExcludeEachOther(t *testing.T) {
	log := stubShutdown(t, 0)
	sleepLog := stubSlinitctl(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	client := addDirect(t, m.inhibitors, "shutdown", "delay")
	if err := m.shutdown("poweroff"); err != nil {
		t.Fatal(err)
	}
	err := m.sleep(sleepVerb{method: "Suspend", state: "mem"})
	if err == nil || err.Name != "org.freedesktop.login1.OperationInProgress" {
		t.Errorf("sleep during a shutdown: %v, want OperationInProgress", err)
	}
	if readArgs(sleepLog) != "" {
		t.Error("the sleep reached PID 1")
	}
	client.Close()
	waitUntil(t, 5*time.Second, "the shutdown", func() bool { return readArgs(log) != "" })

	m2 := &manager{inhibitors: newInhibitRegistry()}
	m2.mu.Lock()
	m2.sleeping = true
	m2.mu.Unlock()
	if err := m2.shutdown("reboot"); err == nil || err.Name != "org.freedesktop.login1.OperationInProgress" {
		t.Errorf("shutdown during a sleep: %v, want OperationInProgress", err)
	}
}
