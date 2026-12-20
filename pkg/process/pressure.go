package process

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// PressureWatch is systemd's MemoryPressureWatch= (and the CPU and IO
// ones) for one resource: the service is told, through
// $<RES>_PRESSURE_WATCH, which PSI file of its own cgroup to watch, and
// through $<RES>_PRESSURE_WRITE, the trigger to write into it.
// sd-event's sd_event_add_memory_pressure() and GLib's GMemoryMonitor
// read the pair.
type PressureWatch struct {
	// Resource is "memory", "cpu" or "io".
	Resource string
	// Off tells the service not to watch: $<RES>_PRESSURE_WATCH is
	// /dev/null and there is no trigger.
	Off bool
	// Threshold is the stall time per window that fires the trigger;
	// 0 is systemd's default.
	Threshold time.Duration
}

// systemd's PRESSURE_DEFAULT_* (psi-util.h).
const (
	pressureDefaultThreshold = 200 * time.Millisecond
	pressureWindow           = 2 * time.Second
)

// PressureFile is the PSI file of resource in cgroup.
func PressureFile(cgroup, resource string) string {
	return cgroup + "/" + resource + ".pressure"
}

// pressureWrite is $<RES>_PRESSURE_WRITE: base64 of the trigger line,
// its NUL included, as systemd encodes it (exec-invoke.c).
func pressureWrite(threshold time.Duration) string {
	usec := threshold.Microseconds()
	switch {
	case threshold == 0:
		usec = pressureDefaultThreshold.Microseconds()
	case usec < 1:
		usec = 1
	case usec > pressureWindow.Microseconds():
		usec = pressureWindow.Microseconds()
	}
	line := fmt.Sprintf("some %d %d\x00", usec, pressureWindow.Microseconds())
	return base64.StdEncoding.EncodeToString([]byte(line))
}

// pressureSupported reports whether the kernel accounts pressure. The
// files exist even with PSI off (psi=0), so they are read, as systemd's
// is_pressure_supported does: a read refused with EOPNOTSUPP is no PSI.
// Only that answer, or a missing file, is kept; any other error (out of
// file descriptors) says nothing about the kernel and is asked again.
var pressureSupported = func() bool {
	pressureMu.Lock()
	defer pressureMu.Unlock()
	if pressureKnown {
		return pressureHave
	}
	for _, r := range []string{"cpu", "io", "memory"} {
		if _, err := os.ReadFile("/proc/pressure/" + r); err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EOPNOTSUPP) {
				pressureKnown, pressureHave = true, false
			}
			return false
		}
	}
	pressureKnown, pressureHave = true, true
	return true
}

var (
	pressureMu                  sync.Mutex
	pressureKnown, pressureHave bool
)

// chmodChownPressure gives the service's user the PSI file, which a
// trigger is written into; tests fake it.
var chmodChownPressure = func(path string, uid, gid int) error {
	if err := os.Chmod(path, 0o644); err != nil {
		return err
	}
	if uid < 0 && gid < 0 {
		return nil
	}
	return os.Chown(path, uid, gid)
}

// pressureEnv is the environment for p.Pressure, once p.CgroupPath
// exists. A file that cannot be handed to the service's user is left
// out, with no variable: the service would not be able to write its
// trigger (systemd drops it the same way). Each variable stands alone,
// as in systemd: one the service's own environment sets is left as it
// set it, and one its unset-environment names (p.PressureUnset) is not
// set.
func pressureEnv(p ExecParams, own []string) []string {
	if len(p.Pressure) == 0 || !pressureSupported() {
		return nil
	}
	uid, gid := -1, -1
	// Their IDs on the host; a map without them has failed the start.
	ids, _ := p.userNSIDs()
	if ids.uid != 0 {
		uid = int(ids.uid)
	}
	if ids.gid != 0 {
		gid = int(ids.gid)
	}
	var env []string
	add := func(name, value string) {
		if !envHas(own, name) && !slices.Contains(p.PressureUnset, name) {
			env = append(env, name+"="+value)
		}
	}
	for _, w := range p.Pressure {
		res := strings.ToUpper(w.Resource)
		if w.Off {
			add(res+"_PRESSURE_WATCH", "/dev/null")
			continue
		}
		if p.CgroupPath == "" {
			continue
		}
		path := PressureFile(p.CgroupPath, w.Resource)
		if err := chmodChownPressure(path, uid, gid); err != nil {
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
				fmt.Fprintf(os.Stderr, "slinit: %s: %s: %v; not watched\n", p.ServiceName, path, err)
			}
			continue
		}
		add(res+"_PRESSURE_WATCH", path)
		add(res+"_PRESSURE_WRITE", pressureWrite(w.Threshold))
	}
	return env
}

// pressureWritable are the PSI files protect-control-groups must leave
// writable, as systemd keeps them (exec-invoke.c's access mounts).
func pressureWritable(p ExecParams) []string {
	if !p.ProtectControlGroups || p.CgroupPath == "" {
		return nil
	}
	var out []string
	for _, w := range p.Pressure {
		if !w.Off {
			out = append(out, PressureFile(p.CgroupPath, w.Resource))
		}
	}
	return out
}

func envHas(env []string, key string) bool {
	for _, e := range env {
		if strings.HasPrefix(e, key+"=") {
			return true
		}
	}
	return false
}
