package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A name whose unit is an alias symlink (dbus.service -> dbus-broker.service,
// as the dbus-broker package and systemctl enable make it) is the target
// unit, loaded once under its own name: it used to load a second copy
// of the unit under the alias, without the target's drop-ins.
func TestDirLoaderFollowsSystemdAliasSymlink(t *testing.T) {
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	lib := filepath.Join(root, "lib")
	writeUnit(t, lib, "dbus-broker.service", "[Service]\nExecStart=/usr/bin/dbus-broker-launch\n[Install]\nAlias=dbus.service\n")
	os.MkdirAll(filepath.Join(lib, "dbus-broker.service.d"), 0o755)
	writeUnit(t, filepath.Join(lib, "dbus-broker.service.d"), "x.conf", "[Service]\nRestart=no\n")
	os.MkdirAll(etc, 0o755)
	if err := os.Symlink(filepath.Join(lib, "dbus-broker.service"), filepath.Join(etc, "dbus.service")); err != nil {
		t.Fatal(err)
	}
	writeUnit(t, lib, "pw.service", "[Unit]\nRequires=dbus.service\nAfter=dbus.service\n[Service]\nExecStart=/usr/bin/pw\n")

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{etc, lib})
	set.SetLoader(dl)

	byAlias, err := dl.LoadService("dbus")
	if err != nil {
		t.Fatal(err)
	}
	if byAlias.Name() != "dbus-broker" {
		t.Fatalf("loaded %q, want dbus-broker", byAlias.Name())
	}
	byName, err := dl.LoadService("dbus-broker")
	if err != nil || byName != byAlias {
		t.Fatalf("dbus-broker is another service (%v)", err)
	}
	if set.FindService("dbus", false) != byAlias {
		t.Error("the alias does not find the service")
	}
	pw, err := dl.LoadService("pw")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range pw.Record().Dependencies() {
		if d.To == byAlias {
			found = true
		}
	}
	if !found {
		t.Error("Requires=dbus.service does not reach dbus-broker")
	}
	if len(set.ListServices()) != 2 {
		t.Errorf("%d services loaded, want 2 (no copy under the alias)", len(set.ListServices()))
	}
}

// foo.service and foo are one unit to systemd. Loaded under both names
// the unit became two services, each running its own copy of the daemon.
func TestDirLoaderServiceSuffixIsTheSameService(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	native := filepath.Join(root, "slinit.d")
	writeUnit(t, lib, "sshd.service", "[Service]\nExecStart=/usr/sbin/sshd -D\n")
	writeUnit(t, native, "web", "type = process\ncommand = /bin/web\n")
	// A description that really has the name keeps it.
	writeUnit(t, native, "odd.service", "type = process\ncommand = /bin/odd\n")

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{native})
	dl.SetSystemdDirs([]string{lib})
	set.SetLoader(dl)

	for _, order := range [][2]string{{"sshd.service", "sshd"}, {"web", "web.service"}} {
		first, err := dl.LoadService(order[0])
		if err != nil {
			t.Fatalf("load %s: %v", order[0], err)
		}
		second, err := dl.LoadService(order[1])
		if err != nil {
			t.Fatalf("load %s: %v", order[1], err)
		}
		want := strings.TrimSuffix(order[0], ".service")
		if first != second || first.Name() != want {
			t.Errorf("%s and %s: services %q and %q, want the one service %q", order[0], order[1], first.Name(), second.Name(), want)
		}
		if set.FindService(want+".service", false) != first {
			t.Errorf("%s.service does not find the service", want)
		}
	}
	odd, err := dl.LoadService("odd.service")
	if err != nil || odd.Name() != "odd.service" {
		t.Errorf("a description named odd.service: loaded %v, %v", odd, err)
	}
	if _, err := dl.LoadService("nosuch.service"); err == nil || !errors.Is(err, ErrServiceNotFound) {
		t.Errorf("nosuch.service: %v, want not found", err)
	}
	if n := len(set.ListServices()); n != 3 {
		t.Errorf("%d services loaded, want 3 (sshd, web, odd.service)", n)
	}
}

// The edges of "NAME.service is the service NAME" that review found:
// an instance of a native template asked for with the suffix was the
// instance "22.service", a second service; a second suffix resolved
// (nat.service.service started nat); and Description, which reads a
// description without loading, did not follow the name.
func TestDirLoaderServiceSuffixEdges(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	native := filepath.Join(root, "slinit.d")
	writeUnit(t, lib, "sshd.service", "[Service]\nExecStart=/usr/sbin/sshd -D\n")
	writeUnit(t, native, "nat", "type = process\ncommand = /bin/nat\n")
	writeUnit(t, native, "tp", "type = process\ncommand = /bin/tp $1\n")
	writeUnit(t, lib, "ut@.service", "[Service]\nExecStart=/bin/ut %i\n")
	// A link named NAME.service is a description of that very name.
	if err := os.Symlink("nat", filepath.Join(native, "lnk.service")); err != nil {
		t.Fatal(err)
	}

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{native})
	dl.SetSystemdDirs([]string{lib})
	set.SetLoader(dl)

	// The argument of a native template is its own: tp@22.service is
	// tp with the argument "22.service", as before NAME.service became
	// a name of NAME, and not the instance tp@22.
	a, err := dl.LoadService("tp@22.service")
	if err != nil {
		t.Fatalf("tp@22.service: %v", err)
	}
	b, err := dl.LoadService("tp@22")
	if err != nil {
		t.Fatalf("tp@22: %v", err)
	}
	if a == b || a.Name() != "tp@22.service" || b.Name() != "tp@22" {
		t.Errorf("tp@22.service and tp@22: %q and %q, want two instances of the native template", a.Name(), b.Name())
	}
	if desc, _, err := dl.Description("tp@22.service"); err != nil || len(desc.Command) != 2 || desc.Command[1] != "22.service" {
		t.Errorf("tp@22.service: command %v (%v), want the argument 22.service", desc, err)
	}
	if target, ok := dl.ServiceSuffixTarget("tp@22.service"); ok {
		t.Errorf("ServiceSuffixTarget(tp@22.service) = %q, want none: tp is a native template", target)
	}
	// With no native template of the name, the instance is named as
	// systemd names it (getty@tty1.service is getty@tty1).
	if target, ok := dl.ServiceSuffixTarget("ut@22.service"); !ok || target != "ut@22" {
		t.Errorf("ServiceSuffixTarget(ut@22.service) = %q, %v, want ut@22", target, ok)
	}
	for _, name := range []string{"nat.service.service", "sshd.service.service", "nat.SERVICE", "NAT.service"} {
		if svc, err := dl.LoadService(name); err == nil {
			t.Errorf("%s loaded as %q, want not found", name, svc.Name())
		} else if !errors.Is(err, ErrServiceNotFound) {
			t.Errorf("%s: %v, want not found", name, err)
		}
	}
	if set.FindService("nat", false) != nil {
		t.Error("a name that is no service loaded nat")
	}
	if lnk, err := dl.LoadService("lnk.service"); err != nil || lnk.Name() != "lnk.service" {
		t.Errorf("lnk.service, a file of that name: %v, %v", lnk, err)
	}

	for name, want := range map[string]string{"nat.service": "/bin/nat", "sshd.service": "/usr/sbin/sshd", "tp@7.service": "/bin/tp"} {
		desc, _, err := dl.Description(name)
		if err != nil {
			t.Errorf("Description(%s): %v", name, err)
			continue
		}
		if len(desc.Command) == 0 || desc.Command[0] != want {
			t.Errorf("Description(%s): command %q, want %s", name, desc.Command, want)
		}
	}
	if _, _, err := dl.Description("nosuch.service"); err == nil || !errors.Is(err, ErrServiceNotFound) {
		t.Errorf("Description(nosuch.service): %v, want not found", err)
	}
	if target, ok := dl.ServiceSuffixTarget("nat.service"); !ok || target != "nat" {
		t.Errorf("ServiceSuffixTarget(nat.service) = %q, %v", target, ok)
	}
	if target, ok := dl.ServiceSuffixTarget("lnk.service"); ok {
		t.Errorf("ServiceSuffixTarget(lnk.service) = %q, want none: it is a description", target)
	}
}

// A mask is honoured under either name, loaded or not: `slinitctl mask
// ua.service` wrote the link ua.service, which masked that name only,
// and `start ua`, or a service waiting for ua, started the masked
// service.
func TestDirLoaderMaskByEitherName(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	native := filepath.Join(root, "slinit.d")
	for _, u := range []string{"ua", "ub", "uc"} {
		writeUnit(t, lib, u+".service", "[Service]\nExecStart=/bin/sleep 60\n")
	}
	writeUnit(t, native, "nat", "type = process\ncommand = /bin/nat\n")
	writeUnit(t, native, "puller", "type = internal\nwaits-for: ua\n")
	mask := func(name string) {
		t.Helper()
		if err := os.Symlink(os.DevNull, filepath.Join(native, name)); err != nil {
			t.Fatal(err)
		}
	}
	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{native})
	dl.SetSystemdDirs([]string{lib})
	set.SetLoader(dl)

	// Loaded first, masked after, under the other name.
	uc, err := dl.LoadService("uc.service")
	if err != nil {
		t.Fatal(err)
	}
	if dl.MaskedOnDisk("uc") || dl.MaskedOnDisk("uc.service") {
		t.Error("uc masked before any mask")
	}
	mask("uc.service")
	if !dl.MaskedOnDisk(uc.Name()) || !dl.MaskedOnDisk("uc.service") {
		t.Errorf("uc, masked as uc.service: MaskedOnDisk(uc) = %v, (uc.service) = %v", dl.MaskedOnDisk("uc"), dl.MaskedOnDisk("uc.service"))
	}

	mask("ua.service") // the systemctl habit
	mask("ub")
	for _, name := range []string{"ua", "ua.service", "ub", "ub.service"} {
		if svc, err := dl.LoadService(name); !errors.Is(err, ErrServiceMasked) {
			t.Errorf("%s: loaded %v, %v; want masked", name, svc, err)
		}
		if !dl.MaskedOnDisk(name) {
			t.Errorf("MaskedOnDisk(%s) = false", name)
		}
	}
	// A soft dependency on the masked service is left out, not started.
	if _, err := dl.LoadService("puller"); err != nil {
		t.Fatalf("puller: %v", err)
	}
	if set.FindService("ua", false) != nil {
		t.Error("puller's waits-for loaded ua, masked as ua.service")
	}
	// A real description is not masked by a neighbour's name.
	if dl.MaskedOnDisk("nat") || dl.MaskedOnDisk("nat.service") {
		t.Error("nat is masked by nothing")
	}
}

// A mask of the native service x1.service is that service's, not the
// service x1's: where a real description x1.service exists in any
// directory, x1 and x1.service are two services, and the link
// x1.service -> /dev/null in an earlier directory masked both.
func TestDirLoaderSuffixMaskOfADistinctService(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "etc")
	second := filepath.Join(root, "lib")
	for _, n := range []string{"x1", "x1.service", "x2", "x2.service", "tp", "tp.service"} {
		writeUnit(t, second, n, "type = process\ncommand = /bin/sleep 60\n")
	}
	os.MkdirAll(first, 0o755)
	mask := func(name string) {
		t.Helper()
		if err := os.Symlink(os.DevNull, filepath.Join(first, name)); err != nil {
			t.Fatal(err)
		}
	}
	mask("x1.service")
	mask("tp.service")

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{first, second})
	set.SetLoader(dl)

	for _, name := range []string{"x1", "tp", "tp@a"} {
		if dl.MaskedOnDisk(name) {
			t.Errorf("MaskedOnDisk(%s) = true: the mask is %s.service's, a service of its own", name, name)
		}
		if svc, err := dl.LoadService(name); err != nil || svc.Name() != name {
			t.Errorf("%s: %v, %v; want it loaded", name, svc, err)
		}
	}
	for _, name := range []string{"x1.service", "tp.service"} {
		if !dl.MaskedOnDisk(name) {
			t.Errorf("MaskedOnDisk(%s) = false", name)
		}
		if svc, err := dl.LoadService(name); !errors.Is(err, ErrServiceMasked) {
			t.Errorf("%s: loaded %v, %v; want masked", name, svc, err)
		}
	}
	// Loaded, then the other service is masked.
	x2, err := dl.LoadService("x2")
	if err != nil {
		t.Fatal(err)
	}
	mask("x2.service")
	if dl.MaskedOnDisk(x2.Name()) {
		t.Error("x2, loaded, is masked by the mask of x2.service")
	}
}

// show's FragmentPath is the file the description was read from. It was
// the directory joined with the service name: for a systemd unit, loaded
// from NAME.service as the service NAME, and for an instance of a
// template, a file that does not exist.
func TestShowFragmentPathIsTheFileLoaded(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	native := filepath.Join(root, "slinit.d")
	writeUnit(t, lib, "sshd.service", "[Service]\nExecStart=/usr/sbin/sshd -D\n")
	writeUnit(t, native, "nat", "type = process\ncommand = /bin/nat\n")
	writeUnit(t, native, "tp", "type = process\ncommand = /bin/tp $1\n")

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{native})
	dl.SetSystemdDirs([]string{lib})
	set.SetLoader(dl)

	for name, want := range map[string]string{
		"sshd.service": filepath.Join(lib, "sshd.service"),
		"sshd":         filepath.Join(lib, "sshd.service"),
		"nat":          filepath.Join(native, "nat"),
		"nat.service":  filepath.Join(native, "nat"),
		"tp@a":         filepath.Join(native, "tp"),
	} {
		svc, err := dl.LoadService(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := ""
		for _, line := range strings.Split(service.RenderShow(svc), "\n") {
			if v, ok := strings.CutPrefix(line, "FragmentPath="); ok {
				got = v
			}
		}
		if got != want {
			t.Errorf("show %s: FragmentPath=%s, want %s", name, got, want)
		}
		if _, err := os.Stat(got); err != nil {
			t.Errorf("show %s: FragmentPath names no file: %v", name, err)
		}
	}
}

// A reload that reads the description from another file (a copy put in
// an earlier directory, or a native description that now comes before
// the systemd unit) records that file: show went on naming the one read
// at the first load.
func TestShowFragmentPathFollowsAReload(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	first := filepath.Join(root, "etc")
	second := filepath.Join(root, "usr")
	os.MkdirAll(first, 0o755)
	writeUnit(t, lib, "uni.service", "[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, second, "mv", "type = process\ncommand = /bin/sleep 1\n")

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{first, second})
	dl.SetSystemdDirs([]string{lib})
	set.SetLoader(dl)
	fragment := func(svc service.Service) string {
		for _, line := range strings.Split(service.RenderShow(svc), "\n") {
			if v, ok := strings.CutPrefix(line, "FragmentPath="); ok {
				return v
			}
		}
		return ""
	}
	reload := func(name, want string) {
		t.Helper()
		svc, err := dl.LoadService(name)
		if err != nil {
			t.Fatal(err)
		}
		if svc, err = dl.ReloadService(svc); err != nil {
			t.Fatalf("reload %s: %v", name, err)
		}
		if got := fragment(svc); got != want {
			t.Errorf("show %s after the reload: FragmentPath=%s, want %s", name, got, want)
		}
		if got := svc.Record().ServiceDir(); got != filepath.Dir(want) {
			t.Errorf("%s after the reload: service directory %s, want %s", name, got, filepath.Dir(want))
		}
	}

	reload("mv", filepath.Join(second, "mv"))
	writeUnit(t, first, "mv", "type = process\ncommand = /bin/sleep 2\n") // same type: updated in place
	reload("mv", filepath.Join(first, "mv"))
	os.Remove(filepath.Join(first, "mv"))
	reload("mv", filepath.Join(second, "mv"))
	writeUnit(t, first, "mv", "type = internal\n") // another type: a new record
	reload("mv", filepath.Join(first, "mv"))

	reload("uni", filepath.Join(lib, "uni.service"))
	writeUnit(t, first, "uni", "type = process\ncommand = /bin/sleep 5\n") // now before the unit
	reload("uni", filepath.Join(first, "uni"))
}
