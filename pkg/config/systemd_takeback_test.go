package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A confining line slinit cannot apply refuses the unit, but not once a
// later line, a drop-in's for one, has reset or replaced it: the unit then
// no longer asks for it, and the drop-in is how an administrator repairs
// a unit that a package installed.
func TestSystemdRefusedLineTakenBack(t *testing.T) {
	load := func(lines string) (*ServiceDescription, error) {
		path := filepath.Join(t.TempDir(), "u.service")
		if err := os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\n"+lines), 0o644); err != nil {
			t.Fatal(err)
		}
		return SystemdUnitToServiceDescription(path, "u")
	}
	for _, tc := range []struct{ bad, after string }{
		{"IOUringFilter=read nosuchop", "IOUringFilter="},
		{"IOUringFilter=read nosuchop", "IOUringFilter=\nIOUringFilter=read"},
		{"SystemCallErrorNumber=ENOSUCH", "SystemCallErrorNumber="},
		{"SystemCallErrorNumber=ENOSUCH", "SystemCallErrorNumber=EPERM"},
		{"DeviceAllow=nosuch rw", "DeviceAllow="},
		{"DevicePolicy=nosuch", "DevicePolicy=closed"},
		{"IPAddressDeny=nosuch", "IPAddressDeny="},
		{"SocketBindDeny=nosuch:port", "SocketBindDeny="},
		{"TemporaryFileSystem=/", "TemporaryFileSystem="},
		{"BindReadOnlyPaths=/mnt:/", "BindReadOnlyPaths="},
		{"BindPaths=/mnt:/", "BindPaths="},
		{"InaccessiblePaths=/", "InaccessiblePaths="},
		{"InaccessibleDirectories=/", "InaccessiblePaths="},
	} {
		if _, err := load(tc.bad + "\n"); err == nil {
			t.Errorf("%s alone was accepted", tc.bad)
		}
		if _, err := load(tc.bad + "\n" + tc.after + "\n"); err != nil {
			t.Errorf("%s, then %q: %v", tc.bad, tc.after, err)
		}
		// The other way round it counts.
		if _, err := load(tc.after + "\n" + tc.bad + "\n"); err == nil {
			t.Errorf("%q, then %s: accepted", tc.after, tc.bad)
		}
	}
	// One that a later line only adds to, or that systemd ignores when
	// empty, still refuses the unit; so does one of another directive.
	for _, lines := range []string{
		"IOUringFilter=nosuchop\nIOUringFilter=read\n",
		"IPAddressDeny=nosuch\nIPAddressDeny=10.0.0.0/8\n",
		"DevicePolicy=nosuch\nDevicePolicy=\n",
		"DeviceAllow=nosuch rw\nIPAddressDeny=\n",
	} {
		if _, err := load(lines); err == nil {
			t.Errorf("%q was accepted", lines)
		}
	}
	if d, err := load("SystemCallErrorNumber=ENOSUCH\nSystemCallErrorNumber=EPERM\n"); err == nil && d.SystemCallErrorNumber != "EPERM" {
		t.Errorf("SystemCallErrorNumber %q, want EPERM", d.SystemCallErrorNumber)
	}
}

// A User= or Group= that expands to nothing is no name: the service does not
// run as root for it. An empty one is no setting.
func TestSystemdUserExpandsToNothing(t *testing.T) {
	for lines, ok := range map[string]bool{
		"User=%i\n":               false,
		"User=daemon\nUser=%i\n":  false,
		"User=daemon\nGroup=%i\n": false,
		"User=\n":                 true,
	} {
		path := filepath.Join(t.TempDir(), "u.service")
		if err := os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\n"+lines), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := SystemdUnitToServiceDescription(path, "u"); (err == nil) != ok {
			t.Errorf("%q: %v, want loaded %t", lines, err, ok)
		}
	}
}
