package process

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CgroupLevels says which cgroups above a service's one slinit may tell
// to hand controllers down (cgroup.subtree_control).
//
// The kernel takes "+memory" there only when that cgroup was given memory
// by its own parent, so for a service in a nested slice every level up to
// the root has to be written. But a cgroup that hands a domain controller
// down can no longer hold a process ("no inner processes"; the root is
// exempt): entering it fails with EBUSY. So a level that holds a
// service's processes, or may, is left alone, and what is below it runs
// without the limit, which is reported, rather than the service above
// failing to start.
//
// The parent is written unless Held, as slinit always did. Levels above
// it are written only when Top is set, and only the ones known to be
// slices.
type CgroupLevels struct {
	// Top is the highest cgroup to write; "" for the parent alone, when
	// the hierarchy above belongs to another manager.
	Top string
	// InSlice: the cgroup was made by a slice setting, so the levels
	// between Top and it are slices whatever their names. Otherwise only
	// a name ending in ".slice" says so.
	InSlice bool
	// Held names what runs, or is loaded and would run, directly in a
	// cgroup ("service 'x'"); "" when nothing does. Nil: nothing.
	Held func(dir string) string
	// Shared is the daemon's default cgroup. While no service is in it
	// (Held) it is written as any parent is, but one may be loaded that
	// is: nothing above it is written on its account, and it is not
	// written for a cgroup further down.
	Shared string
}

func (p *ExecParams) cgroupLevels() CgroupLevels {
	return CgroupLevels{Top: p.CgroupTop, InSlice: p.CgroupInSlice, Held: p.CgroupHeld, Shared: p.CgroupShared}
}

// above lists the levels to write for cgroupPath, the highest first.
func (l CgroupLevels) above(cgroupPath string) []string {
	cgroupPath = filepath.Clean(cgroupPath)
	held := func(d string) bool { return l.Held != nil && l.Held(d) != "" }
	d := filepath.Dir(cgroupPath)
	if validateCgroupPath(d) != nil || held(d) {
		return nil
	}
	levels := []string{d}
	if l.Top == "" || !strings.HasPrefix(cgroupPath, l.Top+"/") {
		return levels
	}
	slice := func(d string) bool { return l.InSlice || strings.HasSuffix(d, ".slice") }
	// A parent not known to be a slice may be the cgroup of a service not
	// loaded yet. It gets no controller it would not have had.
	for d != l.Top && d != l.Shared && slice(d) {
		d = filepath.Dir(d)
		if held(d) || d == l.Shared || (d != l.Top && !slice(d)) {
			break
		}
		levels = append(levels, d)
	}
	slices.Reverse(levels)
	return levels
}

// enable makes ctrls available in cgroupPath as far as the levels above
// allow. Best effort, one controller at a time: a kernel without one, or
// a level slinit may not write (a container's), leaves the others.
// Nothing is written when the cgroup has them all.
func (l CgroupLevels) enable(cgroupPath string, ctrls []string) {
	have := AvailableControllers(cgroupPath)
	ctrls = slices.DeleteFunc(slices.Clone(ctrls), func(c string) bool { return slices.Contains(have, c) })
	if len(ctrls) == 0 {
		return
	}
	for _, d := range l.above(cgroupPath) {
		for _, c := range ctrls {
			_ = writeSubtreeControl(d, "+"+c)
		}
	}
}

// offered lists the controllers enable can make available in cgroupPath:
// what the highest level it writes has, not what the parent has before
// anything is enabled above it, which may be nothing.
func (l CgroupLevels) offered(cgroupPath string) []string {
	if levels := l.above(cgroupPath); len(levels) > 0 {
		return AvailableControllers(levels[0])
	}
	return AvailableControllers(filepath.Dir(cgroupPath))
}

// whyNot explains a failed write of file in cgroupPath when the reason is
// that a cgroup above it holds processes; "" otherwise.
func (l CgroupLevels) whyNot(cgroupPath, file string) string {
	ctrl, _, _ := strings.Cut(file, ".")
	if l.Held == nil || slices.Contains(AvailableControllers(cgroupPath), ctrl) {
		return ""
	}
	for d := filepath.Dir(filepath.Clean(cgroupPath)); validateCgroupPath(d) == nil && d != cgroupRoot; d = filepath.Dir(d) {
		if who := l.Held(d); who != "" {
			return fmt.Sprintf(" (%s itself is the cgroup of %s, so it cannot give the %s controller to a cgroup below it)", d, who, ctrl)
		}
	}
	return ""
}

// writeSubtreeControl writes a cgroup's cgroup.subtree_control. Never
// created: on a v1 or hybrid hierarchy there is none, and os.WriteFile
// left a plain file of that name.
func writeSubtreeControl(dir, s string) error {
	f, err := os.OpenFile(filepath.Join(dir, "cgroup.subtree_control"), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(s)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// enableSubtreeControllers enables the controllers the settings need for
// cgroupPath: "memory.max" needs the memory controller. Errors are
// ignored: the writes that follow fail with a clear error if the
// controller is not available.
func enableSubtreeControllers(cgroupPath string, settings []CgroupSetting, levels CgroupLevels) {
	var ctrls []string
	for _, s := range settings {
		if ctrl, _, ok := strings.Cut(s.File, "."); ok && ctrl != "" && ctrl != "cgroup" && !slices.Contains(ctrls, ctrl) {
			ctrls = append(ctrls, ctrl)
		}
	}
	levels.enable(cgroupPath, ctrls)
}

// handsDown lists the controllers dir hands to the cgroups below it.
func handsDown(dir string) []string {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.subtree_control"))
	if err != nil {
		return nil
	}
	return strings.Fields(string(b))
}

// threadedControllers do not keep a process out of a cgroup that hands
// them down, as long as no cgroup below it is populated.
var threadedControllers = []string{"cpu", "cpuset", "perf_event", "pids"}

// releaseControllers makes dir enterable again. A service that was below
// it, or the payload it was delegated to, may have left it handing
// controllers down, and it would then refuse a process for good, as
// nothing takes them out. Only when no process is anywhere below:
// otherwise they enforce limits on something running. The cgroups stay.
// What was taken out is warned about: someone may have prepared it.
func releaseControllers(dir string, warn func(string)) {
	dir = filepath.Clean(dir)
	if validateCgroupPath(dir) != nil || dir == cgroupRoot {
		return
	}
	if !slices.ContainsFunc(handsDown(dir), func(c string) bool { return !slices.Contains(threadedControllers, c) }) {
		return
	}
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if err != nil || !slices.Contains(strings.Split(string(b), "\n"), "populated 0") {
		return
	}
	var dirs []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	// Deepest first: a cgroup keeps a controller a child still hands down.
	var out []string
	for _, d := range slices.Backward(dirs) {
		var ctrls []string
		for _, c := range handsDown(d) {
			if writeSubtreeControl(d, "-"+c) == nil {
				ctrls = append(ctrls, c)
			}
		}
		if len(ctrls) > 0 {
			out = append(out, fmt.Sprintf("%s (%s)", d, strings.Join(ctrls, " ")))
		}
	}
	if len(out) == 0 || warn == nil {
		return
	}
	more := ""
	if n := len(out) - 4; n > 0 {
		// The topmost, which is dir, comes last.
		out, more = out[n:], fmt.Sprintf(" and %d more below", n)
	}
	slices.Reverse(out)
	warn(fmt.Sprintf("took the controllers out of cgroup.subtree_control in %s%s, where nothing ran, "+
		"as the service could not enter its cgroup; limits set below no longer apply", strings.Join(out, ", "), more))
}

// innerProcessError explains err, the kernel's EBUSY to a process entering
// dir, when dir hands controllers down; nil when that is not the reason.
func innerProcessError(dir string, err error) error {
	ctrls := handsDown(dir)
	if len(ctrls) == 0 {
		return nil
	}
	return fmt.Errorf("cgroup %s gives controllers (%s) to the cgroups below it, where processes run, "+
		"and so cannot hold a process itself; stop them, or put this service in a cgroup of its own: %w",
		dir, strings.Join(ctrls, " "), err)
}
