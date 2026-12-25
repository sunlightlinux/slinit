package autofs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveSource(t *testing.T) {
	old := diskDir
	defer func() { diskDir = old }()
	diskDir = t.TempDir()
	for _, l := range []string{"by-uuid/0a1b-lower", "by-uuid/AB12-CD34", "by-label/data", `by-label/my\x20disk\x2f1`, "by-label/é", "by-partuuid/77aa-01", "by-partlabel/root"} {
		p := filepath.Join(diskDir, l)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for source, want := range map[string]string{
		"UUID=0a1b-lower":  "by-uuid/0a1b-lower",
		"UUID=0A1B-LOWER":  "by-uuid/0a1b-lower",
		"UUID=ab12-cd34":   "by-uuid/AB12-CD34",
		`UUID="AB12-CD34"`: "by-uuid/AB12-CD34",
		"LABEL=data":       "by-label/data",
		"LABEL=my disk/1":  `by-label/my\x20disk\x2f1`,
		"LABEL=é":          "by-label/é",
		"PARTUUID=77AA-01": "by-partuuid/77aa-01",
		"PARTLABEL=root":   "by-partlabel/root",
		"LABEL=DATA":       "",
		"UUID=":            "",
		"UUID=none-such":   "",
		"LABEL=../by-uuid": "",
	} {
		got, err := resolveSource(source)
		if want == "" {
			if err == nil || !strings.Contains(err.Error(), source) {
				t.Errorf("%s: %q, %v, want an error that names it", source, got, err)
			}
		} else if err != nil || got != filepath.Join(diskDir, want) {
			t.Errorf("%s: %q, %v, want %s", source, got, err, want)
		}
	}
	for _, source := range []string{"/dev/sda1", "tmpfs", "server:/x=y", "a=b"} {
		if got, err := resolveSource(source); got != source || err != nil {
			t.Errorf("%s: %q, %v", source, got, err)
		}
	}
	// Refused before mount(2) is called.
	if err := mountWithOptions("UUID=none-such", "/nonexistent", "ext4", ""); err == nil || !strings.Contains(err.Error(), "no such device") {
		t.Errorf("mount: %v", err)
	}
}

func TestNFSData(t *testing.T) {
	old := lookupHost
	defer func() { lookupHost = old }()
	lookupHost = func(_ context.Context, host string) ([]string, error) {
		if host == "nas" {
			return []string{"192.0.2.7", "192.0.2.8"}, nil
		}
		return nil, errors.New("not known")
	}
	for _, c := range []struct{ source, data, want string }{
		{"nas:/x", "", "addr=192.0.2.7"},
		{"nas:/x", "vers=4.2,soft", "vers=4.2,soft,addr=192.0.2.7"},
		{"192.0.2.1:/x", "", "addr=192.0.2.1"},
		{"[2001:db8::1]:/x", "", "addr=2001:db8::1"},
		{"gone:/x", "addr=192.0.2.9", "addr=192.0.2.9"},
	} {
		if got, err := nfsData(c.source, c.data); got != c.want || err != nil {
			t.Errorf("%s %q: %q, %v, want %q", c.source, c.data, got, err, c.want)
		}
	}
	for _, source := range []string{"gone:/x", "/dev/sda1", ":/x"} {
		// Through the mount, which must not reach mount(2).
		err := mountWithOptions(source, "/nonexistent", "nfs", "ro")
		if err == nil || !strings.Contains(err.Error(), "NFS") {
			t.Errorf("%s: %v", source, err)
		}
	}
}
