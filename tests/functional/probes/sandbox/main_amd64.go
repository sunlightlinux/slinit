// sandbox tries what a confined service must not be able to do, and what
// it must still be able to, and prints one line "OP=RESULT" for each
// argument: "ok", the errno, or the signal that ended the attempt. For
// 606-sandbox-table and 612-resource-table, whose tables say which result is
// right.
//
// Each attempt runs in a process of its own, so one a filter kills (or
// that changes the process) says so and the next still runs. An attempt
// that would succeed without the setting is made harmless: it sets what is
// set already, or names something that is not there.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// i386 makes a system call of the 32-bit ABI (int 0x80).
func i386(nr, a, b, c uint32) int32

const childEnv = "SANDBOX_PROBE_CHILD"

func main() {
	if op := os.Getenv(childEnv); op != "" {
		os.Unsetenv(childEnv)  // "run" may run this program
		runtime.LockOSThread() // credentials, namespaces and filters are the thread's
		name, arg, _ := strings.Cut(op, ":")
		f, ok := ops[name]
		if !ok {
			fmt.Print("no-such-probe")
			return
		}
		fmt.Print(result(f(arg)))
		return
	}
	args, out := os.Args[1:], os.Stdout
	// "-o FILE": append there, for a command whose output slinit keeps
	// elsewhere.
	if len(args) > 1 && args[0] == "-o" {
		f, err := os.OpenFile(args[1], os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		args, out = args[2:], f
	}
	// "-main": this process answers first, the service's main process,
	// and then a child, its lines beginning with "child/"; "-stay": and
	// it goes on running.
	mainToo, stay := false, false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "-main":
			mainToo = true
		case "-stay":
			stay = true
		default:
			fmt.Fprintln(os.Stderr, "unknown option", args[0])
			os.Exit(2)
		}
		args = args[1:]
	}
	prefix := ""
	if mainToo {
		prefix = "child/"
		runtime.LockOSThread() // the main thread: see init
		for _, op := range args {
			name, arg, _ := strings.Cut(op, ":")
			got := "no-such-probe"
			if f, ok := ops[name]; ok {
				got = result(f(arg))
			}
			fmt.Fprintf(out, "%s=%s\n", op, got)
		}
	}
	for _, op := range args {
		fmt.Fprintf(out, "%s%s=%s\n", prefix, op, attempt(op))
	}
	fmt.Fprintln(out, "done")
	if stay {
		time.Sleep(time.Hour)
	}
}

// The main goroutine stays on the main thread, the one execve kept: what
// the kernel holds per thread (scheduling, NUMA policy) is read there.
func init() { runtime.LockOSThread() }

func attempt(op string) string {
	cmd := exec.Command("/proc/self/exe")
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		cmd = exec.Command(os.Args[0])
	}
	cmd.Env = append(os.Environ(), childEnv+"="+op)
	if strings.HasPrefix(op, "userns-") {
		// Namespaces of its own: a mount namespace whose mounts are copies,
		// where this process has every capability.
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}},
		}
	}
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return unix.SignalName(ws.Signal())
		}
	}
	if err != nil {
		return "probe-failed(" + result(err) + ")"
	}
	return string(out)
}

// value is a result that is no error: what the probe read.
type value string

func (v value) Error() string { return string(v) }

func result(err error) string {
	if err == nil {
		return "ok"
	}
	var v value
	if errors.As(err, &v) {
		return string(v)
	}
	var e unix.Errno
	if errors.As(err, &e) {
		if n := unix.ErrnoName(e); n != "" {
			return n
		}
		return strconv.Itoa(int(e))
	}
	return strings.ReplaceAll(err.Error(), " ", "_")
}

func sys(nr uintptr, a ...uintptr) error {
	var x [6]uintptr
	copy(x[:], a)
	if _, _, e := unix.RawSyscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5]); e != 0 {
		return e
	}
	return nil
}

func cstr(s string) uintptr {
	p, err := unix.BytePtrFromString(s)
	if err != nil {
		panic(err)
	}
	keep = append(keep, p)
	return uintptr(unsafe.Pointer(p))
}

var keep []*byte

func openFor(path string, flags int) error {
	fd, err := unix.Open(path, flags|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err == nil {
		unix.Close(fd)
	}
	return err
}

// create makes a file in dir and takes it away again.
func create(dir string) error {
	p := filepath.Join(dir, ".sandbox-probe")
	fd, err := unix.Open(p, unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	unix.Close(fd)
	return unix.Unlink(p)
}

func status(field string) error {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, field+":"); ok {
			return value(strings.Join(strings.Fields(v), ","))
		}
	}
	return unix.ENODATA
}

var clones = map[string]uintptr{
	"mnt": unix.CLONE_NEWNS, "net": unix.CLONE_NEWNET, "uts": unix.CLONE_NEWUTS, "ipc": unix.CLONE_NEWIPC,
	"pid": unix.CLONE_NEWPID, "cgroup": unix.CLONE_NEWCGROUP, "user": unix.CLONE_NEWUSER,
}

// low returns memory below 4 GiB, for the 32-bit calls' pointers.
func low() []uint32 {
	p, _, e := unix.Syscall6(unix.SYS_MMAP, 0, 4096, unix.PROT_READ|unix.PROT_WRITE,
		unix.MAP_PRIVATE|unix.MAP_ANONYMOUS|unix.MAP_32BIT, ^uintptr(0), 0)
	if e != 0 {
		panic(e)
	}
	return unsafe.Slice(*(**uint32)(unsafe.Pointer(&p)), 1024)
}

func i386err(r int32) error {
	if r < 0 {
		return unix.Errno(-r)
	}
	return nil
}

func wait(pid uintptr, e unix.Errno) error {
	if e != 0 {
		return e
	}
	var ws unix.WaitStatus
	_, err := unix.Wait4(int(pid), &ws, unix.WALL, nil)
	return err
}

func family(s string) uintptr {
	n, err := strconv.Atoi(s)
	if err != nil {
		panic(err)
	}
	return uintptr(n)
}

var ops = map[string]func(string) error{
	// Files.
	"read":   func(p string) error { return openFor(p, unix.O_RDONLY) },
	"write":  func(p string) error { return openFor(p, unix.O_WRONLY) },
	"create": create,
	"run": func(p string) error {
		err := exec.Command(p).Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil
		}
		return err
	},
	"list": func(p string) error {
		ents, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		return value(strconv.Itoa(len(ents)))
	},
	"exists": func(p string) error { _, err := os.Lstat(p); return err },
	// The same directory reached another way.
	"create-openat2": func(dir string) error {
		p := filepath.Join(dir, ".sandbox-probe")
		fd, err := unix.Openat2(unix.AT_FDCWD, p, &unix.OpenHow{Flags: unix.O_CREAT | unix.O_WRONLY, Mode: 0o600})
		if err != nil {
			return err
		}
		unix.Close(fd)
		return unix.Unlink(p)
	},
	"create-procroot": func(dir string) error { return create("/proc/self/root" + dir) },
	"create-pid1root": func(dir string) error { return create("/proc/1/root" + dir) },
	"create-cwd": func(dir string) error {
		if err := os.Chdir(dir); err != nil {
			return err
		}
		return create(".")
	},
	"read-pid1root": func(p string) error { return openFor("/proc/1/root"+p, unix.O_RDONLY) },

	// Descriptors beyond the standard three that this process was given.
	"fds": func(string) error {
		var got []string
		for fd := 3; fd < 256; fd++ {
			fl, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
			if err != nil || fl&unix.FD_CLOEXEC != 0 {
				continue
			}
			l, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
			got = append(got, fmt.Sprintf("%d:%s", fd, l))
		}
		if len(got) == 0 {
			return value("none")
		}
		return value(strings.Join(got, ","))
	},

	// Undoing a mount.
	"remount-rw": func(p string) error {
		if err := unix.Mount("", p, "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
			return err
		}
		return create(p)
	},
	"umount": func(p string) error { return unix.Unmount(p, unix.MNT_DETACH) },
	// A mount namespace below: its mounts are locked together.
	"userns-umount": func(p string) error { return unix.Unmount(p, unix.MNT_DETACH) },
	"userns-mount":  func(p string) error { return unix.Mount("tmpfs", p, "tmpfs", 0, "") },
	"userns-remount-rw": func(p string) error {
		return unix.Mount("", p, "", unix.MS_REMOUNT|unix.MS_BIND, "")
	},
	"mount": func(p string) error { return unix.Mount("tmpfs", p, "tmpfs", 0, "") },
	"fsopen": func(string) error {
		fd, err := unix.Fsopen("tmpfs", unix.FSOPEN_CLOEXEC)
		if err != nil {
			return err
		}
		if err := unix.FsconfigCreate(fd); err != nil {
			return err
		}
		_, err = unix.Fsmount(fd, unix.FSMOUNT_CLOEXEC, 0)
		return err
	},
	"open-tree-clone": func(p string) error {
		_, err := unix.OpenTree(unix.AT_FDCWD, p, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
		return err
	},
	"mount-setattr": func(p string) error {
		return unix.MountSetattr(unix.AT_FDCWD, p, 0, &unix.MountAttr{Attr_clr: unix.MOUNT_ATTR_RDONLY})
	},

	// Devices.
	"mknod-block": func(p string) error {
		defer unix.Unlink(p)
		if err := unix.Mknod(p, unix.S_IFBLK|0o600, int(unix.Mkdev(7, 0))); err != nil {
			return err
		}
		return openFor(p, unix.O_RDONLY)
	},
	// DIR,DEV: the kernel's own /dev, mounted again on DIR.
	"devtmpfs": func(arg string) error {
		dir, dev, _ := strings.Cut(arg, ",")
		if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
			return err
		}
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			return err
		}
		if err := unix.Mount("devtmpfs", dir, "devtmpfs", 0, ""); err != nil {
			return err
		}
		return openFor(filepath.Join(dir, dev), unix.O_RDONLY)
	},

	// Namespaces.
	"unshare": func(ns string) error { return unix.Unshare(int(clones[ns])) },
	"clone": func(ns string) error {
		pid, _, e := unix.RawSyscall6(unix.SYS_CLONE, clones[ns]|uintptr(unix.SIGCHLD), 0, 0, 0, 0, 0)
		if e == 0 && pid == 0 {
			unix.RawSyscall(unix.SYS_EXIT_GROUP, 0, 0, 0)
		}
		return wait(pid, e)
	},
	"clone3": func(ns string) error {
		args := struct{ flags, pidfd, childTID, parentTID, exitSignal, stack, stackSize, tls uint64 }{
			flags: uint64(clones[ns]), exitSignal: uint64(unix.SIGCHLD)}
		pid, _, e := unix.RawSyscall(unix.SYS_CLONE3, uintptr(unsafe.Pointer(&args)), unsafe.Sizeof(args), 0)
		if e == 0 && pid == 0 {
			unix.RawSyscall(unix.SYS_EXIT_GROUP, 0, 0, 0)
		}
		return wait(pid, e)
	},
	"setns": func(ns string) error {
		fd, err := unix.Open("/proc/self/ns/"+ns, unix.O_RDONLY, 0)
		if err != nil {
			return err
		}
		return unix.Setns(fd, 0)
	},

	// Scheduling. A policy of its own for a FIFO priority of 1.
	"sched": func(policy string) error {
		prio := int32(0)
		if policy == "1" || policy == "2" || policy == "1073741825" {
			prio = 1
		}
		return sys(unix.SYS_SCHED_SETSCHEDULER, 0, family(policy), uintptr(unsafe.Pointer(&prio)))
	},
	"sched-setattr": func(string) error {
		return unix.SchedSetAttr(0, &unix.SchedAttr{Size: unix.SizeofSchedAttr}, 0)
	},

	// Set-user-ID files.
	"chmod-suid": func(dir string) error {
		return withFile(dir, func(p string) error { return sys(unix.SYS_CHMOD, cstr(p), 0o4755) })
	},
	"fchmodat2-suid": func(dir string) error {
		return withFile(dir, func(p string) error {
			at := unix.AT_FDCWD
			return sys(unix.SYS_FCHMODAT2, uintptr(at), cstr(p), 0o4755, 0)
		})
	},
	"open-suid": func(dir string) error {
		p := filepath.Join(dir, ".sandbox-suid")
		defer unix.Unlink(p)
		return sys(unix.SYS_OPEN, cstr(p), unix.O_CREAT|unix.O_WRONLY, 0o4755)
	},
	"openat2-suid": func(dir string) error {
		p := filepath.Join(dir, ".sandbox-suid")
		defer unix.Unlink(p)
		_, err := unix.Openat2(unix.AT_FDCWD, p, &unix.OpenHow{Flags: unix.O_CREAT | unix.O_WRONLY, Mode: 0o4755})
		return err
	},
	"mkdir-sgid": func(dir string) error {
		p := filepath.Join(dir, ".sandbox-sgid")
		defer unix.Rmdir(p)
		return sys(unix.SYS_MKDIR, cstr(p), 0o2755)
	},
	"mknod-suid": func(dir string) error {
		p := filepath.Join(dir, ".sandbox-suid")
		defer unix.Unlink(p)
		return sys(unix.SYS_MKNOD, cstr(p), unix.S_IFREG|0o4755, 0)
	},
	"chmod": func(dir string) error {
		return withFile(dir, func(p string) error { return unix.Chmod(p, 0o755) })
	},

	// Sockets, by address family number.
	"socket": func(af string) error {
		typ := uintptr(unix.SOCK_DGRAM)
		if af == "16" || af == "17" {
			typ = unix.SOCK_RAW
		}
		return sys(unix.SYS_SOCKET, family(af), typ, 0)
	},
	"socketpair": func(string) error { _, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0); return err },
	"i386-socket": func(af string) error {
		return i386err(i386(359, uint32(family(af)), unix.SOCK_DGRAM, 0))
	},
	"i386-socketcall": func(af string) error {
		m := low()
		m[0], m[1], m[2] = uint32(family(af)), unix.SOCK_DGRAM, 0
		return i386err(i386(102, 1, uint32(uintptr(unsafe.Pointer(&m[0]))), 0))
	},
	"x32-socket": func(af string) error {
		return sys(0x40000000|unix.SYS_SOCKET, family(af), unix.SOCK_DGRAM, 0)
	},
	"i386-getpid": func(string) error { return i386err(i386(20, 0, 0, 0)) },
	"x32-getpid":  func(string) error { return sys(0x40000000 | unix.SYS_GETPID) },

	// Personality.
	"personality":       func(p string) error { return sys(unix.SYS_PERSONALITY, family(p)) },
	"personality-query": func(string) error { return sys(unix.SYS_PERSONALITY, 0xffffffff) },
	"i386-personality":  func(p string) error { return i386err(i386(136, uint32(family(p)), 0, 0)) },

	// Writable and executable memory.
	"mmap-wx": func(string) error {
		_, err := unix.Mmap(-1, 0, 4096, unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		return err
	},
	"mprotect-x": func(string) error {
		m, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err != nil {
			return err
		}
		return unix.Mprotect(m, unix.PROT_READ|unix.PROT_EXEC)
	},
	"pkey-mprotect-x": func(string) error {
		m, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err != nil {
			return err
		}
		key := -1
		return sys(unix.SYS_PKEY_MPROTECT, uintptr(unsafe.Pointer(&m[0])), 4096, unix.PROT_READ|unix.PROT_EXEC, uintptr(key))
	},
	"mmap-rw": func(string) error {
		_, err := unix.Mmap(-1, 0, 4096, unix.PROT_WRITE|unix.PROT_READ, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		return err
	},
	"shm-exec": func(string) error {
		id, _, e := unix.RawSyscall(unix.SYS_SHMGET, unix.IPC_PRIVATE, 4096, unix.IPC_CREAT|0o700)
		if e != 0 {
			return e
		}
		defer unix.RawSyscall(unix.SYS_SHMCTL, id, unix.IPC_RMID, 0)
		return sys(unix.SYS_SHMAT, id, 0, 0o100000)
	},

	// The kernel's own settings. Each changes nothing where allowed.
	"settimeofday": func(string) error { return sys(unix.SYS_SETTIMEOFDAY, 0, 0) },
	"adjtimex": func(string) error {
		_, err := unix.Adjtimex(&unix.Timex{})
		return err
	},
	"clock-adjtime": func(string) error {
		_, err := unix.ClockAdjtime(unix.CLOCK_REALTIME, &unix.Timex{})
		return err
	},
	"clock-settime": func(string) error { // the monotonic clock cannot be set: EINVAL without a filter
		var ts unix.Timespec
		return sys(unix.SYS_CLOCK_SETTIME, unix.CLOCK_MONOTONIC, uintptr(unsafe.Pointer(&ts)))
	},
	"clock-gettime": func(string) error {
		if time.Now().IsZero() {
			return unix.EINVAL
		}
		return nil
	},
	"delete-module": func(string) error {
		return sys(unix.SYS_DELETE_MODULE, cstr("no_such_module_606"), unix.O_NONBLOCK)
	},
	"init-module": func(string) error { return sys(unix.SYS_INIT_MODULE, 0, 0, cstr("")) },
	"finit-module": func(string) error {
		fd := -1
		return sys(unix.SYS_FINIT_MODULE, uintptr(fd), cstr(""), 0)
	},
	"syslog": func(string) error { return sys(unix.SYS_SYSLOG, 10, 0, 0) },
	"swapoff": func(string) error {
		return sys(unix.SYS_SWAPOFF, cstr("/no-such-swap-606"))
	},
	"iopl": func(string) error { return sys(unix.SYS_IOPL, 3) },
	"sethostname": func(string) error {
		h, err := os.Hostname()
		if err != nil {
			return err
		}
		return unix.Sethostname([]byte(h))
	},
	"setdomainname": func(string) error {
		var u unix.Utsname
		if err := unix.Uname(&u); err != nil {
			return err
		}
		return unix.Setdomainname([]byte(unix.ByteSliceToString(u.Domainname[:])))
	},
	"uring": func(string) error {
		var params [120]byte
		return sys(unix.SYS_IO_URING_SETUP, 1, uintptr(unsafe.Pointer(&params[0])))
	},

	// What the process is.
	"status": status,
	"cap": func(arg string) error { // SET,NUMBER: is it there
		set, num, _ := strings.Cut(arg, ",")
		var v value
		if !errors.As(status(set), &v) {
			return unix.ENODATA
		}
		mask, err := strconv.ParseUint(string(v), 16, 64)
		if err != nil {
			return err
		}
		return value(strconv.FormatUint(mask>>family(num)&1, 10))
	},
	"securebits": func(string) error {
		n, err := unix.PrctlRetInt(unix.PR_GET_SECUREBITS, 0, 0, 0, 0)
		if err != nil {
			return err
		}
		return value(strconv.Itoa(n))
	},
	"ifaces": func(string) error {
		b, err := os.ReadFile("/proc/self/net/dev")
		if err != nil {
			return err
		}
		var names []string
		for _, l := range strings.Split(string(b), "\n")[2:] {
			if n, _, ok := strings.Cut(l, ":"); ok {
				names = append(names, strings.TrimSpace(n))
			}
		}
		sort.Strings(names)
		return value(strings.Join(names, ","))
	},
	"keyring": func(string) error {
		_, err := unix.KeyctlGetKeyringID(unix.KEY_SPEC_SESSION_KEYRING, false)
		return err
	},
	// Whether another user's process shows in /proc.
	"see": func(pid string) error { _, err := os.Stat("/proc/" + pid); return err },
	"pid": func(string) error { return value(strconv.Itoa(os.Getppid())) },

	// Resources and scheduling: what the kernel has for this process.
	"schedattr": func(string) error { // policy,priority[,reset]; deadline,runtime,deadline,period in ns
		a, err := unix.SchedGetAttr(0, 0)
		if err != nil {
			return err
		}
		names := map[uint32]string{0: "other", 1: "fifo", 2: "rr", 3: "batch", 5: "idle", 6: "deadline"}
		v := fmt.Sprintf("%s,%d", names[a.Policy], a.Priority)
		if a.Policy == unix.SCHED_DEADLINE {
			v = fmt.Sprintf("deadline,%d,%d,%d", a.Runtime, a.Deadline, a.Period)
		}
		if a.Flags&unix.SCHED_FLAG_RESET_ON_FORK != 0 {
			v += ",reset"
		}
		return value(v)
	},
	"fifo": func(prio string) error { // a real sched_setscheduler
		p := int32(family(prio))
		return sys(unix.SYS_SCHED_SETSCHEDULER, 0, unix.SCHED_FIFO, uintptr(unsafe.Pointer(&p)))
	},
	"nice": func(string) error {
		p, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
		if err != nil {
			return err
		}
		return value(strconv.Itoa(20 - p))
	},
	"ioprio": func(string) error { // class,level
		n, _, e := unix.RawSyscall(unix.SYS_IOPRIO_GET, 1, 0, 0)
		if e != 0 {
			return e
		}
		return value(fmt.Sprintf("%d,%d", n>>13, n&7))
	},
	"mempolicy": func(string) error { // mode,nodes
		var mode int32
		var mask [16]uint64
		if err := sys(unix.SYS_GET_MEMPOLICY, uintptr(unsafe.Pointer(&mode)), uintptr(unsafe.Pointer(&mask[0])), 1024, 0, 0); err != nil {
			return err
		}
		v := strconv.Itoa(int(mode))
		for n := 0; n < 1024; n++ {
			if mask[n/64]>>(n%64)&1 != 0 {
				v += "," + strconv.Itoa(n)
			}
		}
		return value(v)
	},
	"timerslack": func(string) error {
		n, err := unix.PrctlRetInt(unix.PR_GET_TIMERSLACK, 0, 0, 0, 0)
		if err != nil {
			return err
		}
		return value(strconv.Itoa(n))
	},
	"thp-disable": func(string) error {
		n, err := unix.PrctlRetInt(unix.PR_GET_THP_DISABLE, 0, 0, 0, 0)
		if err != nil {
			return err
		}
		return value(strconv.Itoa(n))
	},
	"ksm": func(string) error {
		n, err := unix.PrctlRetInt(unix.PR_GET_MEMORY_MERGE, 0, 0, 0, 0)
		if err != nil {
			return err
		}
		return value(strconv.Itoa(n))
	},
	"persona": func(string) error {
		n, _, e := unix.RawSyscall(unix.SYS_PERSONALITY, 0xffffffff, 0, 0)
		if e != 0 {
			return e
		}
		return value(fmt.Sprintf("%#x", n))
	},
	// A file of /proc/self, or of the cgroup this process is in.
	"self": func(f string) error { return fileValue("/proc/self/" + f) },
	"cg": func(f string) error {
		b, err := os.ReadFile("/proc/self/cgroup")
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if dir, ok := strings.CutPrefix(l, "0::"); ok {
				return fileValue(filepath.Join("/sys/fs/cgroup", dir, f))
			}
		}
		return unix.ENODATA
	},
	// A resource limit by its line in /proc/PID/limits: soft,hard. Read by
	// a program that is not in Go, whose start raises the soft nofile;
	// what it starts gets the original.
	"rlimit": func(name string) error {
		b, err := exec.Command("/bin/cat", "/proc/self/limits").Output()
		if err != nil {
			return err
		}
		name = "Max " + strings.ReplaceAll(name, "_", " ") + "  "
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, name); ok {
				if f := strings.Fields(v); len(f) >= 2 {
					return value(f[0] + "," + f[1])
				}
			}
		}
		return unix.ENODATA
	},
	// Lock that many KiB.
	"mlock": func(kib string) error {
		m, err := unix.Mmap(-1, 0, int(family(kib))<<10, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err != nil {
			return err
		}
		defer unix.Munmap(m)
		return unix.Mlock(m)
	},
}

// fileValue is a file's text with "," for white space.
func fileValue(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return value(strings.Join(strings.Fields(string(b)), ","))
}

func withFile(dir string, f func(string) error) error {
	p := filepath.Join(dir, ".sandbox-file")
	fd, err := unix.Open(p, unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	unix.Close(fd)
	defer unix.Unlink(p)
	return f(p)
}
