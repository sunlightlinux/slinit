package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func sliceSet(slice, file, value string) service.SliceSetting {
	return service.SliceSetting{Slice: slice, CgroupSetting: process.CgroupSetting{File: file, Value: value}}
}

// The limits of a unit's slices are read with it: the slice's own unit and
// drop-ins, those of the slices above, and of one that has only drop-ins.
func TestSystemdSliceLimits(t *testing.T) {
	dev := sliceSet("db.slice", "io.max", "wbps=10000000")
	dev.Device = "/dev/sda"
	for _, tc := range []struct {
		name         string
		files        map[string]string
		service      string
		want         []service.SliceSetting
		warn, noWarn string
	}{
		{name: "a slice and the one above it",
			files: map[string]string{
				"db.slice":                       "[Unit]\nDescription=x\n[Slice]\nMemoryMax=4G\nTasksMax=100\nMemoryAccounting=yes\n",
				"db-pg.slice":                    "[Slice]\nCPUWeight=300\n",
				"db.slice.d/50-more.conf":        "[Slice]\nTasksMax=200\n",
				"db-other.slice":                 "[Slice]\nMemoryMax=1G\n",
				"db-pg.slice.d/ignored.notaconf": "[Slice]\nMemoryMax=1\n",
			},
			service: "Slice=db-pg.slice",
			want: []service.SliceSetting{sliceSet("db.slice", "memory.max", "4294967296"), sliceSet("db.slice", "pids.max", "200"),
				sliceSet("db.slice/db-pg.slice", "cpu.weight", "300")},
			noWarn: "not carried"},
		{name: "system.slice has no unit file, only a drop-in",
			files:   map[string]string{"system.slice.d/50-MemoryMax.conf": "[Slice]\nMemoryMax=infinity\nMemoryHigh=1048576\n"},
			service: "Slice=system.slice",
			want:    []service.SliceSetting{sliceSet("system.slice", "memory.high", "1048576")}},
		{name: "a limit of one device, and what a slice cannot have",
			files:   map[string]string{"db.slice": "[Slice]\nIOWriteBandwidthMax=/dev/sda 10M\nIPAddressDeny=any\nManagedOOMSwap=kill\n"},
			service: "Slice=db.slice",
			want:    []service.SliceSetting{dev}, warn: "db.slice: [Slice] IPAddressDeny=, ManagedOOMSwap= not carried"},
		{name: "a value that is none", files: map[string]string{"db.slice": "[Slice]\nMemoryMax=lots\nTasksMax=7\n"},
			service: "Slice=db.slice", want: []service.SliceSetting{sliceSet("db.slice", "pids.max", "7")}, warn: "db.slice: MemoryMax=lots"},
		{name: "a masked slice", files: map[string]string{"db.slice": ""}, service: "Slice=db.slice"},
		{name: "no Slice=", files: map[string]string{"db.slice": "[Slice]\nMemoryMax=1G\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range tc.files {
				writeUnit(t, filepath.Join(dir, filepath.Dir(name)), filepath.Base(name), text)
			}
			desc, warns := sockConvert(t, dir, "[Service]\nExecStart=/bin/true\n"+tc.service+"\n")
			if !reflect.DeepEqual(desc.SliceSettings, tc.want) {
				t.Errorf("slice settings %+v\nwant %+v\n%v", desc.SliceSettings, tc.want, warns)
			}
			if len(desc.CgroupSettings) != 0 {
				t.Errorf("the service itself got %+v", desc.CgroupSettings)
			}
			var all []string
			for _, w := range warns {
				all = append(all, w.Msg)
			}
			text := strings.Join(all, "\n")
			if !strings.Contains(text, tc.warn) || tc.noWarn != "" && strings.Contains(text, tc.noWarn) {
				t.Errorf("warnings:\n%s\nwant %q, not %q", text, tc.warn, tc.noWarn)
			}
		})
	}
}

func TestSliceSettingParse(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = internal\nslice = a.slice/a-b.slice\nslice-setting = a.slice memory.max 1G\n"+
		"slice-setting += a.slice/a-b.slice cpu.max 50000 100000\nslice-setting += a.slice io.max 8:0 rbps=5\nslice-setting += c.slice pids.max 5\n"), "x", "x")
	if err != nil {
		t.Fatal(err)
	}
	io := sliceSet("a.slice", "io.max", "rbps=5")
	io.Device = "8:0"
	want := []service.SliceSetting{sliceSet("a.slice", "memory.max", "1G"), sliceSet("a.slice/a-b.slice", "cpu.max", "50000 100000"), io}
	if got := desc.SliceSettings; !reflect.DeepEqual(got, append(want[:3:3], sliceSet("c.slice", "pids.max", "5"))) {
		t.Errorf("parsed %+v", got)
	}
	var ignored []string
	old := OnIgnoredSetting
	OnIgnoredSetting = func(_, setting, value, _ string) { ignored = append(ignored, setting+" "+value) }
	defer func() { OnIgnoredSetting = old }()
	dropForeignSliceSettings("x", desc)
	if !reflect.DeepEqual(desc.SliceSettings, want) || !reflect.DeepEqual(ignored, []string{"slice-setting c.slice pids.max"}) {
		t.Errorf("kept %+v, ignored %q", desc.SliceSettings, ignored)
	}
	for _, bad := range []string{"", "a.slice", "a.slice memory.max", "/a.slice memory.max 1", "a.slice/../b memory.max 1", "../b memory.max 1",
		"a.slice ../x.max 1", "a.slice tasks 1", "a.slice cgroup.kill 1", "a.slice/ memory.max 1", ".. memory.max 1", ". memory.max 1"} {
		if _, err := Parse(strings.NewReader("type = internal\nslice-setting = "+bad+"\n"), "x", "x"); err == nil {
			t.Errorf("slice-setting = %s taken", bad)
		}
	}
}
