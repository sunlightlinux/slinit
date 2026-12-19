package watchdog

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A watchdog with a fixed timeout refuses WDIOC_SETTIMEOUT. Open used
// to fail on it, so the machine ran with a device that was armed and
// not fed; it goes on with the timeout the driver has.
func TestOpenFixedTimeoutDriver(t *testing.T) {
	oldSet, oldGet := setTimeoutIoctl, getTimeoutIoctl
	t.Cleanup(func() { setTimeoutIoctl, getTimeoutIoctl = oldSet, oldGet })
	setTimeoutIoctl = func(fd, secs int) error { return unix.ENOTTY }
	getTimeoutIoctl = func(fd int) (int, error) { return 16, nil }

	dev := filepath.Join(t.TempDir(), "wd")
	if err := os.WriteFile(dev, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(Config{Device: dev, Timeout: 60 * time.Second})
	if err != nil {
		t.Fatalf("Open on a fixed-timeout driver: %v", err)
	}
	defer f.Close()
	if f.cfg.Timeout != 16*time.Second || f.cfg.Interval > 8*time.Second {
		t.Errorf("timeout %s interval %s, want the driver's 16s fed within it", f.cfg.Timeout, f.cfg.Interval)
	}
}

func TestOpenSetTimeoutOtherErrorStillFails(t *testing.T) {
	oldSet := setTimeoutIoctl
	t.Cleanup(func() { setTimeoutIoctl = oldSet })
	setTimeoutIoctl = func(fd, secs int) error { return unix.EINVAL }
	dev := filepath.Join(t.TempDir(), "wd")
	if err := os.WriteFile(dev, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Config{Device: dev}); err == nil {
		t.Fatal("Open succeeded although the timeout was refused")
	}
}
