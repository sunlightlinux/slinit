package main

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// svcProcs is what whoami needs of a service: its name, its cgroup of
// its own (show's ControlGroup, "" without one) and its main PID.
type svcProcs struct {
	name, controlGroup string
	pid                int
}

// cmdWhoami implements `slinitctl whoami [PID...]`, systemctl whoami:
// the service each process belongs to, slinitctl's own when no PID is
// given (a script asking which service runs it).
func cmdWhoami(conn net.Conn, args []string) error {
	pids := []int{os.Getpid()}
	if len(args) > 0 {
		pids = pids[:0]
		for _, a := range args {
			n, err := strconv.Atoi(a)
			if err != nil || n <= 0 {
				return usagef("whoami: %q is no PID", a)
			}
			pids = append(pids, n)
		}
	}
	conn = bufferedConn{conn, bufio.NewReaderSize(conn, 64<<10)}
	entries, err := listServiceEntries(conn)
	if err != nil {
		return err
	}
	svcs := make([]svcProcs, 0, len(entries))
	for _, e := range entries {
		body, err := showBody(conn, e.Name)
		if errors.Is(err, errNotLoaded) {
			continue
		}
		if err != nil {
			return err
		}
		svcs = append(svcs, svcProcs{name: e.Name, controlGroup: showValue(body, "ControlGroup"), pid: int(e.PID)})
	}
	// A name per PID found, in order; the PIDs that belong to none are
	// the error (exit 1), as systemctl whoami fails for them.
	var errs []error
	for _, pid := range pids {
		name, err := serviceOfPID(pid, svcs, "/proc")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintln(&stdout, name)
	}
	return errors.Join(errs...)
}

// serviceOfPID finds the service pid belongs to. A service with a cgroup
// of its own owns every process in it and below (the deepest such cgroup
// wins: a slice holds its services' cgroups); a process outside them all
// belongs to the service whose main process it is, or descends from.
func serviceOfPID(pid int, svcs []svcProcs, procRoot string) (string, error) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	if _, err := os.Stat(dir); err != nil {
		return "", fmt.Errorf("no process %d", pid)
	}
	if cg := procCgroup(filepath.Join(dir, "cgroup")); cg != "" {
		best, bestLen := "", 0
		for _, s := range svcs {
			g := s.controlGroup
			if g == "" || g == "/" {
				continue
			}
			if (cg == g || strings.HasPrefix(cg, g+"/")) && len(g) > bestLen {
				best, bestLen = s.name, len(g)
			}
		}
		if best != "" {
			return best, nil
		}
	}
	// Only a service without a cgroup of its own can own a process by
	// descent: one with its own cgroup holds its processes there, and a
	// descendant outside it was moved out on purpose (an sshd session's
	// shell, now in the session's scope) and is not the service's.
	byPID := map[int]string{}
	for _, s := range svcs {
		if s.pid > 0 && (s.controlGroup == "" || s.controlGroup == "/") {
			byPID[s.pid] = s.name
		}
	}
	// Up the parent chain, bounded; PID 1 is slinit itself, not a service.
	for p, i := pid, 0; p > 1 && i < 128; i++ {
		if name, ok := byPID[p]; ok {
			return name, nil
		}
		p = procPPid(filepath.Join(procRoot, strconv.Itoa(p), "status"))
	}
	return "", fmt.Errorf("process %d belongs to no service", pid)
}

// procCgroup is a process's cgroup v2 path ("0::" line), "" if none.
func procCgroup(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return p
		}
	}
	return ""
}

// procPPid is a process's parent PID from its status file, 0 if unknown.
func procPPid(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "PPid:"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}
