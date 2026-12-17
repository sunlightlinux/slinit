package process

import (
	"os"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

// Descriptors the test run itself was started with (GitHub's runner leaves
// pipes open) are not for the commands the tests start, some of which list
// theirs. Only those: one slinit leaves open still shows.
func TestMain(m *testing.M) {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		panic(err)
	}
	for _, e := range ents {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			unix.CloseOnExec(fd)
		}
	}
	os.Exit(m.Run())
}
