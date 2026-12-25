package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// sysCgroup is where a system instance makes its slices.
type sysCgroup struct {
	root string // "": nowhere, slice settings are ignored
	top  string // the highest cgroup whose controllers it hands down
	err  error  // why limits will not apply, or no slice is made
	left int    // processes that could not be moved into init.scope
	// The controllers that could not be handed down, and why.
	refused error
	vacate  func() bool // process.CgroupLevels.Vacate, nil: nothing was moved
	late    bool        // no cgroup v2 is mounted yet: to be asked again
}

const cgroupMount = "/sys/fs/cgroup"

// systemCgroup finds the cgroup a system instance has for itself.
//
// PID 1 of a machine has the whole hierarchy. A container's has the cgroup
// its manager put it in, which is not the kernel's root cgroup even when a
// cgroup namespace shows it as "/": it cannot hold processes and hand a
// controller like memory down to a slice, and once it hands down pids or
// cpu, no process can be started in a cgroup below it at all (EOPNOTSUPP).
// Without a cgroup namespace /sys/fs/cgroup is the host's own hierarchy,
// where nothing is this instance's to make.
//
// So, as systemd does (CONTAINER_INTERFACE, manager_setup_cgroup), slinit
// moves itself and what else runs in that cgroup into init.scope below it,
// and makes the slices beside that. Services without a cgroup setting run
// in init.scope with it. The controllers are handed down at once: a cgroup
// that does this takes no process, so what "docker exec" or a health check
// starts goes to init.scope as well (runc and crun fall back to the cgroup
// of PID 1). Otherwise it would keep the next service with a limit from its
// controller. Not cpu, when there is another: on a kernel with
// CONFIG_RT_GROUP_SCHED it can take realtime from everything in init.scope,
// so it waits for a service that asks for it. What came in all the same is
// moved then (vacate).
//
// An instance that is not PID 1 does this only in a container whose PID 1
// is in the same cgroup (docker run --init). Elsewhere its cgroup is
// another manager's, or a login's.
//
// Where a service mounts the hierarchy (a machine's PID 1; a container of
// slinit-nspawn), it is asked again when a service with a cgroup starts.
//
// proc and mount are /proc and /sys/fs/cgroup, parameters for the tests.
func systemCgroup(proc, mount string, isPID1 bool) sysCgroup {
	whole := sysCgroup{root: mount}
	if isPID1 {
		whole.top = mount
	}
	unmounted := whole
	unmounted.late = isPID1
	own, ok := cgroupV2Of(filepath.Join(proc, "self", "cgroup"))
	if !ok {
		return unmounted // or cgroup v1
	}
	if _, err := os.Stat(filepath.Join(mount, "cgroup.controllers")); err != nil {
		return unmounted // or a hybrid hierarchy
	}
	if !isPID1 {
		if first, ok := cgroupV2Of(filepath.Join(proc, "1", "cgroup")); !ok || first != own || (own != "/" && own != "/init.scope") {
			return whole
		}
	}
	if strings.HasPrefix(own, "/..") {
		return sysCgroup{err: errors.New("its own cgroup is outside of its cgroup namespace")}
	}
	dir := filepath.Join(mount, own)
	in := dir
	if filepath.Base(dir) == "init.scope" {
		dir = filepath.Dir(dir) // started again, after a soft-reboot
	}
	// The root cgroup alone has no cgroup.type.
	typ, err := os.ReadFile(filepath.Join(dir, "cgroup.type"))
	if errors.Is(err, os.ErrNotExist) {
		if _, serr := os.Stat(filepath.Join(dir, "cgroup.procs")); serr != nil {
			return sysCgroup{err: fmt.Errorf("its own cgroup %s is not mounted here", own)}
		}
		return whole
	}
	if t := strings.TrimSpace(string(typ)); err != nil || t == "threaded" || t == "domain invalid" {
		return sysCgroup{err: fmt.Errorf("cgroup %s is of the type %q, which has no domain cgroups below it", dir, t)}
	}
	// A cgroup namespace made without a cgroup2 mount of its own shows
	// someone else's hierarchy here, where "/" is not this one's.
	if b, err := os.ReadFile(filepath.Join(in, "cgroup.procs")); err != nil ||
		!slices.Contains(strings.Fields(string(b)), strconv.Itoa(os.Getpid())) {
		return sysCgroup{err: fmt.Errorf("%s is not of its own cgroup namespace", mount)}
	}
	if in == dir {
		if err := takeControllersOut(dir); err != nil {
			return sysCgroup{err: err}
		}
	}
	left, err := enterInitScope(dir)
	if errors.Is(err, syscall.EROFS) || errors.Is(err, os.ErrPermission) {
		// Not handed to the container, as is the default of most. No slice
		// can be made anywhere, and each service with a limit says that it
		// runs without: as before slinit looked.
		whole.err = err
		return whole
	} else if err != nil {
		return sysCgroup{err: err}
	}
	vacate := func() bool { moved, _ := emptyIntoInitScope(dir); return moved > 0 }
	return sysCgroup{root: dir, top: dir, left: left, vacate: vacate, refused: handControllersDown(dir, vacate)}
}

// takeControllersOut undoes what an earlier slinit in this cgroup, which
// stayed in it, has handed down: pids or cpu, which the kernel allows there
// and which leave every cgroup below without use ("domain invalid"),
// init.scope too. Only while nothing runs below.
func takeControllersOut(dir string) error {
	b, _ := os.ReadFile(filepath.Join(dir, "cgroup.subtree_control"))
	ctrls := strings.Fields(string(b))
	if len(ctrls) == 0 {
		return nil
	}
	below, _ := filepath.Glob(filepath.Join(dir, "*", "cgroup.events"))
	for _, f := range below {
		if ev, err := os.ReadFile(f); err == nil && slices.Contains(strings.Split(string(ev), "\n"), "populated 1") {
			return fmt.Errorf("cgroup %s, where slinit is, hands %s down to %s, where processes run",
				dir, strings.Join(ctrls, " "), filepath.Dir(f))
		}
	}
	err := writeCgroup(filepath.Join(dir, "cgroup.subtree_control"), "-"+strings.Join(ctrls, " -"))
	if errors.Is(err, syscall.EROFS) || errors.Is(err, os.ErrPermission) {
		return nil // enterInitScope finds the same
	}
	return err
}

// handControllersDown enables the controllers of dir for the cgroups below,
// cpu only when there is no other.
func handControllersDown(dir string, vacate func() bool) error {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.controllers"))
	if err != nil {
		return err
	}
	ctrls := strings.Fields(string(b))
	if len(ctrls) > 1 {
		ctrls = slices.DeleteFunc(ctrls, func(c string) bool { return c == "cpu" })
	}
	var refused []error
	for _, c := range ctrls {
		err := writeCgroup(filepath.Join(dir, "cgroup.subtree_control"), "+"+c)
		if errors.Is(err, syscall.EBUSY) && vacate() {
			err = writeCgroup(filepath.Join(dir, "cgroup.subtree_control"), "+"+c)
		}
		if err != nil {
			refused = append(refused, fmt.Errorf("%s: %w", c, err))
		}
	}
	return errors.Join(refused...)
}

// cgroupV2Of reads the cgroup v2 path from a /proc/PID/cgroup.
func cgroupV2Of(file string) (string, bool) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	for line := range strings.Lines(string(b)) {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.TrimSuffix(p, "\n"), true
		}
	}
	return "", false
}

// enterInitScope moves every process of the cgroup dir into its init.scope
// and returns how many could not be. That this process could not is the
// error.
func enterInitScope(dir string) (left int, err error) {
	scope := filepath.Join(dir, "init.scope")
	made := true
	if err := os.Mkdir(scope, 0o755); errors.Is(err, os.ErrExist) {
		made = false
	} else if err != nil {
		return 0, err
	}
	self := strconv.Itoa(os.Getpid())
	if err := moveToCgroup(scope, self); err != nil {
		if made {
			os.Remove(scope)
		}
		return 0, fmt.Errorf("moving into %s: %w", scope, err)
	}
	_, left = emptyIntoInitScope(dir)
	return left, nil
}

// emptyIntoInitScope moves the other processes of dir into its init.scope and
// returns how many it has moved and how many stay.
func emptyIntoInitScope(dir string) (n, left int) {
	scope, self := filepath.Join(dir, "init.scope"), strconv.Itoa(os.Getpid())
	// One may fork while it is moved. "0" is one of another PID namespace.
	for range 10 {
		b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
		if err != nil {
			break
		}
		left = len(strings.Fields(string(b)))
		pids := slices.DeleteFunc(strings.Fields(string(b)), func(p string) bool { return p == self || p == "0" })
		moved := 0
		for _, p := range pids {
			if moveToCgroup(scope, p) == nil {
				moved++
			}
		}
		if n += moved; moved == 0 {
			break
		}
	}
	return n, left
}

var moveToCgroup = func(dir, pid string) error {
	return writeCgroup(filepath.Join(dir, "cgroup.procs"), pid)
}

var writeCgroup = func(file, s string) error {
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(s)
	return errors.Join(err, f.Close())
}
