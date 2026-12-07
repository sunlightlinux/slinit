package service

import (
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/internal/util"
)

// leftoverListMax bounds how many left-over processes a start names.
const leftoverListMax = 5

// leftoverReadMax bounds the read of cgroup.procs: one read, enough for
// several hundred pids, whatever the cgroup holds.
const leftoverReadMax = 4096

// warnLeftoverProcesses is systemd's unit_warn_leftover_processes at a
// start: with kill-mode = process or mixed a stop may leave processes
// in the service's cgroup on purpose, and a start that finds some says
// so, one line each, as "left-over process PID (COMM) in control group
// while starting". Only for a cgroup of the service's own, with one
// bounded read of its cgroup.procs (its sub-cgroups are not walked);
// nothing is killed and the start goes on. Caller holds queueMu.
func (sr *ServiceRecord) warnLeftoverProcesses() {
	switch sr.killMode {
	case KillModeProcess, KillModeMixed:
	default:
		return
	}
	path := sr.OwnCgroupPath()
	if path == "" {
		return
	}
	f, err := os.Open(path + "/cgroup.procs")
	if err != nil {
		return
	}
	buf := make([]byte, leftoverReadMax)
	n, _ := io.ReadFull(f, buf)
	f.Close()
	pids, more := leftoverPIDs(buf[:n])
	for _, pid := range pids {
		logWarn(sr.services.logger, "Service '%s': left-over process %d (%s) in control group while starting",
			sr.serviceName, pid, procComm(pid))
	}
	if more > 0 {
		logWarn(sr.services.logger, "Service '%s': %d more left-over processes in control group while starting",
			sr.serviceName, more)
	}
}

// leftoverPIDs reads cgroup.procs content: the first leftoverListMax
// pids, and how many more there are. A partial last line (the read was
// cut short) is not a pid.
func leftoverPIDs(procs []byte) (pids []int, more int) {
	text := string(procs)
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	} else {
		text = ""
	}
	for _, f := range strings.Fields(text) {
		pid, err := strconv.Atoi(f)
		if err != nil || pid <= 0 {
			continue
		}
		if len(pids) == leftoverListMax {
			more++
			continue
		}
		pids = append(pids, pid)
	}
	return pids, more
}

// procComm is the process's command name, or "n/a" as systemd prints
// for one it cannot read. The process chose the name (PR_SET_NAME), so
// control characters, newline included, are escaped as \xHH before it
// reaches the console and the logs.
func procComm(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	if err != nil {
		return "n/a"
	}
	comm := strings.TrimSpace(string(b))
	return strings.ReplaceAll(util.EscapeControls(comm), "\n", `\x0a`)
}
