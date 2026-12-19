package killsweep

import (
	"fmt"
	"testing"
)

func TestStatNeedsWait(t *testing.T) {
	line := func(comm, state string, flags uint) string {
		return fmt.Sprintf("42 (%s) %s 1 42 42 0 -1 %d 0 0 0", comm, state, flags)
	}
	for _, c := range []struct {
		name, stat string
		want       bool
	}{
		{"running", line("sshd", "S", 0x400100), true},
		{"name with space and paren", line("a) Z (b", "R", 0x400100), true},
		{"uninterruptible", line("sync", "D", 0x400100), true},
		{"kernel thread", line("kworker/0:1", "I", 0x208040), false},
		{"zombie", line("sh", "Z", 0x400100), false},
		{"unparsable", "garbage", true},
		{"short", "42 (sh) S 1", true},
	} {
		if got := statNeedsWait(c.stat); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
