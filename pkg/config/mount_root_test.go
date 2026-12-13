package config

import (
	"bytes"
	"strings"
	"testing"
)

// A bind or a tmpfs on "/" does not replace the service's root: it
// stacks a mount there that absolute paths pass under and ".."
// reaches, a writable way around protect-system=strict. Refused at
// load, so slinit-check reports it too.
func TestMountOnRootRefusedAtLoad(t *testing.T) {
	for _, line := range []string{
		"bind-paths = /srv/data:/",
		"bind-paths = /",
		"bind-paths = /srv/data://",
		"bind-read-only-paths = /srv/data:/",
		"bind-read-only-paths = /srv/data:/.",
		"temporary-filesystem = /",
		"temporary-filesystem = /:ro",
		"temporary-filesystem = //:size=1m",
		"temporary-filesystem = /.",
		"inaccessible-paths = /",
		"inaccessible-paths = /home //",
	} {
		_, err := parseServiceContent("type = process\ncommand = /bin/true\n"+line+"\n", "rootmount")
		if err == nil || !strings.Contains(err.Error(), "root directory") {
			t.Errorf("%s: %v; want it refused, naming the root directory", line, err)
		}
	}
	// What must still load: the root as a bind's source, and the
	// settings that change the root's flags in place.
	for _, line := range []string{
		"bind-read-only-paths = /:/mnt/host",
		"read-only-paths = /",
		"read-write-paths = /",
		"temporary-filesystem = /var:ro",
		"inaccessible-paths = /home",
	} {
		if _, err := parseServiceContent("type = process\ncommand = /bin/true\n"+line+"\n", "rootmount"); err != nil {
			t.Errorf("%s: %v; want it to load", line, err)
		}
	}
}

// The same from a systemd unit: the conversion fails, saying which
// directive, where it used to produce a file that mounted on the root.
func TestSystemdMountOnRootRefused(t *testing.T) {
	secConvert := func(t *testing.T, body string) (string, []SystemdWarning, error) {
		t.Helper()
		p := writeUnit(t, t.TempDir(), "sec.service", "[Service]\nExecStart=/bin/sleep 1\n"+body)
		cfg, warns, err := ConvertSystemdUnit(p)
		if err != nil {
			return "", nil, err
		}
		var b bytes.Buffer
		EmitSlinitFile(&b, cfg)
		return b.String(), warns, nil
	}
	for _, body := range []string{
		"TemporaryFileSystem=/:ro\nBindReadOnlyPaths=/usr\n",
		"BindReadOnlyPaths=/srv/data:/\n",
	} {
		out, _, err := secConvert(t, body)
		if err == nil || !strings.Contains(err.Error(), "root directory") {
			t.Errorf("%q: err %v; want the unit refused, naming the root directory\n%s", body, err, out)
		}
	}
	out, _, err := secConvert(t, "TemporaryFileSystem=/var:ro\nBindReadOnlyPaths=/:/mnt/host\n")
	if err != nil || !strings.Contains(out, "temporary-filesystem = /var:ro") || !strings.Contains(out, "/:/mnt/host") {
		t.Errorf("a tmpfs on /var and the root as a bind source: err %v\n%s", err, out)
	}
}
