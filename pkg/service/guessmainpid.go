package service

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// guessMainPIDFromCgroup implements systemd GuessMainPID= for
// bgprocess services that lack a pid-file. Reads cgroup.procs and
// returns the first non-slinit pid. "non-slinit" here means "not our
// own pid" — the launcher already exited by the time this runs, so
// the only remaining processes in the cgroup are the daemon and any
// grandchildren it spawned. We pick the numerically-lowest pid,
// which is systemd's convention (approximates "the earliest fork
// still alive" without racing on /proc timestamps).
//
// Returns an error when the cgroup is empty, missing, or the file
// can't be parsed — the caller treats that as PIDResultFailed.
//
// A delegated service with delegate-subgroup starts its main process in
// the subgroup (mainCgroupPath), and cgroup.procs lists only a cgroup's
// own processes: the service's cgroup would show none. systemd looks
// there regardless and fails such a start; slinit looks where it put
// the process.
func guessMainPIDFromCgroup(cgPath string) (int, error) {
	if cgPath == "" {
		return 0, fmt.Errorf("guess-main-pid: no delegated cgroup — set cgroup = or slice = for this service")
	}
	data, err := os.ReadFile(cgPath + "/cgroup.procs")
	if err != nil {
		return 0, fmt.Errorf("guess-main-pid: read cgroup.procs: %w", err)
	}
	self := os.Getpid()
	best := -1
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		n, perr := strconv.Atoi(line)
		if perr != nil || n <= 0 || n == self {
			continue
		}
		if best == -1 || n < best {
			best = n
		}
	}
	if best == -1 {
		return 0, fmt.Errorf("guess-main-pid: cgroup.procs contained no candidate pid")
	}
	return best, nil
}

// delegated reports whether the service's cgroup is delegated to it:
// delegate is set and the last start did not have to skip it.
func (sr *ServiceRecord) delegated() bool { return sr.delegate && !sr.delegateSkipped.Load() }

// resetDelegateSkipped is called as a start begins: whether this one
// can delegate is for its own DelegateCgroup to find out.
func (sr *ServiceRecord) resetDelegateSkipped() { sr.delegateSkipped.Store(false) }

// mainCgroupPath is the cgroup the main process was started in: the
// service's own, or its delegate-subgroup inside it.
func (sr *ServiceRecord) mainCgroupPath() string {
	p := sr.OwnCgroupPath()
	if p != "" && sr.delegated() && sr.delegateSubgroup != "" {
		return p + "/" + sr.delegateSubgroup
	}
	return p
}
