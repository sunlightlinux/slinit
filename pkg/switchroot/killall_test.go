package switchroot

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"golang.org/x/sys/unix"
)

// An mdmon or iscsid the initramfs started for the new root was killed
// with the rest, right before that root was switched to.
func TestKillAllSparesTheNewRootsStorageDaemons(t *testing.T) {
	orig := sweep
	t.Cleanup(func() { sweep = orig })
	sweep.Proc = t.TempDir()
	var calls []string
	sweep.Kill = func(pid int, sig syscall.Signal) error {
		calls = append(calls, fmt.Sprintf("%d:%d", pid, sig))
		return nil
	}
	for pid, argv0 := range map[int]string{1: "/init", 20: "@sbin/mdmon", 30: "udevd"} {
		dir := filepath.Join(sweep.Proc, strconv.Itoa(pid))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{
			"cmdline": argv0 + "\x00",
			"status":  "Uid:\t0\t0\t0\t0\n",
			"stat":    fmt.Sprintf("%d (x) S 1 1 1 0 -1 4194560 0 0 0", pid),
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	killAllFunc(unix.SIGKILL, logging.New(logging.LevelError))
	if want := []string{"30:9"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("signals %v, want %v", calls, want)
	}
}
