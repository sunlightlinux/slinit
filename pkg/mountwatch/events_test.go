package mountwatch

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Every change of the mount table reaches the loop by itself, with no
// re-read to make up for one that did not, also while the Go runtime polls
// for other goroutines.
func TestEveryMountIsReported(t *testing.T) {
	const env = "SLINIT_TEST_MOUNTS"
	if os.Getenv(env) == "" {
		cmd := exec.Command("unshare", "-rm", os.Args[0], "-test.run=^TestEveryMountIsReported$", "-test.v")
		cmd.Env = append(os.Environ(), env+"=1")
		out, err := cmd.CombinedOutput()
		if strings.Contains(string(out), "cannot mount") || err != nil && !strings.Contains(string(out), "RUN") {
			t.Skipf("no mount namespace of our own: %v", err)
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	rereadInterval = time.Hour
	stop := make(chan struct{})
	defer close(stop)
	for range 4 { // keep the runtime's poller busy
		go func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(200 * time.Microsecond):
				}
			}
		}()
	}
	dir := t.TempDir()
	if err := unix.Mount("t", dir, "tmpfs", 0, ""); err != nil {
		t.Skipf("cannot mount: %v", err)
	}
	unix.Unmount(dir, 0)
	w, err := New(testLogger{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	fired := make(chan struct{}, 1)
	if err := w.Add(dir, "svc", func() { fired <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	gone := func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.known[dir] == nil
	}
	for i := range 15 {
		if err := unix.Mount("t", dir, "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		select {
		case <-fired:
		case <-time.After(10 * time.Second):
			t.Fatalf("mount %d was not noticed", i)
		}
		if err := unix.Unmount(dir, 0); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(10 * time.Second); !gone(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("unmount %d was not noticed", i)
			}
		}
	}
}

// Close does not wait for the next change or re-read.
func TestCloseWakesTheLoop(t *testing.T) {
	old := rereadInterval
	rereadInterval = time.Hour
	w, err := New(testLogger{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Add("/not/mounted", "svc", func() {}); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() { w.Close(); w.Close(); close(closed) }()
	select {
	case <-closed:
		rereadInterval = old
	case <-time.After(20 * time.Second):
		t.Fatal("Close hangs")
	}
}
