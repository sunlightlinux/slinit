package watchdog

import (
	"runtime"
	"testing"
)

// The ioctl numbers are those the kernel's headers make of _IOR('W', 7, int)
// and so on for this architecture. mips, ppc64 and sparc64 have three bits for
// the direction, not two (arch/*/include/uapi/asm/ioctl.h), so that "read" is
// another bit there: with the number of the others the driver's own timeout
// could not be read, and one shorter than asked for was not noticed.
func TestIoctlNumbers(t *testing.T) {
	read, readWrite := uint(2)<<30, uint(3)<<30
	switch runtime.GOARCH {
	case "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le", "sparc64":
		read, readWrite = 2<<29, 6<<29
	}
	const intW = 4<<16 | 'W'<<8
	for _, c := range []struct {
		name      string
		got, want uint
	}{
		{"WDIOC_SETTIMEOUT", wdiocSetTimeout, readWrite | intW | 6},
		{"WDIOC_GETTIMEOUT", wdiocGetTimeout, read | intW | 7},
		{"WDIOC_SETPRETIMEOUT", wdiocSetPretimeout, readWrite | intW | 8},
		{"WDIOC_GETPRETIMEOUT", wdiocGetPretimeout, read | intW | 9},
	} {
		if c.got != c.want {
			t.Errorf("%s = %#x, want %#x", c.name, c.got, c.want)
		}
	}
}
