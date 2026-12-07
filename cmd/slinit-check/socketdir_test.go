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

// A fifo: path with a ".." component loads, as it did, and is warned
// about; special: refuses one at load, so it never gets here.
func TestSocketListenDotDot(t *testing.T) {
	for spec, want := range map[string]bool{
		"fifo:/run/../tmp/f": true, "fifo:/run/f": false, "fifo:/run/..f": false,
		"/run/../a.sock": false, "special:/dev/x": false,
	} {
		if got := socketListenDotDot(spec); got != want {
			t.Errorf("%q: %v, want %v", spec, got, want)
		}
	}
}
