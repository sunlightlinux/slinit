package autofs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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
}

func TestPrepareMount(t *testing.T) {
	old := lookupHost
	defer func() { lookupHost = old }()
	lookupHost = func(_ context.Context, host string) ([]string, error) {
		if host == "nas" {
			return []string{"192.0.2.7", "2001:db8::7"}, nil
		}
		return nil, errors.New("not known")
	}
	for _, c := range []struct {
		source, options string
		want            []string
	}{
		{"nas:/x", "", []string{"addr=192.0.2.7", "addr=2001:db8::7"}},
		{"nas:/x", "ro,vers=4.2", []string{"ro,vers=4.2,addr=192.0.2.7", "ro,vers=4.2,addr=2001:db8::7"}},
		{"192.0.2.1:/x", "", []string{"addr=192.0.2.1"}},
		{"[2001:db8::1]:/x", "", []string{"addr=2001:db8::1"}},
		{"gone:/x", "addr=192.0.2.9", []string{"addr=192.0.2.9"}},
		{"/srv/x", "bind", []string{"bind"}},
	} {
		if src, got, err := prepareMount(c.source, "nfs", c.options); src != c.source || !slices.Equal(got, c.want) || err != nil {
			t.Errorf("%s %q: %s, %q, %v, want %q", c.source, c.options, src, got, err, c.want)
		}
	}
	for _, source := range []string{"gone:/x", "/dev/sda1", ":/x"} {
		if _, _, err := prepareMount(source, "nfs", "ro"); err == nil || !strings.Contains(err.Error(), "NFS") {
			t.Errorf("%s: %v", source, err)
		}
	}
	if _, _, err := prepareMount("LABEL=", "ext4", ""); err == nil {
		t.Error("a source that names nothing was accepted")
	}
}

// A reload closed the mount point while the server's address was looked up:
// the file system was then mounted on the directory below it, or on the
// mount point set up in its place.
func TestNoMountOnceClosed(t *testing.T) {
	old := lookupHost
	defer func() { lookupHost = old }()
	k := newFakeKernel(t)
	am := testMount(t, TypeDirect)
	am.unit.What, am.unit.Type = "nas:/x", "nfs"
	mounts := 0
	k.mount = func(string) error { mounts++; return unix.ETIMEDOUT }
	closeAt := 0 // the call of mount(2), or the lookup, that it is closed in
	lookupHost = func(context.Context, string) ([]string, error) {
		if closeAt == 0 {
			am.mounted = nil
		}
		return []string{"192.0.2.7", "192.0.2.8"}, nil
	}
	quiet.HandleMissing(am, packet(PktTypeMissingDirect, 1, "x"))
	if mounts != 0 {
		t.Errorf("%d mounts after the mount point was closed", mounts)
	}

	// Between two addresses.
	am.mounted, closeAt = map[string]time.Time{}, 1
	k.mount = func(string) error { mounts++; am.mounted = nil; return unix.ETIMEDOUT }
	quiet.HandleMissing(am, packet(PktTypeMissingDirect, 2, "x"))
	if mounts != 1 {
		t.Errorf("%d mounts, want one", mounts)
	}

	// The second address is tried when the first does not answer.
	am.mounted, mounts = map[string]time.Time{}, 0
	k.mount = func(string) error {
		if mounts++; mounts == 1 {
			return unix.ETIMEDOUT
		}
		return nil
	}
	quiet.HandleMissing(am, packet(PktTypeMissingDirect, 3, "x"))
	if got := k.answer(3); mounts != 2 || !slices.Equal(got, []string{"ready"}) {
		t.Errorf("%d mounts, answered %q", mounts, got)
	}
}
