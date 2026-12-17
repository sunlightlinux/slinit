package config

import (
	"slices"
	"testing"
)

// A line systemd cannot read is ignored and an earlier one stays; each of
// these failed the whole unit. An empty Nice= or OOMScoreAdjust= takes
// the earlier one back.
func TestSystemdBadScalars(t *testing.T) {
	good := "Nice=5\nOOMScoreAdjust=-100\nUMask=0027\nKillSignal=SIGINT\n"
	bad := []string{"Nice=high", "OOMScoreAdjust=5000", "UMask=u=rw", "KillSignal=SIGNONE"}
	lines := good
	for _, b := range bad {
		lines += b + "\n"
	}
	want, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+good)
	desc, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+lines)
	if desc.Nice == nil || *desc.Nice != 5 || desc.OOMScoreAdj == nil || *desc.OOMScoreAdj != -100 ||
		desc.Umask == nil || *desc.Umask != 0o027 || desc.TermSignal != want.TermSignal {
		t.Errorf("got %+v", desc)
	}
	for _, v := range bad {
		if !sockWarned(warns, v) {
			t.Errorf("no warning for %s: %v", v, warns)
		}
	}
	desc, _ = convertWarns(t, "[Service]\nExecStart=/bin/true\nKillSignal=SIGRTMIN+3\n")
	if desc.TermSignal != 37 {
		t.Errorf("KillSignal=SIGRTMIN+3: %d, want 37", int(desc.TermSignal))
	}
	desc, _ = convertWarns(t, "[Service]\nExecStart=/bin/true\nNice=5\nNice=\nOOMScoreAdjust=9\nOOMScoreAdjust=\n")
	if desc.Nice != nil || desc.OOMScoreAdj != nil {
		t.Errorf("empty: nice %v, oom-score-adj %v", desc.Nice, desc.OOMScoreAdj)
	}
}

func TestSystemdBadLimits(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
LimitNOFILE=100:200
LimitNOFILE=many
LimitCORE=1.5x
LimitDATA=1M
LimitDATA=
LimitAS=300:200
LimitMEMLOCK=64K
LimitMEMLOCK=a:b
`)
	if desc.RlimitNofile == nil || *desc.RlimitNofile != [2]uint64{100, 200} ||
		desc.RlimitMemlock == nil || *desc.RlimitMemlock != [2]uint64{65536, 65536} {
		t.Errorf("earlier limits: nofile %v, memlock %v", desc.RlimitNofile, desc.RlimitMemlock)
	}
	if desc.RlimitCore != nil || desc.RlimitData != nil || desc.RlimitAs != nil {
		t.Errorf("core %v, data %v, as %v: want none", desc.RlimitCore, desc.RlimitData, desc.RlimitAs)
	}
	for _, w := range []string{"LimitNOFILE=many", "the earlier rlimit-nofile = 100:200 stays", "LimitCORE=1.5x", "LimitAS=300:200", "LimitMEMLOCK=a:b", "NOT in force, the service runs without it"} {
		if !sockWarned(warns, w) {
			t.Errorf("no warning with %q: %v", w, warns)
		}
	}
}

// Lists of several lines: each adds, an empty one starts over.
func TestSystemdListLines(t *testing.T) {
	unit := func(l string) *ServiceDescription {
		d, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+l)
		return d
	}
	d := unit("OpenFile=/a\nOpenFile=/b:two\n")
	if len(d.OpenFiles) != 2 || d.OpenFiles[0].Path != "/a" || d.OpenFiles[1].FDName != "two" {
		t.Errorf("open files %+v", d.OpenFiles)
	}
	if d = unit("OpenFile=/a\nOpenFile=/b\nOpenFile=\nOpenFile=/c\n"); len(d.OpenFiles) != 1 || d.OpenFiles[0].Path != "/c" {
		t.Errorf("open files after a reset %+v", d.OpenFiles)
	}
	if d = unit("OpenFile=/a\nOpenFile=/b\nOpenFile=\n"); len(d.OpenFiles) != 0 {
		t.Errorf("open files after a last reset %+v", d.OpenFiles)
	}
	for _, c := range []struct {
		lines string
		on    bool
		ctrls []string
	}{
		{"Delegate=cpu\nDelegate=memory cpu\n", true, []string{"cpu", "memory"}},
		{"Delegate=yes\nDelegate=memory\n", true, nil},
		{"Delegate=cpu\nDelegate=no\n", false, nil},
		{"Delegate=no\nDelegate=cpu\n", true, []string{"cpu"}},
		{"Delegate=cpu\nDelegate=\nDelegate=memory\n", true, []string{"memory"}},
		{"Delegate=cpu a/b\n", true, []string{"cpu"}},
	} {
		if d = unit(c.lines); d.Delegate != c.on || !slices.Equal(d.DelegateControllers, c.ctrls) {
			t.Errorf("%q: %v %q, want %v %q", c.lines, d.Delegate, d.DelegateControllers, c.on, c.ctrls)
		}
	}
	d = unit("SystemCallLog=open\nSystemCallLog=\nSystemCallArchitectures=native\nSystemCallArchitectures=\n")
	if d.SystemCallLog != nil || d.SystemCallArchitectures != nil {
		t.Errorf("after a reset: log %q, architectures %q", d.SystemCallLog, d.SystemCallArchitectures)
	}
	// One architecture lost is a service restricted more, or killed.
	for lines, want := range map[string][]string{
		"SystemCallArchitectures=native\nSystemCallArchitectures=x86\n":                                                        {"native", "x86"},
		"SystemCallArchitectures=native x86\nSystemCallArchitectures=arm\n":                                                    {"native", "x86", "arm"},
		"SystemCallArchitectures=native\nSystemCallArchitectures=x86\nSystemCallArchitectures=\nSystemCallArchitectures=arm\n": {"arm"},
	} {
		if d = unit(lines); !slices.Equal(d.SystemCallArchitectures, want) {
			t.Errorf("%q: architectures %q, want %q", lines, d.SystemCallArchitectures, want)
		}
	}
	if d = unit("SystemCallLog=open\nSystemCallLog=close\n"); !slices.Equal(d.SystemCallLog, []string{"open", "close"}) {
		t.Errorf("system-call-log %q", d.SystemCallLog)
	}
}

// SystemCallLog= only logs: an unknown name is left out, not the unit.
func TestSystemdSystemCallLogUnknown(t *testing.T) {
	d, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\nSystemCallLog=open,nosuchcall close\nSystemCallLog=nosuchcall\n")
	if !slices.Equal(d.SystemCallLog, []string{"open", "close"}) || !sockWarned(warns, "nosuchcall is no system call slinit knows") {
		t.Errorf("system-call-log %q, %v", d.SystemCallLog, warns)
	}
	if d, _ = convertWarns(t, "[Service]\nExecStart=/bin/true\nSystemCallLog=~open close\n"); !slices.Equal(d.SystemCallLog, []string{"~open", "close"}) {
		t.Errorf("system-call-log %q", d.SystemCallLog)
	}
}
