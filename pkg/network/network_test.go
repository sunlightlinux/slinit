package network

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// TestBringUpLoopback: real syscall on the test host. The loopback
// interface exists on every Linux box; we expect the ioctl round-
// trip to succeed. Idempotent — running twice is not an error even
// when lo is already up.
func TestBringUpLoopback(t *testing.T) {
	if err := BringUpLoopback(); err != nil {
		t.Fatalf("BringUpLoopback (first): %v", err)
	}
	if err := BringUpLoopback(); err != nil {
		t.Fatalf("BringUpLoopback (second, idempotent): %v", err)
	}
}

// TestRunIfup_NoInterfacesFile: neither /etc/network/interfaces
// nor a fake fixture — expected result is silent no-op with nil
// error. Guards against a warning-spam regression for hosts that
// don't use Debian-style network config.
func TestRunIfup_NoInterfacesFile(t *testing.T) {
	orig := interfacesPath
	interfacesPath = "/no/such/interfaces/file"
	defer func() { interfacesPath = orig }()

	logger := logging.New(logging.LevelDebug)
	if err := RunIfup(true, logger); err != nil {
		t.Errorf("expected silent no-op, got: %v", err)
	}
}

// TestRunIfup_InterfacesFileButNoIfup: file present, ifup absent
// from the fake PATH — still a silent no-op (the caller can't do
// anything useful without the wrapper).
func TestRunIfup_InterfacesFileButNoIfup(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "interfaces")
	if err := os.WriteFile(fake, []byte("auto lo\niface lo inet loopback\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	origPath := interfacesPath
	origBins := ifupBins
	interfacesPath = fake
	ifupBins = []string{"definitely-not-a-real-binary-xyz"}
	defer func() {
		interfacesPath = origPath
		ifupBins = origBins
	}()

	logger := logging.New(logging.LevelDebug)
	if err := RunIfup(true, logger); err != nil {
		t.Errorf("expected silent no-op when ifup missing, got: %v", err)
	}
}

// TestRunIfup_InvokesFakeIfup: replace ifup with a stub script
// that records its args, run RunIfup(true), verify the script was
// called with `-a`. Regression against argument-order changes.
func TestRunIfup_InvokesFakeIfup(t *testing.T) {
	dir := t.TempDir()
	// Fake /etc/network/interfaces
	iface := filepath.Join(dir, "interfaces")
	if err := os.WriteFile(iface, []byte("auto lo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Fake ifup script that records its argv
	stampFile := filepath.Join(dir, "stamp")
	stub := filepath.Join(dir, "ifup")
	// And its process group, which is not to be PID 1's.
	script := "#!/bin/sh\nread -r a b c d pgrp rest </proc/$$/stat\necho \"$pgrp invoked $*\" > " + stampFile + "\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	origPath := interfacesPath
	origBins := ifupBins
	interfacesPath = iface
	ifupBins = []string{stub} // absolute path bypasses PATH search
	defer func() {
		interfacesPath = origPath
		ifupBins = origBins
	}()

	logger := logging.New(logging.LevelDebug)
	if err := RunIfup(true, logger); err != nil {
		t.Fatalf("RunIfup: %v", err)
	}
	data, err := os.ReadFile(stampFile)
	if err != nil {
		t.Fatalf("stamp read: %v", err)
	}
	pgrp, got, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	if pgrp == strconv.Itoa(syscall.Getpgrp()) {
		t.Errorf("ifup runs in slinit's own process group (%s)", pgrp)
	}
	if got != "invoked -a" {
		t.Errorf("stub invocation = %q, want %q", got, "invoked -a")
	}
}

// TestRunIfup_FailurePropagates: fake ifup exits non-zero.
// RunIfup returns an error so the caller can log a warning; boot
// itself doesn't gate on it (that's the caller's policy).
func TestRunIfup_FailurePropagates(t *testing.T) {
	dir := t.TempDir()
	iface := filepath.Join(dir, "interfaces")
	if err := os.WriteFile(iface, []byte("auto lo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "ifup")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	origPath := interfacesPath
	origBins := ifupBins
	interfacesPath = iface
	ifupBins = []string{stub}
	defer func() {
		interfacesPath = origPath
		ifupBins = origBins
	}()

	logger := logging.New(logging.LevelDebug)
	err := RunIfup(true, logger)
	if err == nil {
		t.Fatal("expected non-zero-exit ifup to propagate error")
	}
}

// TestRunIfup_BackgroundDHCPClientSurvives: busybox ifup starts
// udhcpc in the background without redirecting its output. When
// RunIfup returned, Wait had closed the pipe's read end, so the
// client's next write (a lease renewal message) killed it with
// SIGPIPE — the interface lost its address at the first renewal.
func TestRunIfup_BackgroundDHCPClientSurvives(t *testing.T) {
	dir := t.TempDir()
	iface := filepath.Join(dir, "interfaces")
	if err := os.WriteFile(iface, []byte("auto eth0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	renewed := filepath.Join(dir, "renewed")
	pidFile := filepath.Join(dir, "client.pid")
	stub := filepath.Join(dir, "ifup")
	script := "#!/bin/sh\necho configuring\n" +
		"(sleep 0.5; echo lease renewed; touch " + renewed + "; exec sleep 600) &\n" +
		"echo $! > " + pidFile + "\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	origPath, origBins := interfacesPath, ifupBins
	interfacesPath, ifupBins = iface, []string{stub}
	defer func() { interfacesPath, ifupBins = origPath, origBins }()

	logger := logging.New(logging.LevelDebug)
	start := time.Now()
	if err := RunIfup(true, logger); err != nil {
		t.Fatalf("RunIfup: %v", err)
	}
	if el := time.Since(start); el > 400*time.Millisecond {
		t.Errorf("RunIfup took %v: it should return when ifup exits", el)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(renewed); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("the background DHCP client died writing to the stdout ifup gave it")
}
