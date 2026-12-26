package watchdog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Seams for the tests: there is no device, and no sysfs entry for it.
var (
	setPretimeoutIoctl = func(fd, secs int) error {
		return unix.IoctlSetPointerInt(fd, wdiocSetPretimeout, secs)
	}
	getPretimeoutIoctl = func(fd int) (int, error) {
		return unix.IoctlGetInt(fd, wdiocGetPretimeout)
	}
	governorFile = func(f *os.File) (string, error) {
		var st unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &st); err != nil {
			return "", err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFCHR {
			return "", errors.New("not a character device")
		}
		return fmt.Sprintf("/sys/dev/char/%d:%d/pretimeout_governor", unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev))), nil
	}
)

// setPretimeout programs the pretimeout and its governor, and makes the
// pings frequent enough for the shorter time there is before it. Without a
// governor the kernel would do nothing at the pretimeout, so it is not set.
func (f *Feeder) setPretimeout() error {
	want := f.cfg.Pretimeout
	f.cfg.Pretimeout = 0 // what is in force, from here on
	if want <= 0 {
		return nil
	}
	secs := max(int(want.Round(time.Second).Seconds()), 1)
	if d := time.Duration(secs) * time.Second; d >= f.cfg.Timeout {
		return fmt.Errorf("watchdog pretimeout (%s) must be shorter than the timeout (%s)", d, f.cfg.Timeout)
	}
	file, err := governorFile(f.file)
	if err != nil {
		return fmt.Errorf("watchdog pretimeout governor: %w", err)
	}
	if g := f.cfg.PretimeoutGovernor; g != "" {
		if err := os.WriteFile(file, []byte(g), 0); err != nil {
			avail, _ := os.ReadFile(filepath.Join(filepath.Dir(file), "pretimeout_available_governors"))
			return fmt.Errorf("watchdog pretimeout governor %q: %w (available: %s)", g, err, strings.Join(strings.Fields(string(avail)), " "))
		}
	}
	cur, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("watchdog pretimeout governor: %w", err)
	}
	if f.cfg.PretimeoutGovernor = strings.TrimSpace(string(cur)); f.cfg.PretimeoutGovernor == "" {
		return errors.New("watchdog pretimeout: the kernel has no pretimeout governor loaded")
	}
	if err := setPretimeoutIoctl(int(f.file.Fd()), secs); err != nil {
		if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTTY) {
			return errors.New("watchdog pretimeout: the device has none")
		}
		return fmt.Errorf("set watchdog pretimeout: %w", err)
	}
	if got, err := getPretimeoutIoctl(int(f.file.Fd())); err == nil {
		secs = got // the driver may round it, and a 0 is one it did not take
	}
	if secs <= 0 {
		return errors.New("watchdog pretimeout: the device did not take it")
	}
	f.cfg.Pretimeout = time.Duration(secs) * time.Second
	// A driver that rounded it up to the timeout or past it leaves no time
	// at all: no pings would be frequent enough.
	if f.cfg.Pretimeout >= f.cfg.Timeout {
		d := f.cfg.Pretimeout
		f.clearPretimeout()
		return fmt.Errorf("watchdog pretimeout: the device made it %s, with a timeout of %s", d, f.cfg.Timeout)
	}
	f.cfg.Interval = min(f.cfg.Interval, (f.cfg.Timeout-f.cfg.Pretimeout)/DefaultIntervalDivisor)
	return nil
}

// clearPretimeout switches the pretimeout off, if there is one.
func (f *Feeder) clearPretimeout() {
	if f.cfg.Pretimeout > 0 {
		_ = setPretimeoutIoctl(int(f.file.Fd()), 0)
		f.cfg.Pretimeout = 0
	}
}

// Pretimeout returns how long before the timeout the kernel is told, zero
// for not at all, and by which governor.
func (f *Feeder) Pretimeout() (time.Duration, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg.Pretimeout, f.cfg.PretimeoutGovernor
}
