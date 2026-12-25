package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// setCgroupRoots tells set where slices are made and the highest cgroup
// whose controllers it may hand down. A system instance has what
// systemCgroup found: the whole hierarchy as PID 1 of a machine, its own
// cgroup in a container. A user instance (userRoot not nil) makes its slices under its own cgroup,
// as systemd --user does under user@UID.service, when that was delegated
// to it; otherwise slice settings are ignored and its services stay in its
// cgroup. A system instance that is not PID 1 makes slices at the root but
// leaves what is above a service's parent to the manager that has it.
func setCgroupRoots(set *service.ServiceSet, sys sysCgroup, userRoot func() (string, error)) (string, error) {
	if userRoot != nil {
		root, err := userRoot()
		set.SetSliceRoot(root)
		set.SetCgroupTop(root)
		return root, err
	}
	set.SetSliceRoot(sys.root)
	set.SetCgroupTop(sys.top)
	set.SetCgroupVacate(sys.vacate)
	return sys.root, sys.err
}

// userSliceRoot is the cgroup a user instance makes its slices under: its
// own, as systemd --user makes its slices under user@UID.service — when
// that cgroup was delegated to it.
//
// Delegated means what slinit's delegate = ... (and systemd's Delegate=)
// leave behind: the cgroup directory, its cgroup.procs and its
// cgroup.subtree_control owned by the instance's user. Being able to
// write there is no proof: root can write any cgroup, and a cgroup that
// belongs to a PID-1 service, a login scope or another instance must not
// grow slices that its owner would then fail to remove, or kill. So:
//   - root's instance gets no slices (uid 0 owns every cgroup);
//   - a cgroup already named init.scope is someone else's init.scope —
//     an instance started from inside another one's — not one to use;
//   - the three files must be owned by uid.
//
// cgroup v2 forbids a cgroup that holds processes from also handing
// controllers to children, so the instance then moves itself into an
// init.scope child, as systemd --user does, and enables in its cgroup the
// controllers it was given, so the slices' limits apply.
//
// cgroupFile and cgroupRoot are /proc/self/cgroup and /sys/fs/cgroup,
// parameters for the tests; pid and uid are the instance's. On any
// failure it returns "" (slices off) and why.
func userSliceRoot(cgroupFile, cgroupRoot string, pid, uid int) (string, error) {
	if uid == 0 {
		return "", errors.New("a root instance does not take a cgroup as delegated")
	}
	b, err := os.ReadFile(cgroupFile)
	if err != nil {
		return "", err
	}
	own := ""
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			own = p
			break
		}
	}
	if own == "" || own == "/" {
		return "", errors.New("not in a cgroup v2 subtree of its own")
	}
	root := filepath.Join(cgroupRoot, own)
	if filepath.Base(root) == "init.scope" {
		// Started into the init.scope of a delegated cgroup (the
		// service's delegate-subgroup = init.scope, as systemd's
		// user@.service does): the parent is the instance's, provided
		// the instance is alone in it. Another process there is the
		// manager whose init.scope this is - an instance started from
		// inside another one - whose slices are not this one's.
		parent := filepath.Dir(root)
		if err := ownedBy(parent, uid); err != nil {
			return "", err
		}
		if b, err := os.ReadFile(filepath.Join(root, "cgroup.procs")); err != nil {
			return "", err
		} else if f := strings.Fields(string(b)); len(f) != 1 || f[0] != strconv.Itoa(pid) {
			return "", fmt.Errorf("%s is another manager's init.scope", root)
		}
		enableDelegatedControllers(parent)
		return parent, nil
	}
	if err := ownedBy(root, uid); err != nil {
		return "", err
	}
	scope := filepath.Join(root, "init.scope")
	if err := os.Mkdir(scope, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("%s: %w", root, err)
	}
	f, err := os.OpenFile(filepath.Join(scope, "cgroup.procs"), os.O_WRONLY, 0)
	if err != nil {
		os.Remove(scope)
		return "", fmt.Errorf("%s: %w", scope, err)
	}
	_, werr := f.WriteString(strconv.Itoa(pid))
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(scope)
		return "", fmt.Errorf("moving into %s: %w", scope, errors.Join(werr, cerr))
	}
	enableDelegatedControllers(root)
	return root, nil
}

// enableDelegatedControllers hands the controllers the instance's cgroup
// has (cgroup.controllers) down to its children, so a slice's limits
// apply. Best effort, one at a time: a controller the kernel refuses
// here (EBUSY while another process is still in the cgroup itself)
// leaves the others, and is named in the log.
func enableDelegatedControllers(root string) {
	b, err := os.ReadFile(filepath.Join(root, "cgroup.controllers"))
	if err != nil {
		return
	}
	var refused []string
	for _, c := range strings.Fields(string(b)) {
		f, err := os.OpenFile(filepath.Join(root, "cgroup.subtree_control"), os.O_WRONLY, 0)
		if err != nil {
			refused = append(refused, c)
			continue
		}
		if _, werr := f.WriteString("+" + c); werr != nil {
			refused = append(refused, c+" ("+werr.Error()+")")
		}
		f.Close()
	}
	if len(refused) > 0 {
		fmt.Fprintf(os.Stderr, "slinit: controllers not handed to the slices: %s; their limits will not apply\n", strings.Join(refused, ", "))
	}
}

// ownedBy checks what delegation leaves: the cgroup directory, its
// cgroup.procs and its cgroup.subtree_control owned by uid.
func ownedBy(dir string, uid int) error {
	for _, p := range []string{dir, filepath.Join(dir, "cgroup.procs"), filepath.Join(dir, "cgroup.subtree_control")} {
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != uid {
			return fmt.Errorf("%s is not delegated to uid %d", p, uid)
		}
	}
	return nil
}
