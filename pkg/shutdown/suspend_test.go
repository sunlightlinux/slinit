package shutdown

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSuspend_UnknownState: passing a state not in the kernel's
// documented set fails cleanly before touching sysfs.
func TestSuspend_UnknownState(t *testing.T) {
	err := Suspend("hibernate2", nil)
	if err == nil {
		t.Fatal("Suspend(\"hibernate2\") should reject unknown state")
	}
	if !strings.Contains(err.Error(), "unknown state") {
		t.Errorf("error = %v; want mention of unknown state", err)
	}
}

// TestSuspend_DefaultToMem: empty state falls back to "mem", the
// most common everyday sleep target.
func TestSuspend_DefaultToMem(t *testing.T) {
	// Redirect sysfs to a temp fixture so we can verify the write
	// content. Kernel supports "freeze mem".
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	if err := os.WriteFile(path, []byte("freeze mem\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := powerStatePath
	powerStatePath = path
	defer func() { powerStatePath = orig }()

	if err := Suspend("", nil); err != nil {
		t.Fatalf("Suspend(\"\"): %v", err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "mem" {
		t.Errorf("sysfs write = %q, want %q (default state)", string(data), "mem")
	}
}

// TestSuspend_UnsupportedByKernel: state is a valid kernel keyword
// but not in the supported-list — we surface the specific error
// instead of relying on the kernel to EINVAL.
func TestSuspend_UnsupportedByKernel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	// Kernel supports only s2idle ("freeze"); asking for mem fails.
	if err := os.WriteFile(path, []byte("freeze\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := powerStatePath
	powerStatePath = path
	defer func() { powerStatePath = orig }()

	err := Suspend("mem", nil)
	if err == nil {
		t.Fatal("expected error when kernel doesn't advertise 'mem'")
	}
	if !strings.Contains(err.Error(), "does not support") {
		t.Errorf("error = %v; want mention of 'does not support'", err)
	}
}

// TestSuspend_WriteFailure: sysfs path unwritable → error carries
// the OS reason so an operator can debug (e.g. EACCES = not root).
func TestSuspend_WriteFailure(t *testing.T) {
	orig := powerStatePath
	powerStatePath = "/no/such/sysfs/state"
	defer func() { powerStatePath = orig }()

	err := Suspend("mem", nil)
	if err == nil {
		t.Fatal("expected error when sysfs path is missing")
	}
	if !errors.Is(err, os.ErrNotExist) && !strings.Contains(err.Error(), "no such file") {
		t.Errorf("error = %v; want ENOENT-shaped", err)
	}
}

// TestSetRebootDelay: clamping to [0, 60s].
func TestSetRebootDelay(t *testing.T) {
	orig := rebootDelay
	defer func() { rebootDelay = orig }()

	SetRebootDelay(0)
	if rebootDelay != 0 {
		t.Errorf("SetRebootDelay(0) = %v, want 0", rebootDelay)
	}
	SetRebootDelay(-5)
	if rebootDelay != 0 {
		t.Errorf("SetRebootDelay(negative) = %v, want 0", rebootDelay)
	}
	SetRebootDelay(120e9) // 120s in nanoseconds
	if rebootDelay.Seconds() != 60 {
		t.Errorf("SetRebootDelay(120s) = %v, want 60s clamp", rebootDelay)
	}
	SetRebootDelay(3e9) // 3s
	if rebootDelay.Seconds() != 3 {
		t.Errorf("SetRebootDelay(3s) = %v, want 3s", rebootDelay)
	}
}

// Hybrid sleep is hibernation with /sys/power/disk set to "suspend" for
// the duration: the kernel is asked for "disk", the mode is "suspend"
// while the hook and the write run, and the previous mode comes back.
func TestSuspend_Hybrid(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	disk := filepath.Join(dir, "disk")
	seen := filepath.Join(dir, "seen")
	hook := filepath.Join(dir, "hook")
	for p, v := range map[string]string{
		state: "freeze mem disk\n",
		disk:  "[platform] shutdown reboot suspend\n",
		hook:  "#!/bin/sh\n[ \"$1\" = pre ] && { echo \"$2\"; cat " + disk + "; } > " + seen + "\nexit 0\n",
	} {
		if err := os.WriteFile(p, []byte(v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	origS, origD, origH := powerStatePath, powerDiskPath, sleepHookPaths
	powerStatePath, powerDiskPath, sleepHookPaths = state, disk, []string{hook}
	t.Cleanup(func() { powerStatePath, powerDiskPath, sleepHookPaths = origS, origD, origH })

	if err := Suspend("hybrid", nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(state); string(b) != "disk" {
		t.Errorf("kernel asked for %q, want disk", b)
	}
	if b, _ := os.ReadFile(seen); string(b) != "hybrid-sleep\nsuspend" {
		t.Errorf("during the sleep the hook saw %q, want operation hybrid-sleep and mode suspend", b)
	}
	if b, _ := os.ReadFile(disk); string(b) != "platform" {
		t.Errorf("mode after = %q, want platform restored", b)
	}

	// A kernel without the suspend mode refuses hybrid up front.
	if err := os.WriteFile(disk, []byte("[platform] shutdown\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("freeze mem disk\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Suspend("hybrid", nil); err == nil {
		t.Error("hybrid sleep without a suspend mode was attempted")
	}
	if b, _ := os.ReadFile(state); string(b) != "freeze mem disk\n" {
		t.Errorf("the refused request wrote %q", b)
	}
}
