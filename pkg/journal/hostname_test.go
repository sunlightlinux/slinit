package journal

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The name was read once, at the start: events kept the old one for as long
// as the daemon ran. Run again in a UTS namespace of its own to change it.
func TestWatchHostname(t *testing.T) {
	if os.Getenv("SLINIT_TEST_UTS") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWatchHostname$", "-test.v")
		cmd.Env = append(os.Environ(), "SLINIT_TEST_UTS=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWUTS,
			UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
		}
		out, err := cmd.CombinedOutput()
		if cmd.Process == nil || strings.Contains(string(out), "SKIP") {
			t.Skipf("no namespace to change a hostname in: %v\n%s", err, out)
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	if err := unix.Sethostname([]byte("first")); err != nil {
		t.Skipf("sethostname: %v", err)
	}
	resetIDsForTest()
	defer resetIDsForTest()
	idCache.hostname, idCache.initDone = "(none)", true
	RefreshHostname()
	if h := Hostname(); h != "first" {
		t.Fatalf("hostname %q, want first", h)
	}
	done := make(chan error, 1)
	go func() { done <- WatchHostname() }()
	// Many, each after the one before was seen: some were lost.
	for i := range 100 {
		want := fmt.Sprintf("name%d", i)
		if err := unix.Sethostname([]byte(want)); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); Hostname() != want; time.Sleep(time.Millisecond) {
			select {
			case err := <-done:
				t.Fatalf("the watch ended: %v", err)
			default:
			}
			if time.Now().After(end) {
				t.Fatalf("hostname %q, want %q", Hostname(), want)
			}
		}
	}
}
