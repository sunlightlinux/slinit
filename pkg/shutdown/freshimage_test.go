package shutdown

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestMapsHoldDeletedFile(t *testing.T) {
	const live = "7f1c2a000000-7f1c2a028000 r--p 00000000 08:03 1311 /usr/lib/libc.so.6\n"
	for name, tc := range map[string]struct {
		maps string
		want bool
	}{
		"nothing deleted": {live + "7ffd1000-7ffd2000 rw-p 00000000 00:00 0 [stack]\n", false},
		"replaced libc":   {live + "7f1c2b000000-7f1c2b028000 r-xp 00028000 08:03 99 /usr/lib/libc.so.6 (deleted)\n", true},
		"replaced binary": {"00400000-00a00000 r-xp 00000000 08:03 77 /usr/bin/slinit (deleted)\n", true},
		"path with space": {"00400000-00a00000 r-xp 00000000 08:03 77 /opt/my dir/lib.so (deleted)\n", true},
		"memfd":           {"7f00-7f01 rw-s 00000000 00:01 5 /memfd:slinit-shutdown (deleted)\n", false},
		"shared memory":   {"7f00-7f01 rw-s 00000000 00:01 5 /SYSV00000000 (deleted)\n7f02-7f03 rw-s 00000000 00:01 6 /dev/zero (deleted)\n", false},
		"anonymous":       {"7f00-7f01 rw-p 00000000 00:00 0 \n", false},
	} {
		if got := mapsHoldDeletedFile([]byte(tc.maps)); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// A binary that was renamed over is seen as stale; the one on disk is not.
func TestStaleImageSeesUnlinkedBinary(t *testing.T) {
	origExe, origMaps := selfExePath, selfMapsPath
	t.Cleanup(func() { selfExePath, selfMapsPath = origExe, origMaps })
	dir := t.TempDir()
	selfMapsPath = filepath.Join(dir, "maps")
	if err := os.WriteFile(selfMapsPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "slinit")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	selfExePath = "/proc/self/fd/" + itoa(int(held.Fd()))
	if staleImage() {
		t.Fatal("a binary still on disk reported stale")
	}
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if !staleImage() {
		t.Fatal("an unlinked binary not reported stale")
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func freshImageHooks(t *testing.T, pid int, stale bool) {
	t.Helper()
	origPid, origStale, origFresh, origExec, origBefore := getpidFunc, staleImageFunc, freshImageFunc, execFunc, beforeFreshImage
	t.Cleanup(func() {
		getpidFunc, staleImageFunc, freshImageFunc, execFunc, beforeFreshImage = origPid, origStale, origFresh, origExec, origBefore
	})
	getpidFunc = func() int { return pid }
	staleImageFunc = func() bool { return stale }
}

// The copy is executed with the state the last part needs, after the
// console has been handed back.
func TestExecFreshImagePassesTheState(t *testing.T) {
	freshImageHooks(t, 1, true)
	origSync, origDelay, origArg := syncEnabled, rebootDelay, rebootArgument.Load()
	t.Cleanup(func() { syncEnabled, rebootDelay = origSync, origDelay; rebootArgument.Store(origArg) })
	syncEnabled, rebootDelay = false, 3*time.Second
	SetRebootArgument("recovery")

	var order []string
	beforeFreshImage = func() { order = append(order, "console") }
	var path string
	var argv []string
	var image []byte
	execFunc = func(p string, a []string, _ []string) error {
		order = append(order, "exec")
		path, argv = p, a
		image, _ = os.ReadFile(p)
		return errors.New("exec refused")
	}

	var out strings.Builder
	l := logging.New(logging.LevelWarn)
	l.SetOutput(&out)
	continueInFreshImage(service.ShutdownReboot, l)

	if strings.Join(order, ",") != "console,exec" {
		t.Fatalf("order = %v, want the console handed back, then the exec", order)
	}
	if !strings.HasPrefix(path, "/proc/self/fd/") || len(argv) != 3 || argv[1] != ResumeArg {
		t.Fatalf("exec(%q, %q)", path, argv)
	}
	self, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	if string(image) != string(self) {
		t.Errorf("the executed file holds %d bytes, not this binary's %d", len(image), len(self))
	}
	var st finalState
	if err := json.Unmarshal([]byte(argv[2]), &st); err != nil {
		t.Fatal(err)
	}
	if st.Type != service.ShutdownReboot || st.Sync || st.RebootDelay != 3*time.Second ||
		st.RebootArg == nil || *st.RebootArg != "recovery" || st.ConsoleLevel != logging.LevelWarn {
		t.Errorf("state = %+v", st)
	}
	if !strings.Contains(out.String(), "Could not continue the shutdown in a fresh image: exec refused") {
		t.Errorf("a failed exec was not reported: %q", out.String())
	}
}

// No exec for an image that holds nothing deleted, nor outside PID 1.
func TestContinueInFreshImageOnlyWhenNeeded(t *testing.T) {
	for name, tc := range map[string]struct {
		pid   int
		stale bool
	}{"clean image": {1, false}, "not PID 1": {4242, true}} {
		freshImageHooks(t, tc.pid, tc.stale)
		freshImageFunc = func(finalState, *logging.Logger) error {
			t.Errorf("%s: a fresh image was executed", name)
			return nil
		}
		l := logging.New(logging.LevelError)
		l.SetOutput(io.Discard)
		continueInFreshImage(service.ShutdownPoweroff, l)
	}
}

func TestResumeRefusesWhatItCannotUse(t *testing.T) {
	freshImageHooks(t, 4242, false)
	if err := Resume(`{"type":4,"sync":true,"console_level":1}`); !errors.Is(err, errNotPID1) {
		t.Errorf("outside PID 1: %v, want errNotPID1", err)
	}
	getpidFunc = func() int { return 1 }
	for _, bad := range []string{"", "{", `{"type":0,"console_level":1}`, `{"type":4,"console_level":99}`} {
		if err := Resume(bad); err == nil {
			t.Errorf("Resume(%q) accepted", bad)
		}
	}
}
