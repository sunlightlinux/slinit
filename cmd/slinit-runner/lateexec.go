package main

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// lateExec is the runner's last act when the service has limits the Go
// runtime cannot live under (--rlimit-late): set them, install the seccomp
// filters, execve. Under rlimit-as or rlimit-data any heap growth, and
// under rlimit-nproc any new thread, is a fatal runtime error, and
// syscall.Exec allocates (it copies argv and the environment), so a
// service with such a limit failed to start now and then, and one with a
// large environment always. Everything is therefore built beforehand, and
// from the first limit to the execve only run and the raw system calls it
// makes execute.
type lateExec struct {
	limits []lateLimit
	filter []*unix.SockFprog // in install order; needs no-new-privs
	path   *byte
	argv   []*byte
	envv   []*byte

	execWhat string
	errText  [256]string
	msg      [1024]byte
}

type lateLimit struct {
	resource int
	rlim     unix.Rlimit
	what     string
}

func parseLateRlimits(specs []string) ([]lateLimit, error) {
	var out []lateLimit
	for _, spec := range specs {
		var l lateLimit
		if _, err := fmt.Sscanf(spec, "%d:%d:%d", &l.resource, &l.rlim.Cur, &l.rlim.Max); err != nil {
			return nil, fmt.Errorf("--rlimit-late %q: %w", spec, err)
		}
		name := fmt.Sprintf("rlimit %d", l.resource)
		switch l.resource {
		case unix.RLIMIT_AS:
			name = "rlimit-as"
		case unix.RLIMIT_DATA:
			name = "rlimit-data"
		case unix.RLIMIT_NPROC:
			name = "rlimit-nproc"
		}
		l.what = name + " = " + limitText(l.rlim.Cur) + ":" + limitText(l.rlim.Max)
		out = append(out, l)
	}
	return out, nil
}

func limitText(v uint64) string {
	if v == unix.RLIM_INFINITY {
		return "unlimited"
	}
	return strconv.FormatUint(v, 10)
}

// raiseHardLimits makes the limits ones that run can set once the process
// is the service's user, who may not raise a hard limit: it raises the
// hard limits that have to be raised now, and where that is refused lowers
// the request to what the kernel allows, as systemd does
// (setrlimit_closest). The soft limits, which are the ones that bind the
// Go runtime, stay.
func raiseHardLimits(limits []lateLimit) {
	for i := range limits {
		l := &limits[i]
		var cur unix.Rlimit
		if err := unix.Getrlimit(l.resource, &cur); err != nil || l.rlim.Max <= cur.Max {
			continue
		}
		err := unix.Prlimit(0, l.resource, &unix.Rlimit{Cur: cur.Cur, Max: l.rlim.Max}, nil)
		if err == nil {
			continue
		}
		fmt.Fprintf(os.Stderr, "slinit-runner: warn: %s: the hard limit stays %d: %v\n", l.what, cur.Max, err)
		l.rlim.Max = cur.Max
		l.rlim.Cur = min(l.rlim.Cur, cur.Max)
	}
}

func newLateExec(limits []lateLimit, progs [][]unix.SockFilter, path string, argv, envv []string) (*lateExec, error) {
	e := &lateExec{limits: limits, execWhat: "exec " + path}
	for _, p := range progs {
		e.filter = append(e.filter, &unix.SockFprog{Len: uint16(len(p)), Filter: &p[0]})
	}
	var err error
	if e.path, err = syscall.BytePtrFromString(path); err != nil {
		return nil, fmt.Errorf("exec %s: %w", path, err)
	}
	if e.argv, err = syscall.SlicePtrFromStrings(argv); err != nil {
		return nil, fmt.Errorf("exec %s: %w", path, err)
	}
	if e.envv, err = syscall.SlicePtrFromStrings(envv); err != nil {
		return nil, fmt.Errorf("exec %s: %w", path, err)
	}
	for i := range e.errText {
		e.errText[i] = syscall.Errno(i).Error()
	}
	return e, nil
}

// do does not return, unless even exit_group was refused.
func (e *lateExec) do() {
	// Nothing else may run Go code from here on. With the garbage
	// collector off (a GOMEMLIMIT meant for the service included) and
	// its last cycle over, and one P, which this goroutine keeps as it
	// is never preempted in nosplit code and raw system calls do not
	// give the P up, no other thread can allocate or start a thread.
	debug.SetGCPercent(-1)
	debug.SetMemoryLimit(math.MaxInt64)
	runtime.GC()
	runtime.GOMAXPROCS(1)

	// syscall.Exec gives RLIMIT_NOFILE back the soft limit the runtime
	// raised at startup; the raw execve does not. Only package syscall
	// knows the value, so have it do that now: no file is named "". Last,
	// since it also waits for a thread being created to exist: the thread
	// that creates them for this locked one has no P, and is not stopped
	// with the others.
	_ = syscall.Exec("", []string{""}, nil)
	e.run()
	runtime.KeepAlive(e)
}

// run must not allocate, grow the stack or be preempted: nosplit, here and
// in all it calls.
//
//go:nosplit
//go:norace
func (e *lateExec) run() {
	for i := range e.limits {
		l := &e.limits[i]
		if _, _, errno := syscall.RawSyscall6(unix.SYS_PRLIMIT64, 0, uintptr(l.resource),
			uintptr(unsafe.Pointer(&l.rlim)), 0, 0, 0); errno != 0 {
			e.fail(l.what, errno)
			return
		}
	}
	if len(e.filter) > 0 {
		if _, _, errno := syscall.RawSyscall6(unix.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0); errno != 0 {
			e.fail("seccomp prerequisite: prctl(PR_SET_NO_NEW_PRIVS)", errno)
			return
		}
	}
	for _, f := range e.filter {
		if _, _, errno := syscall.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0,
			uintptr(unsafe.Pointer(f))); errno != 0 {
			e.fail("seccomp install: seccomp(SET_MODE_FILTER)", errno)
			return
		}
	}
	_, _, errno := syscall.RawSyscall(unix.SYS_EXECVE, uintptr(unsafe.Pointer(e.path)),
		uintptr(unsafe.Pointer(&e.argv[0])), uintptr(unsafe.Pointer(&e.envv[0])))
	e.fail(e.execWhat, errno)
}

// fail is main's error exit without the runtime: the same line on stderr,
// the same exit code.
//
//go:nosplit
//go:norace
func (e *lateExec) fail(what string, errno syscall.Errno) {
	n := copy(e.msg[:], "slinit-runner: ")
	n += copy(e.msg[n:len(e.msg)-128], what) // a long path may be cut, the reason not
	n += copy(e.msg[n:], ": ")
	n += copy(e.msg[n:], e.errText[errno&255])
	n += copy(e.msg[n:], "\n")
	syscall.RawSyscall(unix.SYS_WRITE, 2, uintptr(unsafe.Pointer(&e.msg[0])), uintptr(n))
	syscall.RawSyscall(unix.SYS_EXIT_GROUP, 2, 0, 0)
}
