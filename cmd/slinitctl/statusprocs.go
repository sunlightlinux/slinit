package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// showValue returns key's value in a show body, or "".
func showValue(body, key string) string {
	for _, line := range strings.Split(body, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// printProcesses is status's process section, as systemctl status's
// CGroup tree. A service with a cgroup of its own (show's ControlGroup)
// lists every process in it, a daemon that double-forked out of the main
// process's tree included. One without lists the main process and its
// descendants only: the cgroup it runs in is the daemon's or a shared
// one, and listing that showed every other process in it — for a user
// instance, the whole login session — as the service's.
//
// cgroupRoot and procRoot are /sys/fs/cgroup and /proc, parameters for
// the tests. Silent when nothing can be read.
func printProcesses(w io.Writer, mainPID int, controlGroup, cgroupRoot, procRoot string) {
	if controlGroup != "" && controlGroup != "/" {
		if pids := cgroupSubtreeProcs(filepath.Join(cgroupRoot, controlGroup)); len(pids) > 0 {
			fmt.Fprintf(w, "\n  CGroup: %s\n", controlGroup)
			printProcList(w, pids, procRoot)
			return
		}
	}
	pids := descendants(mainPID, procRoot)
	if len(pids) == 0 {
		return
	}
	fmt.Fprintf(w, "\n  Processes: (no cgroup of its own: the main process and its children)\n")
	strs := make([]string, len(pids))
	for i, p := range pids {
		strs[i] = strconv.Itoa(p)
	}
	printProcList(w, strs, procRoot)
}

func printProcList(w io.Writer, pids []string, procRoot string) {
	for i, pstr := range pids {
		branch := "├─"
		if i == len(pids)-1 {
			branch = "└─"
		}
		fmt.Fprintf(w, "    %s%s %s\n", branch, pstr, printable(procLabel(procRoot, pstr)))
	}
}

// procLabel is the command line, as systemctl shows it, or the comm.
func procLabel(procRoot, pid string) string {
	if b, err := os.ReadFile(filepath.Join(procRoot, pid, "cmdline")); err == nil && len(b) > 0 {
		if cl := strings.ReplaceAll(strings.TrimRight(string(b), "\x00"), "\x00", " "); cl != "" {
			return cl
		}
	}
	if b, err := os.ReadFile(filepath.Join(procRoot, pid, "comm")); err == nil {
		return strings.TrimRight(string(b), "\n")
	}
	return "?"
}

// descendants returns pid and every process below it, pid first, then
// in ascending order. A pid that is gone gives nothing. The kernel lists the
// children of a process where it is built with CONFIG_PROC_CHILDREN; without
// that, they are found by the parent links in procRoot/*/stat, a look at
// every process there is.
func descendants(pid int, procRoot string) []int {
	if _, err := os.Stat(filepath.Join(procRoot, strconv.Itoa(pid))); err != nil {
		return nil
	}
	children := func(p int) []int { return listedChildren(p, procRoot) }
	self := strconv.Itoa(pid)
	if _, err := os.Stat(filepath.Join(procRoot, self, "task", self, "children")); err != nil {
		byParent := childrenByParent(procRoot)
		children = func(p int) []int { return byParent[p] }
	}
	out := []int{pid}
	seen := map[int]bool{pid: true}
	for queue := []int{pid}; len(queue) > 0; queue = queue[1:] {
		for _, c := range children(queue[0]) {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
				queue = append(queue, c)
			}
		}
	}
	sort.Ints(out[1:])
	return out
}

// listedChildren reads the children of each thread of pid.
func listedChildren(pid int, procRoot string) (pids []int) {
	files, _ := filepath.Glob(filepath.Join(procRoot, strconv.Itoa(pid), "task", "*", "children"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, w := range strings.Fields(string(b)) {
			if p, err := strconv.Atoi(w); err == nil {
				pids = append(pids, p)
			}
		}
	}
	return pids
}

// childrenByParent finds the children of every process in procRoot.
func childrenByParent(procRoot string) map[int][]int {
	children := map[int][]int{}
	entries, _ := os.ReadDir(procRoot)
	for _, e := range entries {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pp, ok := statPPid(filepath.Join(procRoot, e.Name(), "stat")); ok {
			children[pp] = append(children[pp], p)
		}
	}
	return children
}

// statPPid reads the parent pid from a /proc/PID/stat line. The comm
// field is in parentheses and may hold spaces or ')', so the fields are
// counted from the last ')'.
func statPPid(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 2 {
		return 0, false
	}
	pp, err := strconv.Atoi(f[1]) // f[0] is the state
	return pp, err == nil
}

// printBufferedLog prints the last n lines of the service's buffered
// output (log-type = buffer, what catlog prints) when the journal had
// nothing to show: status used to show no output at all then. It
// reports whether the service keeps such a log (catlog's NAK is no),
// whether or not there was anything in it yet.
func printBufferedLog(conn net.Conn, handle uint32, n int) bool {
	if err := control.WritePacket(conn, control.CmdCatLog, control.EncodeCatLogRequest(handle, false)); err != nil {
		return true
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return true
	}
	if rply != control.RplySvcLog {
		return rply != control.RplyNAK
	}
	_, data, err := control.DecodeSvcLog(payload)
	if err != nil || len(data) == 0 {
		return true
	}
	lines := lastLines(data, n)
	fmt.Fprintf(&stdout, "\n  Log (last %d of the buffered output; slinitctl catlog for all):\n", len(lines))
	for _, l := range lines {
		fmt.Fprintf(&stdout, "    %s\n", printable(l))
	}
	return true
}

// printable replaces control characters (an escape sequence in a
// service's output would otherwise act on the operator's terminal) with
// '?'; a tab stays.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\t') || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '?'
		}
		return r
	}, s)
}

// lastLines returns up to n final lines of data, without the newlines.
func lastLines(data []byte, n int) []string {
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// lazyShow fetches a service's show body on first use and keeps it, so
// status asks the daemon at most once however many lines read from it.
type lazyShow struct {
	conn    net.Conn
	handle  uint32
	fetched bool
	body    string
	ok      bool
}

func (l *lazyShow) get() (string, bool) {
	if !l.fetched {
		l.fetched = true
		if err := control.WritePacket(l.conn, control.CmdServiceShow, control.EncodeHandle(l.handle)); err == nil {
			if r, p, err := readReply(l.conn); err == nil && r == control.RplyServiceShow {
				l.body, l.ok = string(p), true
			}
		}
	}
	return l.body, l.ok
}

func (l *lazyShow) value(key string) string {
	body, _ := l.get()
	return showValue(body, key)
}

func (l *lazyShow) keys(names ...string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		if v := l.value(n); v != "" {
			out[n] = v
		}
	}
	return out
}

// cgroupSubtreeProcs lists the processes of a cgroup and of the cgroups
// below it, as systemctl status shows a unit's whole tree: a delegated
// service (a user instance sits in its init.scope, its services in
// slices) holds none at the top. Bounded, so a deep or wide subtree
// cannot make status crawl.
func cgroupSubtreeProcs(dir string) []string {
	const maxCgroups = 512
	var out []string
	queue := []string{dir}
	for n := 0; len(queue) > 0 && n < maxCgroups; n++ {
		d := queue[0]
		queue = queue[1:]
		if b, err := os.ReadFile(filepath.Join(d, "cgroup.procs")); err == nil {
			out = append(out, strings.Fields(string(b))...)
		}
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() {
				queue = append(queue, filepath.Join(d, e.Name()))
			}
		}
	}
	return out
}
