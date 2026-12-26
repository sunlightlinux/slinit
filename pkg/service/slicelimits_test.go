package service

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The values of a slice are written by the first start of a service in it,
// and by a later one only when they have changed, the cgroup is gone or the
// last write failed.
func TestSliceSettingsWrittenOnce(t *testing.T) {
	set, _ := newTestSet()
	root := t.TempDir()
	set.SetSliceRoot(root)
	if err := os.MkdirAll(root+"/a.slice/a-b.slice", 0o755); err != nil {
		t.Fatal(err)
	}
	setting := func(slice, file, value string) SliceSetting {
		return SliceSetting{Slice: slice, CgroupSetting: process.CgroupSetting{File: file, Value: value}}
	}
	type write struct {
		dir  string
		vals []string
	}
	rec := func(name string) *ServiceRecord {
		s := NewProcessService(set, name)
		set.AddService(s)
		s.Record().SetSlice("a.slice/a-b.slice")
		return s.Record()
	}
	start := func(r *ServiceRecord, fail error) (out []write) {
		var p process.ExecParams
		r.ApplyStartCgroups(&p)
		for _, s := range p.SliceSettings {
			w := write{dir: s.Path[len(root):]}
			for _, v := range s.Settings {
				w.vals = append(w.vals, v.File+"="+v.Value)
			}
			out = append(out, w)
			s.Written(fail)
		}
		return out
	}
	check := func(what string, got, want []write) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: wrote %v, want %v", what, got, want)
		}
	}
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	one, two := rec("one"), rec("two")
	limits := []SliceSetting{setting("a.slice/a-b.slice", "cpu.weight", "50"), setting("a.slice", "memory.max", "1G"), setting("a.slice", "pids.max", "9")}
	one.SetSliceSettings(limits)
	two.SetSliceSettings(limits)
	upper := write{"/a.slice", []string{"memory.max=1G", "pids.max=9"}}
	lower := write{"/a.slice/a-b.slice", []string{"cpu.weight=50"}}

	check("the first start, refused", start(one, errors.New("no memory controller")), []write{upper, lower})
	check("the next, after a refusal", start(one, nil), []write{upper, lower})
	check("again", start(one, nil), nil)
	check("another service of the slice", start(two, nil), nil)

	two.SetSliceSettings([]SliceSetting{limits[0], setting("a.slice", "pids.max", "12")})
	check("a changed and a dropped limit", start(two, nil), []write{{"/a.slice", []string{"memory.max=max", "pids.max=12"}}})

	if err := os.Remove(filepath.Join(root, "a.slice/a-b.slice")); err != nil {
		t.Fatal(err)
	}
	check("a slice whose cgroup is gone", start(two, nil), []write{lower})

	two.SetCgroupPath("/sys/fs/cgroup/elsewhere")
	two.SetSliceSettings(limits)
	check("a service with a cgroup of its own", start(two, nil), nil)
}
