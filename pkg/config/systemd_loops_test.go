package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// The loader opens a loop of units; one of the files they convert to was
// refused. Each file gives up its own part of a loop that its own loading
// would close, and only that.
func TestConvertedLoopsLoad(t *testing.T) {
	const svc = "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n"
	for name, c := range map[string]struct {
		units map[string]string
		want  map[string]string // the dependency lines of a file
		warns []string          // the files converted with a WARN
	}{
		// rpc-statd and nfs-server.
		"wants": {map[string]string{
			"statd":  "Wants=notify.service\n",
			"notify": "After=server.service\n",
			"server": "Wants=statd.service\nAfter=statd.service\n",
		}, map[string]string{
			"statd": "wants: notify", "notify": "after: server", "server": "waits-for: statd, after: statd",
		}, []string{"statd"}},
		// dracut-pre-mount: trigger's file must stay as it is where there
		// is no pre-mount.
		"before": {map[string]string{
			"premount": "After=queue.service\nBefore=fsck.service\n",
			"queue":    "Wants=trigger.service\nAfter=trigger.service\n",
			"trigger":  "Wants=udevd.service\n",
			"udevd":    "After=hwdb.service\n",
			"hwdb":     "After=fsck.service\n",
			"fsck":     "",
		}, map[string]string{
			"premount": "after: queue", "queue": "waits-for: trigger, after: trigger", "trigger": "waits-for: udevd",
			"udevd": "after: hwdb", "hwdb": "after: fsck", "fsck": "",
		}, []string{"premount"}},
		// A loop in systemd too, which drops a job of it.
		"after": {map[string]string{
			"a": "After=b.service\n",
			"b": "Requires=c.service\nAfter=c.service\n",
			"c": "Requires=a.service\nAfter=a.service\n",
		}, map[string]string{
			"a": "", "b": "depends-on: c", "c": "depends-on: a",
		}, []string{"a"}},
		// The last by name keeps its order.
		"after each other": {map[string]string{
			"a": "After=b.service\n",
			"b": "After=a.service\n",
		}, map[string]string{"a": "", "b": "after: a"}, []string{"a"}},
		"before each other": {map[string]string{
			"a": "Before=b.service\n",
			"b": "Before=a.service\n",
		}, map[string]string{"a": "", "b": "before: a"}, []string{"a"}},
		"after each other, and others": {map[string]string{
			"a": "After=b.service\n",
			"b": "After=a.service\n",
			"c": "Requires=b.service\nAfter=b.service\n",
			"d": "After=a.service\n",
		}, map[string]string{"a": "", "b": "after: a", "c": "depends-on: b", "d": "after: a"}, []string{"a"}},
		"no loop": {map[string]string{
			"a": "Wants=b.service\nBefore=c.service\n",
			"b": "After=d.service\n",
			"c": "Wants=b.service\nAfter=d.service\n",
			"d": "",
		}, map[string]string{
			"a": "waits-for: b, before: c", "b": "after: d", "c": "waits-for: b, after: d", "d": "",
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir, out := t.TempDir(), t.TempDir()
			for n, u := range c.units {
				writeUnit(t, dir, n+".service", "[Unit]\n"+u+svc)
			}
			for n := range c.units {
				cfg, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, n+".service"), []string{dir})
				if err != nil {
					t.Fatal(err)
				}
				var buf bytes.Buffer
				EmitSlinitFile(&buf, cfg)
				var deps []string
				for _, l := range strings.Split(buf.String(), "\n") {
					if k, _, ok := strings.Cut(l, ": "); ok && slices.Contains([]string{"depends-on", "waits-for", "wants", "after", "before"}, k) {
						deps = append(deps, l)
					}
				}
				if got := strings.Join(deps, ", "); got != c.want[n] {
					t.Errorf("%s has %q, want %q", n, got, c.want[n])
				}
				if warned := slices.ContainsFunc(warns, func(w SystemdWarning) bool { return w.Level == "WARN" }); warned != slices.Contains(c.warns, n) {
					t.Errorf("%s: warned %v: %v", n, warned, warns)
				}
				if err := os.WriteFile(filepath.Join(out, n), buf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for n := range c.units {
				ss := service.NewServiceSet(&testReloadLogger{})
				dl := NewDirLoader(ss, []string{out})
				ss.SetLoader(dl)
				if _, err := dl.LoadService(n); err != nil {
					t.Errorf("the files, from %s: %v", n, err)
				}
			}
		})
	}
}
