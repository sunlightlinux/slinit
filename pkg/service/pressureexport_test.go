package service

import (
	"slices"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

func pressureRec(t *testing.T, own bool, settings ...process.CgroupSetting) *ServiceRecord {
	t.Helper()
	set, _ := newTestSet()
	svc := NewInternalService(set, "web")
	set.AddService(svc)
	rec := svc.Record()
	if own {
		rec.SetSlice("slinit")
	}
	rec.SetCgroupSettings(settings)
	return rec
}

// watched lists the watches as "res" or "res:off".
func watched(ws []process.PressureWatch) []string {
	var out []string
	for _, w := range ws {
		s := w.Resource
		if w.Off {
			s += ":off"
		}
		out = append(out, s)
	}
	return out
}

// auto, the default: memory for a service with its own cgroup, cpu and
// io only when it sets a value of theirs; nothing at all in the shared
// default cgroup.
func TestPressureExportAuto(t *testing.T) {
	if got := watched(pressureRec(t, true).pressureWatches()); !slices.Equal(got, []string{"memory"}) {
		t.Errorf("own cgroup, no values: %q", got)
	}
	rec := pressureRec(t, true, process.CgroupSetting{File: "cpu.max", Value: "50000 100000"},
		process.CgroupSetting{File: "io.max", Device: "/dev/sda", Value: "rbps=1"})
	if got := watched(rec.pressureWatches()); !slices.Equal(got, []string{"memory", "cpu", "io"}) {
		t.Errorf("cpu and io values: %q", got)
	}
	rec = pressureRec(t, true)
	rec.SetStartupCgroupSettings([]process.CgroupSetting{{File: "io.weight", Value: "10"}})
	if got := watched(rec.pressureWatches()); !slices.Equal(got, []string{"memory", "io"}) {
		t.Errorf("a startup io weight: %q", got)
	}
	if got := pressureRec(t, false, process.CgroupSetting{File: "cpu.weight", Value: "10"}).pressureWatches(); len(got) != 0 {
		t.Errorf("shared cgroup: %q", watched(got))
	}
}

func TestPressureExportModes(t *testing.T) {
	rec := pressureRec(t, true)
	rec.SetPressureExport(PressureExportSkip, PressureExportYes, PressureExportNo)
	rec.SetPSICPUWatch(false, 150*time.Millisecond)
	got := rec.pressureWatches()
	if w := watched(got); !slices.Equal(w, []string{"cpu", "io:off"}) {
		t.Fatalf("got %q", w)
	}
	if got[0].Threshold != 150*time.Millisecond {
		t.Errorf("cpu threshold %v, want the cpu-pressure-threshold", got[0].Threshold)
	}

	// Without a cgroup of its own, yes has no file to point at; no
	// still tells the service not to watch.
	rec = pressureRec(t, false)
	rec.SetPressureExport(PressureExportYes, PressureExportNo, PressureExportAuto)
	if w := watched(rec.pressureWatches()); !slices.Equal(w, []string{"cpu:off"}) {
		t.Errorf("shared cgroup: %q", w)
	}
}

func TestParsePressureExport(t *testing.T) {
	for in, want := range map[string]PressureExport{
		"auto": PressureExportAuto, "Skip": PressureExportSkip, "yes": PressureExportYes,
		"on": PressureExportYes, "1": PressureExportYes, "false": PressureExportNo, " no ": PressureExportNo,
	} {
		if got, err := ParsePressureExport(in); err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "maybe", "watch"} {
		if _, err := ParsePressureExport(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	for _, p := range []PressureExport{PressureExportAuto, PressureExportYes, PressureExportNo, PressureExportSkip} {
		if back, err := ParsePressureExport(p.String()); err != nil || back != p {
			t.Errorf("%v does not round-trip", p)
		}
	}
}

// show prints the export under systemd's MemoryPressureWatch name, and
// a start hands the watches to the process.
func TestPressureExportShowAndStart(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "web")
	rec := svc.Record()
	rec.SetSlice("slinit")
	rec.SetPressureExport(PressureExportAuto, PressureExportNo, PressureExportSkip)
	rec.SetPSIMemoryWatch(false, 150*time.Millisecond)
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{
		"CPUPressureWatch":            "no",
		"IOPressureWatch":             "skip",
		"MemoryPressureThresholdUSec": "150000",
	})
	if v, ok := kv["MemoryPressureWatch"]; ok {
		t.Errorf("MemoryPressureWatch=%q printed for the default", v)
	}
	var params process.ExecParams
	rec.ApplyProcessAttrs(&params)
	if w := watched(params.Pressure); !slices.Equal(w, []string{"memory", "cpu:off"}) {
		t.Errorf("start watches %q", w)
	}
}

// A cgroup that is not the service's alone keeps its PSI files root's:
// the root, a slice, the daemon's shared cgroup, or one holding another
// service's. Every export but "no" stays off there, auto included.
func TestPressureExportNeedsAnExclusiveCgroup(t *testing.T) {
	for _, c := range []struct {
		name, cgroup, def, other string
		want                     bool
	}{
		{"own", "/sys/fs/cgroup/svc/web", "/sys/fs/cgroup/slinit", "", true},
		{"root", "/sys/fs/cgroup", "", "", false},
		{"a slice", "/sys/fs/cgroup/system.slice", "", "", false},
		{"the default cgroup", "/sys/fs/cgroup/slinit", "/sys/fs/cgroup/slinit", "", false},
		{"above the default", "/sys/fs/cgroup/apps", "/sys/fs/cgroup/apps/slinit", "", false},
		{"another service's", "/sys/fs/cgroup/apps", "", "/sys/fs/cgroup/apps", false},
		{"above another service's", "/sys/fs/cgroup/apps", "", "/sys/fs/cgroup/apps/db", false},
		{"beside another service's", "/sys/fs/cgroup/apps/web", "", "/sys/fs/cgroup/apps/web2", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			set.SetDefaultCgroupPath(c.def)
			svc := NewInternalService(set, "web")
			set.AddService(svc)
			rec := svc.Record()
			rec.SetCgroupPath(c.cgroup)
			if c.other != "" {
				o := NewInternalService(set, "db")
				o.Record().SetCgroupPath(c.other)
				set.AddService(o)
			}
			rec.SetPressureExport(PressureExportAuto, PressureExportYes, PressureExportNo)
			got := watched(rec.pressureWatches())
			want := []string{"io:off"}
			if c.want {
				want = []string{"memory", "cpu", "io:off"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %q, want %q", c.cgroup, got, want)
			}
		})
	}
}

// unset-environment's pressure names reach the start.
func TestPressureExportUnsetEnvironment(t *testing.T) {
	rec := pressureRec(t, true)
	rec.SetUnsetEnvironment([]string{"FOO", "MEMORY_PRESSURE_WATCH", "IO_PRESSURE_WRITE"})
	var params process.ExecParams
	rec.ApplyProcessAttrs(&params)
	if !slices.Equal(params.PressureUnset, []string{"MEMORY_PRESSURE_WATCH", "IO_PRESSURE_WRITE"}) {
		t.Errorf("got %q", params.PressureUnset)
	}
}
