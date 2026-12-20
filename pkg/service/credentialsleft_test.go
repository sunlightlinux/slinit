package service

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// A reload that takes the credentials out of a running service leaves what
// its process was started with in place; the stop still removes it.
func TestCredentialsRemovedAfterReload(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts over /run: only in a namespace of its own")
	}
	if err := syscall.Mount("tmpfs", "/run", "tmpfs", 0, ""); err != nil {
		t.Skipf("mount tmpfs on /run: %v", err)
	}
	set, _ := newTestSet()
	svc := NewProcessService(set, "creds")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.Record().SetCredentials([]process.CredentialSource{{Name: "key", Value: "secret"}})
	set.AddService(svc)
	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 10*time.Second); got != StateStarted {
		t.Fatalf("state %v, want STARTED", got)
	}
	key := filepath.Join(process.CredentialsDir("creds"), "key")
	if _, err := os.Stat(key); err != nil {
		t.Fatal(err)
	}
	set.queueMu.Lock()
	svc.Record().SetCredentials(nil)
	set.queueMu.Unlock()
	if _, err := os.Stat(key); err != nil {
		t.Errorf("gone under the running process: %v", err)
	}
	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
		t.Fatalf("state %v, want STOPPED", got)
	}
	if _, err := os.Stat(key); !os.IsNotExist(err) {
		t.Errorf("the credential is still there after the stop: %v", err)
	}
}
