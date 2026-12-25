package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// loadInSet loads name from a fresh directory with files, in a set whose
// shared default cgroup (--cgroup-path) is shared ("" for none).
func loadInSet(t *testing.T, shared string, files map[string]string, name string) (service.Service, *service.ServiceSet) {
	t.Helper()
	dir := t.TempDir()
	ss := service.NewServiceSet(sliceTestLogger{})
	ss.SetDefaultCgroupPath(shared)
	loader := NewDirLoader(ss, []string{dir})
	loader.SetSystemdDirs([]string{dir})
	ss.SetLoader(loader)
	for f, content := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := loader.LoadService(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return svc, ss
}

func hasSetting(p process.ExecParams, file string) bool {
	for _, s := range p.CgroupSettings {
		if s.File == file {
			return true
		}
	}
	return false
}

// A native service with a resource setting and neither slice nor cgroup
// has no cgroup of its own: with --cgroup-path its memory.max is handed
// to the daemon's shared cgroup, the one every other such service runs
// in, so it caps them all together; without, there is no cgroup to
// write it to and it is not applied. Unchanged: the loader says so.
func TestNativeResourceSettingWithoutOwnCgroup(t *testing.T) {
	for _, shared := range []string{"/sys/fs/cgroup/slinit", ""} {
		var got []string
		old := OnIgnoredSetting
		OnIgnoredSetting = func(svc, setting, value, reason string) {
			got = append(got, svc+": "+setting+" = "+value+": "+reason)
		}
		svc, _ := loadInSet(t, shared, map[string]string{
			"capped": "type = process\ncommand = /bin/app\ncgroup-memory-max = 64M\n",
		}, "capped")
		OnIgnoredSetting = old

		var p process.ExecParams
		svc.Record().ApplyProcessAttrs(&p)
		if p.CgroupPath != shared || !hasSetting(p, "memory.max") || svc.Record().OwnCgroupPath() != "" {
			t.Errorf("--cgroup-path=%q: CgroupPath=%q settings=%v own=%q", shared, p.CgroupPath, p.CgroupSettings,
				svc.Record().OwnCgroupPath())
		}
		want := "no cgroup to write it to"
		if shared != "" {
			want = "shared default cgroup " + shared
		}
		if len(got) != 1 || !strings.Contains(got[0], "capped: memory.max = 64M") || !strings.Contains(got[0], want) {
			t.Errorf("--cgroup-path=%q: warnings %q; want one naming %q", shared, got, want)
		}
	}
	// With a cgroup of its own, or no resource setting, nothing is said.
	for _, content := range []string{
		"type = process\ncommand = /bin/app\ncgroup-memory-max = 64M\nslice = apps.slice\n",
		"type = process\ncommand = /bin/app\ncgroup-memory-max = 64M\ncgroup = /sys/fs/cgroup/capped\n",
		"type = process\ncommand = /bin/app\n",
	} {
		var got []string
		old := OnIgnoredSetting
		OnIgnoredSetting = func(svc, setting, value, reason string) { got = append(got, setting) }
		loadInSet(t, "/sys/fs/cgroup/slinit", map[string]string{"quiet": content}, "quiet")
		OnIgnoredSetting = old
		if len(got) != 0 {
			t.Errorf("%q: warned %v", content, got)
		}
	}
}

// A systemd unit loaded directly with MemoryMax= and no Slice= gets the
// cgroup systemd gives every service, system.slice/<name>, and its limit
// goes there, not on the shared default cgroup. A unit without resource
// settings is left where it was.
func TestSystemdUnitResourceSettingGetsOwnCgroup(t *testing.T) {
	svc, _ := loadInSet(t, "/sys/fs/cgroup/slinit", map[string]string{
		"capped.service": "[Service]\nExecStart=/bin/app\nMemoryMax=64M\n",
	}, "capped")
	var p process.ExecParams
	svc.Record().ApplyProcessAttrs(&p)
	if want := "/sys/fs/cgroup/system.slice/capped"; p.CgroupPath != want || svc.Record().OwnCgroupPath() != want ||
		!hasSetting(p, "memory.max") {
		t.Errorf("CgroupPath=%q own=%q settings=%v; want the limit on %s", p.CgroupPath, svc.Record().OwnCgroupPath(),
			p.CgroupSettings, want)
	}

	plain, _ := loadInSet(t, "/sys/fs/cgroup/slinit", map[string]string{
		"plain.service": "[Service]\nExecStart=/bin/app\n",
	}, "plain")
	if s := plain.Record().Slice(); s != "" {
		t.Errorf("a unit without resource settings got slice %q", s)
	}
}

// The cgroup slinit adds for a unit's resource settings is best-effort
// at the start (a delegation it cannot make is skipped, not fatal); one
// the unit asks for with Slice= is not.
func TestImpliedSliceIsBestEffort(t *testing.T) {
	for _, c := range []struct {
		unit string
		want bool
	}{
		{"[Service]\nExecStart=/bin/app\nMemoryMax=64M\nDelegate=yes\n", true},
		{"[Service]\nExecStart=/bin/app\nMemoryMax=64M\nDelegate=yes\nSlice=system.slice\n", false},
	} {
		svc, _ := loadInSet(t, "/sys/fs/cgroup/slinit", map[string]string{"d.service": c.unit}, "d")
		var p process.ExecParams
		svc.Record().ApplyProcessAttrs(&p)
		if p.CgroupBestEffort != c.want || !p.Delegate {
			t.Errorf("%q: CgroupBestEffort=%v Delegate=%v; want %v, true", c.unit, p.CgroupBestEffort, p.Delegate, c.want)
		}
	}
}

// loadInUserSet is loadInSet for a user instance whose slices go under
// sliceRoot ("" = no delegated cgroup: slices off), collecting what the
// loader reports through OnIgnoredSetting.
func loadInUserSet(t *testing.T, sliceRoot string, files map[string]string, name string) (service.Service, []string) {
	t.Helper()
	return loadInScope(t, &ManagerScope{User: true}, sliceRoot, files, name)
}

func loadInScope(t *testing.T, scope *ManagerScope, sliceRoot string, files map[string]string, name string) (service.Service, []string) {
	t.Helper()
	dir := t.TempDir()
	ss := service.NewServiceSet(sliceTestLogger{})
	ss.SetSliceRoot(sliceRoot)
	loader := NewDirLoader(ss, []string{dir})
	loader.SetScope(scope)
	loader.SetSystemdDirs([]string{dir})
	ss.SetLoader(loader)
	for f, content := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	old := OnIgnoredSetting
	OnIgnoredSetting = func(svc, setting, value, reason string) {
		got = append(got, svc+": "+setting+" = "+value+": "+reason)
	}
	defer func() { OnIgnoredSetting = old }()
	svc, err := loader.LoadService(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return svc, got
}

// In a user instance the slice to suggest is app.slice, where a user
// unit's resource settings go, not system.slice.
func TestUserInstanceResourceWarningSuggestsAppSlice(t *testing.T) {
	_, got := loadInUserSet(t, "/sys/fs/cgroup/user.slice/u", map[string]string{
		"capped": "type = process\ncommand = /bin/app\ncgroup-memory-max = 64M\n",
	}, "capped")
	if len(got) != 1 || !strings.Contains(got[0], "slice = app.slice") || strings.Contains(got[0], "system.slice") {
		t.Errorf("warnings %q; want one suggesting slice = app.slice", got)
	}
}

// A user instance without a delegated cgroup has nowhere to make a
// slice: a unit there with resource settings (slice = app.slice added by
// the mapping, or one the file sets) runs without a cgroup of its own,
// and that was silent. It is said once at load, not once per setting,
// and no slice is suggested as the fix.
func TestUserInstanceWithoutDelegationSaysSliceHasNowhereToGo(t *testing.T) {
	for _, c := range []struct{ file, content string }{
		{"capped.service", "[Service]\nExecStart=/bin/app\nMemoryMax=64M\nCPUWeight=50\n"},
		{"capped", "type = process\ncommand = /bin/app\ncgroup-memory-max = 64M\ncgroup-cpu-weight = 50\nslice = app.slice\n"},
		{"capped", "type = process\ncommand = /bin/app\ncgroup-memory-max = 64M\ncgroup-cpu-weight = 50\n"},
	} {
		svc, got := loadInUserSet(t, "", map[string]string{c.file: c.content}, "capped")
		if svc.Record().OwnCgroupPath() != "" {
			t.Fatalf("%s: own cgroup %q with slices off", c.file, svc.Record().OwnCgroupPath())
		}
		if len(got) != 1 || !strings.Contains(got[0], "no delegated cgroup") || strings.Contains(got[0], "Set slice") {
			t.Errorf("%s: warnings %q; want one saying the instance has no delegated cgroup", c.file, got)
		}
	}
	// The same of the system instance, in a container whose cgroup takes no
	// slice; what helps a user instance does not help there.
	_, got := loadInScope(t, nil, "", map[string]string{
		"capped": "type = process\ncommand = /bin/app\ncgroup-memory-max = 64M\nslice = app.slice\n",
	}, "capped")
	if len(got) != 1 || !strings.Contains(got[0], "the cgroup of this container") || strings.Contains(got[0], "user instance") {
		t.Errorf("container: warnings %q", got)
	}
	// Without resource settings a slice there is not worth a word.
	_, got = loadInUserSet(t, "", map[string]string{"plain": "type = process\ncommand = /bin/app\nslice = app.slice\n"}, "plain")
	if len(got) != 0 {
		t.Errorf("warned %q", got)
	}
}
