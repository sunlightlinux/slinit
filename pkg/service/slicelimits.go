package service

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// SliceSetting is one slice-setting: a cgroup value for the service's slice
// or one above it, named as in slice ("a.slice/a-b.slice").
type SliceSetting struct {
	Slice string
	process.CgroupSetting
}

// loadedSliceSettings are a description's slice-setting lines, and which of
// the set's loads brought them.
type loadedSliceSettings struct {
	settings []SliceSetting
	no       uint64
}

// sliceState is what slinit wrote into the cgroup of a slice.
type sliceState struct {
	ino    uint64 // of the cgroup: another has none of the values
	values map[cgroupKey]*sliceValue
}

// sliceValue is one value there.
type sliceValue struct {
	process.CgroupSetting
	lift    bool   // the default, for a key no service names any more
	refused string // why it did not take, as logged; tried again by each start
	writing bool   // writeSliceValue has it, and writes what it finds here
}

// SetSliceSettings records the slice-setting lines.
func (sr *ServiceRecord) SetSliceSettings(s []SliceSetting) {
	if len(s) == 0 {
		sr.sliceSettings.Store(nil)
		return
	}
	sr.sliceSettings.Store(&loadedSliceSettings{s, sr.services.sliceLoads.Add(1)})
}

// SliceSettings returns them.
func (sr *ServiceRecord) SliceSettings() []SliceSetting {
	if l := sr.sliceSettings.Load(); l != nil {
		return l.settings
	}
	return nil
}

// wantedSliceSettings are the values the loaded services name for slice.
// Each brings the slice's as they were when it was loaded, so for one that
// several name the description loaded last counts.
func (ss *ServiceSet) wantedSliceSettings(slice string) []process.CgroupSetting {
	var loads []*loadedSliceSettings
	for _, svc := range ss.ListServices() {
		if l := svc.Record().sliceSettings.Load(); l != nil {
			loads = append(loads, l)
		}
	}
	slices.SortFunc(loads, func(a, b *loadedSliceSettings) int { return int(int64(a.no - b.no)) })
	var want []process.CgroupSetting
	for _, l := range loads {
		for _, s := range l.settings {
			if s.Slice != slice {
				continue
			}
			k := keyOfSetting(s.CgroupSetting)
			if i := slices.IndexFunc(want, func(w process.CgroupSetting) bool { return keyOfSetting(w) == k }); i >= 0 {
				want[i] = s.CgroupSetting
			} else {
				want = append(want, s.CgroupSetting)
			}
		}
	}
	return want
}

// applySliceSettings has the start write the values of the service's slices,
// before its own cgroup is made below them. A value is written once, and
// again when it has changed, was refused or the cgroup is a new one, so that
// what an administrator writes there while the system runs is not undone by
// the next start of some service. One that no loaded service names any more
// is lifted, as withLiftedCgroups does a service's; a service without limits
// of its own sees to that too. Caller holds queueMu.
func (sr *ServiceRecord) applySliceSettings(params *process.ExecParams) {
	ss := sr.services
	if ss.sliceLoads.Load() == 0 || !sr.configuredCgroup().inSlice {
		return // no description has ever had one
	}
	root, ok := ss.SliceRoot()
	if !ok {
		return
	}
	slice := ""
	for _, c := range strings.Split(sr.slice, "/") {
		slice = strings.TrimPrefix(slice+"/"+c, "/") // a slice before those in it
		sr.applySlice(params, root+"/"+slice, ss.wantedSliceSettings(slice))
	}
}

// applySlice is applySliceSettings for the slice with the cgroup dir.
func (sr *ServiceRecord) applySlice(params *process.ExecParams, dir string, want []process.CgroupSetting) {
	ss := sr.services
	st := ss.sliceStates[dir]
	ino := inodeOf(dir)
	if st == nil || ino == 0 || st.ino != ino {
		if len(want) == 0 {
			delete(ss.sliceStates, dir)
			return
		}
		st = &sliceState{ino: ino, values: map[cgroupKey]*sliceValue{}}
		if ss.sliceStates == nil {
			ss.sliceStates = map[string]*sliceState{}
		}
		ss.sliceStates[dir] = st
	}
	var writes []sliceValue
	for k := range st.values {
		if !hasCgroupKey(want, k) {
			if s, ok := k.lift(); ok {
				writes = append(writes, sliceValue{CgroupSetting: s, lift: true})
			} else {
				delete(st.values, k) // no default is known
			}
		}
	}
	slices.SortFunc(writes, func(a, b sliceValue) int { return strings.Compare(a.File+a.Device+a.Value, b.File+b.Device+b.Value) })
	for _, s := range want {
		writes = append(writes, sliceValue{CgroupSetting: s})
	}

	populated := cgroupPopulated(dir)
	for _, w := range writes {
		k := keyOfSetting(w.CgroupSetting)
		v := st.values[k]
		if v != nil && v.CgroupSetting == w.CgroupSetting && v.lift == w.lift && (v.refused == "" || v.writing) {
			continue
		}
		if v != nil && v.writing {
			v.CgroupSetting, v.lift = w.CgroupSetting, w.lift
			continue
		}
		if !populated || !blockingWrite[w.File] {
			sr.writeSliceAtStart(params, dir, st, w.CgroupSetting, func(err error) { sr.sliceWritten(dir, st, w, err) })
			continue
		}
		run := func(error) {
			v := &sliceValue{CgroupSetting: w.CgroupSetting, lift: w.lift, writing: true}
			if was := st.values[k]; was != nil {
				v.refused = was.refused
			}
			st.values[k] = v
			crashguard.Go("service.writeSliceValue", func() { sr.writeSliceValue(dir, st, v) })
		}
		if _, err := os.Stat(filepath.Join(dir, w.File)); err == nil {
			run(nil)
			continue
		}
		// The controller is not handed down to the slice yet, which a start
		// does for a value it writes: the default is one that changes nothing.
		if s, ok := k.lift(); ok {
			sr.writeSliceAtStart(params, dir, st, s, run)
		}
	}
}

// writeSliceAtStart adds a write to the start. One that fails before it
// comes to that leaves the write to the next.
func (sr *ServiceRecord) writeSliceAtStart(params *process.ExecParams, dir string, st *sliceState, s process.CgroupSetting, done func(error)) {
	params.SliceSettings = append(params.SliceSettings, process.SliceCgroup{Path: dir, Settings: []process.CgroupSetting{s}, Written: func(err error) {
		if st.ino == 0 {
			st.ino = inodeOf(dir) // the write has made it
		}
		done(err)
	}})
}

// sliceWritten notes how the write of w went. Caller holds queueMu.
func (sr *ServiceRecord) sliceWritten(dir string, st *sliceState, w sliceValue, err error) {
	k := keyOfSetting(w.CgroupSetting)
	was := ""
	if v := st.values[k]; v != nil {
		was = v.refused
	}
	w.writing, w.refused = false, ""
	if err == nil {
		if w.lift {
			delete(st.values, k)
			return
		}
	} else if w.refused = err.Error(); w.refused != was {
		logWarn(sr.services.logger, "Service '%s': slice %s: %v", sr.serviceName, dir, err)
	}
	st.values[k] = &w
}

// blockingWrite are the files whose write works through the memory of what
// runs in the cgroup and returns when that is done: memory.max reclaims and
// then kills, memory.high reclaims, cpuset.mems migrates. In a slice
// with running services they are not written under the state machine's lock
// (startup.go does not write them under a running service at all).
var blockingWrite = map[string]bool{"memory.max": true, "memory.high": true, "cpuset.mems": true}

var errSliceInUse = errors.New("the slice uses more memory than that, which its running services would be killed or held up for; a start in the slice writes it once they use less")

// writeSliceValue writes a blockingWrite into a slice with running services,
// off the lock; v.writing keeps the starts from writing the key meanwhile. A
// memory limit below what the slice uses is not written.
func (sr *ServiceRecord) writeSliceValue(dir string, st *sliceState, v *sliceValue) {
	ss := sr.services
	next := func() (w sliceValue, ok bool) {
		ss.queueMu.Lock()
		defer ss.queueMu.Unlock()
		return *v, ss.sliceStates[dir] == st // else the cgroup is another now
	}
	done := func(w sliceValue, err error) bool {
		ss.queueMu.Lock()
		defer ss.queueMu.Unlock()
		if v.CgroupSetting != w.CgroupSetting || v.lift != w.lift {
			return false // a start wants another value since
		}
		sr.sliceWritten(dir, st, w, err)
		return true
	}
	for {
		w, ok := next()
		if !ok {
			return
		}
		var err error
		if lowersBelowUse(dir, w.CgroupSetting) {
			err = fmt.Errorf("%s=%s not written: %w", w.File, w.Value, errSliceInUse)
		} else {
			err = WriteCgroupSetting(dir, w.CgroupSetting)
		}
		if done(w, err) {
			return
		}
	}
}

// lowersBelowUse reports a memory limit that is lower than the one dir has
// and than what is in use there.
func lowersBelowUse(dir string, s process.CgroupSetting) bool {
	if s.File != "memory.max" && s.File != "memory.high" {
		return false
	}
	limit, ok := memoryValue(s.Value)
	if !ok {
		return false // the kernel refuses it
	}
	read := func(file string) uint64 {
		b, err := os.ReadFile(filepath.Join(dir, file))
		n, ok := memoryValue(strings.TrimSpace(string(b)))
		if err != nil || !ok {
			return math.MaxUint64
		}
		return n
	}
	return limit < read(s.File) && limit < read("memory.current")
}

// memoryValue reads a number of bytes as the kernel does (memparse), with
// "max" for no limit.
func memoryValue(v string) (uint64, bool) {
	if v == "max" {
		return math.MaxUint64, true
	}
	shift := 0
	if v != "" {
		if i := strings.IndexByte("KMGTPE", v[len(v)-1]&^0x20); i >= 0 {
			v, shift = v[:len(v)-1], 10*(i+1)
		}
	}
	n, err := strconv.ParseUint(v, 0, 64)
	if err != nil {
		return 0, false
	}
	if n > math.MaxUint64>>shift {
		return math.MaxUint64, true
	}
	return n << shift, true
}

// cgroupPopulated reports processes in dir or below.
func cgroupPopulated(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	return err == nil && slices.Contains(strings.Split(string(b), "\n"), "populated 1")
}

// inodeOf is dir's inode number, 0 when it is not there.
func inodeOf(dir string) uint64 {
	var st syscall.Stat_t
	if syscall.Stat(dir, &st) != nil {
		return 0
	}
	return uint64(st.Ino)
}
