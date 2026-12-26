package watchdog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakePretimeout gives the device a pretimeout and a governor file. taken
// maps what is set to what the driver makes of it.
func fakePretimeout(t *testing.T, governor string, taken func(int) (int, error)) (cur *int, file string) {
	t.Helper()
	origSet, origGet, origFile := setPretimeoutIoctl, getPretimeoutIoctl, governorFile
	t.Cleanup(func() { setPretimeoutIoctl, getPretimeoutIoctl, governorFile = origSet, origGet, origFile })
	cur = new(int)
	setPretimeoutIoctl = func(_, secs int) error {
		v, err := taken(secs)
		if err == nil {
			*cur = v
		}
		return err
	}
	getPretimeoutIoctl = func(int) (int, error) { return *cur, nil }
	file = filepath.Join(t.TempDir(), "pretimeout_governor")
	if err := os.WriteFile(file, []byte(governor), 0o600); err != nil {
		t.Fatal(err)
	}
	governorFile = func(*os.File) (string, error) { return file, nil }
	return cur, file
}

func asGiven(secs int) (int, error) { return secs, nil }

func openFake(t *testing.T, cfg Config) (*Feeder, string) {
	t.Helper()
	cfg.Device = filepath.Join(t.TempDir(), "wd")
	if err := os.WriteFile(cfg.Device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { f.Close() })
	return f, cfg.Device
}

// The pings have to be frequent enough for the time before the pretimeout:
// at a third of the whole timeout, 20s of 60, one late ping would run the
// panic governor on a healthy machine with a pretimeout of 45s.
func TestPretimeoutShortensTheInterval(t *testing.T) {
	fakeTimeoutIoctls(t, 3600, nil)
	cur, file := fakePretimeout(t, "noop\n", asGiven)
	f, _ := openFake(t, Config{Timeout: time.Minute, Pretimeout: 45 * time.Second, PretimeoutGovernor: "panic"})
	if f.PretimeoutErr != nil {
		t.Fatal(f.PretimeoutErr)
	}
	if d, g := f.Pretimeout(); d != 45*time.Second || g != "panic" || *cur != 45 {
		t.Errorf("pretimeout %s by %q, device has %d", d, g, *cur)
	}
	if b, _ := os.ReadFile(file); string(b) != "panic" {
		t.Errorf("governor file: %q", b)
	}
	if f.Interval() != 5*time.Second {
		t.Errorf("interval %s, want 5s", f.Interval())
	}
}

// Whatever keeps the pretimeout from working, the watchdog itself is armed,
// at its own pace, and it is said why.
func TestPretimeoutNotInForce(t *testing.T) {
	for _, c := range []struct {
		name, governor string
		pre            time.Duration
		taken          func(int) (int, error)
		want           string
	}{
		{"as long as the timeout", "noop", time.Minute, asGiven, "must be shorter"},
		{"no governor", "\n", 10 * time.Second, asGiven, "no pretimeout governor"},
		{"no support", "noop", 10 * time.Second, func(int) (int, error) { return 0, unix.EOPNOTSUPP }, "the device has none"},
		{"refused", "noop", 10 * time.Second, func(int) (int, error) { return 0, unix.EINVAL }, "invalid argument"},
		{"not taken", "noop", 10 * time.Second, func(int) (int, error) { return 0, nil }, "did not take it"},
		{"rounded past the timeout", "noop", 10 * time.Second, func(s int) (int, error) { return s * 6, nil }, "made it 1m0s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeTimeoutIoctls(t, 3600, nil)
			cur, _ := fakePretimeout(t, c.governor, c.taken)
			f, dev := openFake(t, Config{Timeout: time.Minute, Pretimeout: c.pre})
			if f.PretimeoutErr == nil || !strings.Contains(f.PretimeoutErr.Error(), c.want) {
				t.Errorf("PretimeoutErr = %v, want %q", f.PretimeoutErr, c.want)
			}
			if d, _ := f.Pretimeout(); d != 0 || *cur != 0 {
				t.Errorf("pretimeout %s, device has %d", d, *cur)
			}
			if f.Interval() != 20*time.Second {
				t.Errorf("interval %s, want 20s", f.Interval())
			}
			if lastByte(t, dev) != keepAliveByte {
				t.Error("the device is not armed")
			}
		})
	}
}

// Neither the shutdown nor whoever opens the device next has it.
func TestPretimeoutEndsWithTheFeeding(t *testing.T) {
	for name, end := range map[string]func(*Feeder) error{
		"close":    (*Feeder).Close,
		"handover": func(f *Feeder) error { _, err := f.Handover(10 * time.Minute); return err },
	} {
		fakeTimeoutIoctls(t, 3600, nil)
		cur, _ := fakePretimeout(t, "panic", asGiven)
		f, _ := openFake(t, Config{Timeout: time.Minute, Pretimeout: 10 * time.Second})
		if *cur != 10 {
			t.Fatalf("%s: device has %d", name, *cur)
		}
		if err := end(f); err != nil {
			t.Fatal(err)
		}
		if *cur != 0 {
			t.Errorf("%s: the pretimeout is still %ds", name, *cur)
		}
	}
}

// The governor of a real device is in sysfs; a plain file has none.
func TestGovernorFileOfAPlainFile(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if p, err := governorFile(f); err != nil || p != "/sys/dev/char/1:3/pretimeout_governor" {
		t.Errorf("/dev/null: %q, %v", p, err)
	}
	fakeTimeoutIoctls(t, 3600, nil)
	w, _ := openFake(t, Config{Timeout: time.Minute, Pretimeout: time.Second})
	if w.PretimeoutErr == nil || !strings.Contains(w.PretimeoutErr.Error(), "not a character device") {
		t.Errorf("PretimeoutErr = %v", w.PretimeoutErr)
	}
}
