package config

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A script on a disk that does not answer leaves the shell that reads it
// stuck in the kernel. The load of the service, and what waits for the
// loader, waited with it for good.
func TestOpenRCDependParseNoKillEnds(t *testing.T) {
	run, grace := runDependParse, dependParseGrace
	hold := make(chan struct{})
	defer func() { close(hold); runDependParse, dependParseGrace = run, grace }()
	runDependParse = func(*exec.Cmd) error { <-hold; return nil }
	dependParseGrace = time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, err := ParseOpenRCDepend(filepath.Join(t.TempDir(), "x"))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, process.ErrUnkillable) {
			t.Errorf("%v, want ErrUnkillable", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting for the shell past its time limit")
	}
}
