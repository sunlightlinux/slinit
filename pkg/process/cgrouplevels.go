package process

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
	// Vacate, when set, moves what has come into Top since slinit left it
	// (a container's: "docker exec" starts there) out of the way; false
	// when there was nothing it could move.
	Vacate func() bool
	// Warn is told what a delegation did not get.
	Warn func(string)
}

func (p *ExecParams) cgroupLevels() CgroupLevels {
	return CgroupLevels{Top: p.CgroupTop, InSlice: p.CgroupInSlice, Held: p.CgroupHeld, Shared: p.CgroupShared,
		Vacate: p.CgroupVacate, Warn: p.Warn}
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
// Nothing is written when the cgroup has them all. What was refused, and is
// missing in cgroupPath, is returned by controller.
func (l CgroupLevels) enable(cgroupPath string, ctrls []string) map[string]error {
	have := AvailableControllers(cgroupPath)
	ctrls = slices.DeleteFunc(slices.Clone(ctrls), func(c string) bool { return slices.Contains(have, c) })
	if len(ctrls) == 0 {
		return nil
	}
	refused := make(map[string]error)
	for _, d := range l.above(cgroupPath) {
		for _, c := range ctrls {
			err := writeSubtreeControl(d, "+"+c)
			for range 5 {
				if !errors.Is(err, syscall.EBUSY) || d != l.Top || l.Vacate == nil || !l.Vacate() {
					break
				}
				err = writeSubtreeControl(d, "+"+c)
			}
			if err != nil && refused[c] == nil {
				refused[c] = err // names the file
			}
		}
	}
	if len(refused) > 0 {
		have = AvailableControllers(cgroupPath)
		maps.DeleteFunc(refused, func(c string, _ error) bool { return slices.Contains(have, c) })
	}
	return refused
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
// that a cgroup above it holds processes, or that enable was refused the
// controller; "" otherwise.
func (l CgroupLevels) whyNot(cgroupPath, file string, refused map[string]error) string {
	ctrl, _, _ := strings.Cut(file, ".")
	if slices.Contains(AvailableControllers(cgroupPath), ctrl) {
		return ""
	}
	for d := filepath.Dir(filepath.Clean(cgroupPath)); validateCgroupPath(d) == nil && d != cgroupRoot; d = filepath.Dir(d) {
		if l.Held == nil {
			break
		}
		if who := l.Held(d); who != "" {
			return fmt.Sprintf(" (%s itself is the cgroup of %s, so it cannot give the %s controller to a cgroup below it)", d, who, ctrl)
		}
	}
	if err := refused[ctrl]; err != nil {
		return fmt.Sprintf(" (the %s controller could not be enabled: %v)", ctrl, err)
	}
	return ""
}

// writeSubtreeControl writes a cgroup's cgroup.subtree_control. Never
// created: on a v1 or hybrid hierarchy there is none, and os.WriteFile
// left a plain file of that name.
var writeSubtreeControl = func(dir, s string) error {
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
// cgroupPath: "memory.max" needs the memory controller. What it returns
// tells why the writes that follow fail (whyNot).
func enableSubtreeControllers(cgroupPath string, settings []CgroupSetting, levels CgroupLevels) map[string]error {
	var ctrls []string
	for _, s := range settings {
		if ctrl, _, ok := strings.Cut(s.File, "."); ok && ctrl != "" && ctrl != "cgroup" && !slices.Contains(ctrls, ctrl) {
			ctrls = append(ctrls, ctrl)
		}
	}
	return levels.enable(cgroupPath, ctrls)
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

// How much of a tree of cgroups releaseControllers looks at. Whoever a
// cgroup is delegated to makes as many below it as he likes, and every
// other start waits for this one: 0.1 ms each, so 512 are some 50 ms. A
// container manager that died leaves a few for each container.
//
// A write costs 0.1 ms as well, but first the kernel waits, some 10 ms,
// for what the writes before it took out of the cgroups below. Written
// level by level, the deepest first, that is once for each level, so only
// maxReleaseLevels of them may hand controllers down: 5 took up to 75 ms,
// and are what a container that runs systemd leaves below a container
// manager's service (user@0.service below user-0.slice). The controllers of a
// cgroup go in one write; one at a time, each with its wait, only when the
// kernel refuses that, and maxReleaseSingle times in the whole tree.
const (
	maxReleaseCgroups = 512
	maxReleaseDepth   = 64
	maxReleaseLevels  = 5
	maxReleaseSingle  = 2
)

// releaseControllers makes dir enterable again. A service that was below
// it, or the payload it was delegated to, may have left it handing
// controllers down, and it would then refuse a process for good, as
// nothing takes them out. Only when no process is anywhere below:
// otherwise they enforce limits on something running. The cgroups stay.
// What was taken out is warned about: someone may have prepared it.
//
// An error means that too much is below dir to look at: nothing was
// changed, and a process would be refused.
func releaseControllers(dir string, warn func(string)) error {
	dir = filepath.Clean(dir)
	if validateCgroupPath(dir) != nil || dir == cgroupRoot {
		return nil
	}
	if !slices.ContainsFunc(handsDown(dir), func(c string) bool { return !slices.Contains(threadedControllers, c) }) {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if err != nil || !slices.Contains(strings.Split(string(b), "\n"), "populated 0") {
		return nil
	}
	dirs, all := cgroupsBelow(dir, maxReleaseCgroups, maxReleaseDepth)
	if !all {
		return fmt.Errorf("cgroup %s hands controllers down, so no process can enter it, and they are not taken out: "+
			"there are more than %d cgroups below it, or more than %d levels; remove them", dir, maxReleaseCgroups, maxReleaseDepth)
	}
	hands := make(map[string][]string)
	for _, d := range dirs {
		ctrls := handsDown(d)
		if len(ctrls) == 0 {
			continue
		}
		hands[d] = ctrls
		if level := strings.Count(d[len(dir):], "/") + 1; level > maxReleaseLevels {
			return fmt.Errorf("cgroup %s hands controllers down, so no process can enter it, and they are not taken out: "+
				"the cgroups below it hand them down over more than %d levels; remove them", dir, maxReleaseLevels)
		}
	}
	// Deepest first: a cgroup keeps a controller a child still hands down.
	var out []string
	single := 0
	for _, d := range slices.Backward(dirs) {
		ctrls := hands[d]
		if len(ctrls) > 0 && writeSubtreeControl(d, "-"+strings.Join(ctrls, " -")) != nil {
			// All or nothing: one of them cannot go.
			ctrls = slices.DeleteFunc(ctrls, func(c string) bool {
				single++
				return single > maxReleaseSingle || writeSubtreeControl(d, "-"+c) != nil
			})
		}
		if len(ctrls) > 0 {
			out = append(out, fmt.Sprintf("%s (%s)", d, strings.Join(ctrls, " ")))
		}
	}
	if len(out) == 0 || warn == nil {
		return nil
	}
	more := ""
	if n := len(out) - 4; n > 0 {
		// The topmost, which is dir, comes last.
		out, more = out[n:], fmt.Sprintf(" and %d more below", n)
	}
	slices.Reverse(out)
	warn(fmt.Sprintf("took the controllers out of cgroup.subtree_control in %s%s, where nothing ran, "+
		"as the service could not enter its cgroup; limits set below no longer apply", strings.Join(out, ", "), more))
	return nil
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
