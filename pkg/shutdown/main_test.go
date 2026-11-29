package shutdown

import (
	"os"
	"testing"
)

// TestMain keeps every test off the host's system-sleep and
// system-shutdown directories: a test that suspends or shuts down
// through the mocks would otherwise run the scripts a systemd host has
// installed there (mdadm.shutdown on this one).
func TestMain(m *testing.M) {
	sleepHookDirs = nil
	shutdownHookDirs = nil
	os.Exit(m.Run())
}
