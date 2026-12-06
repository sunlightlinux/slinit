package main

import "testing"

// Only a value that names a file has a directory to check; a path that
// holds a colon is still a path.
func TestSocketDirToCheck(t *testing.T) {
	for _, tc := range []struct {
		spec, dir string
		ok        bool
	}{
		{"/run/a.sock", "/run", true},
		{"/run/a:b.sock", "/run", true},
		{"fifo:/run/f", "/run", true},
		{"unixgram:/run/d/s", "/run/d", true},
		{"unixpacket:/run/p", "/run", true},
		{"unixgram:@d", "", false},
		{"unix:@a", "", false},
		{"netlink:kobject-uevent 1", "", false},
		{"special:/dev/rfkill", "/dev", true},
		{"special-rw:/var/lib/x/f", "/var/lib/x", true},
		{"tcp:127.0.0.1:80", "", false},
		{"udp6:[::1]:53", "", false},
		{"", "", false},
	} {
		dir, ok := socketDirToCheck(tc.spec)
		if dir != tc.dir || ok != tc.ok {
			t.Errorf("%q: %q %v, want %q %v", tc.spec, dir, ok, tc.dir, tc.ok)
		}
	}
}
