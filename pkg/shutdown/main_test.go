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
	// The tests' hook files are the test user's, not root's.
	hookFileTrusted = func(string, os.FileInfo) bool { return true }
	dirTrusted = func(os.FileInfo) bool { return true }
	linkTrusted = func(os.FileInfo) bool { return true }
	os.Exit(m.Run())
}
