package shutdown

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// TestMain keeps every test off the host's system-sleep and
// system-shutdown directories: a test that suspends or shuts down
// through the mocks would otherwise run the scripts a systemd host has
// installed there (mdadm.shutdown on this one).
func TestMain(m *testing.M) {
	// The tests make directories the code under test then refuses when
	// group or others can write to them, so their mode must not depend
	// on the umask of whoever runs the suite: a Jenkins agent has 002.
	unix.Umask(0o022)
	sleepHookDirs = nil
	shutdownHookDirs = nil
	// The tests' hook files are the test user's, not root's.
	hookFileTrusted = func(string, os.FileInfo) bool { return true }
	dirTrusted = func(os.FileInfo) bool { return true }
	linkTrusted = func(os.FileInfo) bool { return true }
	// Temporary directories may be on a nosuid /tmp; the filesystem
	// checks have tests of their own (realFsStat).
	fsStat = func(string) (unix.Statfs_t, error) { return unix.Statfs_t{}, nil }
	os.Exit(m.Run())
}
