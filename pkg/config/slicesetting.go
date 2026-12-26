package config

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// parseSliceSetting reads slice-setting: "SLICE FILE VALUE", SLICE as slice
// names it. For an io.* file VALUE may begin with a device, a path or
// MAJ:MIN, which is resolved when it is written.
func parseSliceSetting(value string) (service.SliceSetting, error) {
	var s service.SliceSetting
	slice, rest, _ := strings.Cut(strings.TrimSpace(value), " ")
	file, v, _ := strings.Cut(strings.TrimSpace(rest), " ")
	v = strings.TrimSpace(v)
	if v == "" {
		return s, fmt.Errorf("slice-setting: want 'slice file value', got %q", value)
	}
	if path.IsAbs(slice) || path.Clean(slice) != slice || slices.Contains(strings.Split(slice, "/"), "..") || slice == "." {
		return s, fmt.Errorf("slice-setting: %q is not a slice, as slice names one", slice)
	}
	if strings.Contains(file, "/") || !strings.Contains(file, ".") || strings.HasPrefix(file, ".") {
		return s, fmt.Errorf("slice-setting: %q is not a cgroup file with a value to set (memory.max)", file)
	}
	if strings.HasPrefix(file, "cgroup.") {
		// cgroup.kill, cgroup.freeze, cgroup.procs: orders, over every
		// service in the slice.
		return s, fmt.Errorf("slice-setting: %s is not a limit", file)
	}
	s.Slice = slice
	s.CgroupSetting = process.CgroupSetting{File: file, Value: v}
	if dev, line, ok := strings.Cut(v, " "); ok && strings.HasPrefix(file, "io.") && (path.IsAbs(dev) || majMinRE().MatchString(dev)) {
		s.Device, s.Value = dev, strings.TrimSpace(line)
	}
	return s, nil
}

// dropForeignSliceSettings leaves out the slice-setting lines for a slice
// the service is not in: an overlay may have changed slice alone.
func dropForeignSliceSettings(name string, desc *ServiceDescription) {
	desc.SliceSettings = slices.DeleteFunc(desc.SliceSettings, func(s service.SliceSetting) bool {
		if desc.CgroupPath == "" && strings.HasPrefix(desc.Slice+"/", s.Slice+"/") {
			return false
		}
		if OnIgnoredSetting != nil {
			OnIgnoredSetting(name, "slice-setting", s.Slice+" "+s.File, "the service is not in that slice (slice, with no cgroup)")
		}
		return true
	})
}
