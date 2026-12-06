package rng

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// TestMain fixes the umask: the tests make seed directories that Run
// refuses when group or others can write to them, so their mode must
// not depend on the umask of whoever runs the suite. A Jenkins agent
// has 002.
func TestMain(m *testing.M) {
	unix.Umask(0o022)
	os.Exit(m.Run())
}
