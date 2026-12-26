package service

import (
	"os"
	"slices"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// SliceSetting is one slice-setting: a cgroup value for the service's slice
// or one above it, named as in slice ("a.slice/a-b.slice").
type SliceSetting struct {
	Slice string
	process.CgroupSetting
}

// sliceState is what slinit last wrote into the cgroup of a slice.
type sliceState struct {
	written []process.CgroupSetting
	warned  string // why some of it did not take, as logged
}

// SetSliceSettings records the slice-setting lines.
func (sr *ServiceRecord) SetSliceSettings(s []SliceSetting) { sr.sliceSettings = s }

// SliceSettings returns them.
func (sr *ServiceRecord) SliceSettings() []SliceSetting { return sr.sliceSettings }

// applySliceSettings has the start write the values of the service's slices,
// before its own cgroup is made below them. Every service of a slice brings
// the slice's values; they are written once, and again when they have changed
// or the cgroup is gone, so that what an administrator writes there while the
// system runs is not undone by the next start of some service. A value the
// slice no longer has is lifted, as withLiftedCgroups does a service's.
// Caller holds queueMu.
func (sr *ServiceRecord) applySliceSettings(params *process.ExecParams) {
	if len(sr.sliceSettings) == 0 || !sr.configuredCgroup().inSlice {
		return
	}
	root, ok := sr.services.SliceRoot()
	if !ok {
		return
	}
	ss := sr.services
	var dirs []string
	byDir := map[string][]process.CgroupSetting{}
	for _, s := range sr.sliceSettings {
		d := root + "/" + s.Slice
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
		byDir[d] = append(byDir[d], s.CgroupSetting)
	}
	slices.Sort(dirs) // a slice before those in it
	for _, d := range dirs {
		want := byDir[d]
		settings := want
		if last, ok := ss.sliceStates[d]; ok {
			if _, err := os.Stat(d); err == nil {
				if last.warned == "" && slices.Equal(last.written, want) {
					continue
				}
				var lifts []process.CgroupSetting
				for _, w := range last.written {
					if k := keyOfSetting(w); !hasCgroupKey(want, k) {
						if s, ok := k.lift(); ok {
							lifts = append(lifts, s)
						}
					}
				}
				settings = append(lifts, want...)
			}
		}
		params.SliceSettings = append(params.SliceSettings, process.SliceCgroup{Path: d, Settings: settings, Written: func(err error) {
			st := sliceState{written: want}
			if err != nil {
				st.warned = err.Error()
				if st.warned != ss.sliceStates[d].warned {
					logWarn(ss.logger, "Service '%s': slice %s: %v", sr.serviceName, d, err)
				}
			}
			if ss.sliceStates == nil {
				ss.sliceStates = make(map[string]sliceState)
			}
			ss.sliceStates[d] = st
		}})
	}
}
