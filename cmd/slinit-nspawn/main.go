// slinit-nspawn — a systemd-nspawn-alike container launcher for
// slinit. Scope: enough kernel plumbing to boot a rootfs as an
// isolated PID-namespaced container running slinit (or any /sbin/init)
// as PID 1, then register it under /run/slinit/machines/<name> so
// slinit-journalctl -M and slinit-machinectl see it.
//
// What's inside:
//   - Namespaces: CLONE_NEWPID, CLONE_NEWNS, CLONE_NEWUTS, CLONE_NEWIPC,
//     CLONE_NEWCGROUP always; CLONE_NEWNET optional via --private-network.
//   - Mount setup: mount --rbind rootfs → temp dir + MS_PRIVATE, then
//     pivot_root inside the child. Standard virtual FS bind mounts:
//     /proc (rw, private), /sys (ro, private, rebound), /dev (fresh
//     nodev tmpfs with the standard nodes bound in from the host),
//     /dev/console the pty, the stdin terminal or /dev/null, /dev/pts (new
//     instance), /dev/shm, /run and /tmp (tmpfs). The
//     rootfs is nodev, not nosuid. /proc/sys and nspawn's other
//     read-only /proc entries are read-only, its inaccessible ones
//     are covered with /dev/null.
//   - Capabilities: bounding set narrowed to systemd-nspawn's default
//     retained set.
//   - Seccomp: the system calls systemd-nspawn's filter leaves out
//     fail with EPERM; other architectures' system calls are killed.
//   - Init exec: default /sbin/slinit; override with --init=PATH.
//     Argv beyond -- is passed through as init's args.
//   - Registry: parent writes /run/slinit/machines/<name> post-fork,
//     removes it on child exit. SIGTERM and SIGINT are forwarded to
//     PID 1 inside the container, SIGHUP as SIGTERM; the init has
//     SIGKILL as its parent death signal.
//   - Console: a pty of the container's own, forwarded to the terminal
//     on stdin and stdout (console.go); the launcher's stdin, stdout and
//     stderr as they are when one of the two is no terminal.
//
// What's NOT inside:
//   - CLONE_NEWUSER + uid mapping (rootless containers) — future.
//   - Machined D-Bus registration — dinit-philosophy, never.
//   - Port forwarding / network setup for private-network — the
//     namespace is created empty; caller adds interfaces via a
//     shell hook if needed.
//   - Overlay/copy-up on the rootfs — mutations happen in place.
//
// Design intent: enough to be useful for slinit's demo/alpine flow
// and for real slinit-inside-slinit deployments where the operator
// wants isolation + journal-visibility without the full systemd
// stack. Grows on demand.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/machine"
	"github.com/sunlightlinux/slinit/pkg/seccomp"
)

// reexecEnv marks the child re-exec that runs after pivot_root. The
// parent sets this env var when it re-execs itself inside the new
// namespaces so `main` can dispatch to childMain instead of restarting
// the parent flow.
const reexecEnv = "_SLINIT_NSPAWN_CHILD"

// payloadPrefix starts the name of every variable that carries the
// launch parameters to the child, reexecEnv included. None of them
// reaches the container's init.
const payloadPrefix = "_SLINIT_NSPAWN_"

// childPayload is what the parent hands to the child via env vars.
// Kept env-based (not a pipe) so the child can be a bare re-exec of
// this same binary — no fork/exec dance, no fd inheritance juggling.
type childPayload struct {
	Name        string   // registry name
	Rootfs      string   // absolute path to the container rootfs
	Init        string   // init binary inside the container (default /sbin/slinit)
	InitArgs    []string // args passed after --
	PrivateNet  bool     // CLONE_NEWNET
	Hostname    string   // container UTS hostname (default = name)
	RegistryDir string   // override for machine.SetDir (default /run/slinit/machines)
	SetEnv      []string // --setenv assignments, NAME=VALUE, for the init
}

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-nspawn version %s\n", version)
		return
	}
	if os.Getenv(guardEnv) != "" {
		_ = guardMain()
		return
	}
	if os.Getenv(reexecEnv) != "" {
		if err := childMain(); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-nspawn (child): %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := parentMain(); err != nil {
		var st exitStatus
		if errors.As(err, &st) {
			os.Exit(int(st))
		}
		fmt.Fprintf(os.Stderr, "slinit-nspawn: %v\n", err)
		os.Exit(1)
	}
}

// exitStatus carries the container's exit status out of runParent,
// so that its deferred registry cleanup runs before main exits with it.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("container exited %d", int(e)) }

// exitCode is the status a shell would report for ee: the exit code,
// or 128+signal for a container init killed by a signal. SIGINT is not a
// failure: it is how the kernel ends a PID namespace whose init powered
// off or halted with reboot(2), and the only way an init without a
// handler for it dies of it. systemd-nspawn reports success too.
func exitCode(ee *exec.ExitError) int {
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		if ws.Signal() == syscall.SIGINT {
			return 0
		}
		return 128 + int(ws.Signal())
	}
	return ee.ExitCode()
}

// parentMain parses flags, forks itself into new namespaces, writes
// the registry entry, proxies signals, and cleans up on exit.
func parentMain() error {
	fs := flag.NewFlagSet("slinit-nspawn", flag.ContinueOnError)
	var (
		name       = fs.String("name", "", "container name (registry key + default hostname); required")
		rootfs     = fs.String("boot", "", "path to the container rootfs; required")
		initBin    = fs.String("init", "/sbin/slinit", "init binary inside the container")
		hostname   = fs.String("hostname", "", "container UTS hostname (default: --name)")
		privateNet = fs.Bool("private-network", false, "create CLONE_NEWNET so container has an empty network stack")
		machineDir = fs.String("machine-dir", machine.DefaultDir, "registry directory to write into")
		showHelp   = fs.Bool("h", false, "show help")
		setenv     setenvFlag
	)
	fs.Var(&setenv, "setenv", "NAME[=VALUE]: set an environment variable for the container's init; NAME alone passes on the launcher's (repeatable)")
	fs.Var(&setenv, "E", "short for --setenv")
	// --help as well as -h. Only "h" was registered, so --help reached
	// Go's flag package as an undefined flag: it printed the usage and
	// returned ErrHelp, which this command turned into exit 1. Every
	// other slinit tool that takes a help flag accepts both spellings.
	fs.BoolVar(showHelp, "help", false, "show help")

	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage: slinit-nspawn --name NAME --boot ROOTFS [flags] [-- INIT-ARGS...]

Launches ROOTFS as a slinit container in its own PID/mount/UTS/IPC
namespaces, execs /sbin/slinit (or --init=PATH) inside as PID 1, and
registers NAME → container-PID in `+machine.DefaultDir+`/.

Flags:
`)
		fs.PrintDefaults()
	}
	// Split argv at "--".
	args := os.Args[1:]
	var initArgs []string
	for i, a := range args {
		if a == "--" {
			initArgs = args[i+1:]
			args = args[:i]
			break
		}
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showHelp {
		fs.Usage()
		return nil
	}
	if *name == "" || *rootfs == "" {
		fs.Usage()
		return errors.New("--name and --boot are required")
	}
	absRoot, err := filepath.Abs(*rootfs)
	if err != nil {
		return fmt.Errorf("--boot: %w", err)
	}
	if st, err := os.Stat(absRoot); err != nil || !st.IsDir() {
		return fmt.Errorf("--boot %s: not a directory", absRoot)
	}
	if os.Geteuid() != 0 {
		return errors.New("slinit-nspawn needs root — unshare/pivot_root require CAP_SYS_ADMIN")
	}
	uts := *hostname
	if uts == "" {
		uts = *name
	}

	payload := childPayload{
		Name:        *name,
		Rootfs:      absRoot,
		Init:        *initBin,
		InitArgs:    initArgs,
		PrivateNet:  *privateNet,
		Hostname:    uts,
		RegistryDir: *machineDir,
		SetEnv:      setenv,
	}
	return runParent(payload)
}

func runParent(p childPayload) error {
	// Re-exec self with CLONE_NEW* set via SysProcAttr. The child
	// hits main → reexecEnv branch → childMain.
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve self exec: %w", err)
	}
	cmd := exec.Command(self)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(withoutPayload(os.Environ()),
		reexecEnv+"=1",
		"_SLINIT_NSPAWN_NAME="+p.Name,
		"_SLINIT_NSPAWN_ROOTFS="+p.Rootfs,
		"_SLINIT_NSPAWN_INIT="+p.Init,
		"_SLINIT_NSPAWN_HOSTNAME="+p.Hostname,
	)
	if p.PrivateNet {
		cmd.Env = append(cmd.Env, "_SLINIT_NSPAWN_PRIVATE_NET=1")
	}
	cmd.Env = append(cmd.Env, listPayload("SETENV", p.SetEnv)...)
	cmd.Env = append(cmd.Env, listPayload("ARG", p.InitArgs)...)

	// CLONE_NEWCGROUP as systemd-nspawn: the container sees its own
	// cgroup as the root, not the host's hierarchy and its place in it.
	flagsUnshare := uintptr(unix.CLONE_NEWPID | unix.CLONE_NEWNS |
		unix.CLONE_NEWUTS | unix.CLONE_NEWIPC | unix.CLONE_NEWCGROUP)
	if p.PrivateNet {
		flagsUnshare |= unix.CLONE_NEWNET
	}
	// The container starts from the usual umask, not the launcher's: one
	// of 077 left what the container's services create unreadable to
	// every user but root in it.
	unix.Umask(0o022)
	// Pdeathsig: a launcher that dies, killed or by a signal it does
	// not catch, takes the container with it, as systemd-nspawn's
	// PR_SET_PDEATHSIG does, rather than leaving it running with no
	// one to reap it or remove its registry entry.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:   flagsUnshare,
		Setpgid:      true,
		Unshareflags: unix.CLONE_NEWNS,
		Pdeathsig:    syscall.SIGKILL,
		Credential:   rootCredential("/proc/self/setgroups"),
	}
	// The container gets a process group of its own. When the launcher
	// holds the terminal on stdin, that group is made the terminal's
	// foreground one: the init keeps the terminal as its stdin and
	// console, and a read from it in a background group sends SIGTTIN,
	// which a PID 1 does not act on, so the read restarted forever at
	// full CPU. Ctrl-C and the other terminal signals then reach the
	// init directly, as they reach it through systemd-nspawn's pty.
	//
	// With a terminal on stdout too the container gets a pty, in a session
	// of its own, and the terminal stays with the launcher.
	fg := ownsTerminal(0)
	var con *console
	if fg && isTerminal(1) {
		fg = false
		if con, err = newConsole(); err != nil {
			return err
		}
		cmd.Env = append(cmd.Env, "_SLINIT_NSPAWN_PTY=1")
		cmd.ExtraFiles = []*os.File{con.peer} // consoleSock
		cmd.SysProcAttr.Setpgid = false
		cmd.SysProcAttr.Setsid = true
	}
	if fg {
		cmd.SysProcAttr.Foreground = true
		cmd.SysProcAttr.Ctty = 0 // a descriptor of this process, for Foreground
	}
	// The child's end closes with the exec of the container's init: until
	// then there is no init that a signal could ask to stop.
	execR, execW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer execR.Close()
	cmd.ExtraFiles = append(cmd.ExtraFiles, execW)

	// Signal proxy: forward SIGTERM/SIGINT to the child's PID 1, and
	// SIGHUP, the terminal going away, as SIGTERM: for an init SIGHUP
	// means reload, and the launcher must stay to see the container
	// exit and remove its registry entry. Before Start, so that a stop
	// that comes at once finds the launcher ready for it.
	//
	// Under nohup SIGHUP arrives ignored and must stay so: Notify would
	// install a handler and the logout would stop the container nohup
	// was meant to keep. The ignored state is inherited from the exec,
	// so check it before touching the signal.
	proxied := []os.Signal{syscall.SIGTERM, syscall.SIGINT}
	if !signal.Ignored(syscall.SIGHUP) {
		proxied = append(proxied, syscall.SIGHUP)
	}
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, proxied...)

	// The parent death signal fires when the thread that forked the
	// child exits, not the process. Go ends a thread only when a
	// goroutine locked to it returns; held by this goroutine until
	// the container is reaped, the forking thread can run nothing else.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("clone into namespaces: %w", err)
	}
	execW.Close() // the child's copy alone keeps it open
	childPid := cmd.Process.Pid
	if con != nil {
		con.peer.Close() // the child's copy alone keeps the socket open
	}
	if fg {
		// The terminal goes back to this process group when the
		// container is gone. From the background that needs SIGTTOU
		// ignored, which also lets this process write warnings to a
		// terminal set to tostop meanwhile. Not before Start: the init
		// would inherit the ignored signal.
		signal.Ignore(syscall.SIGTTOU)
		defer takeTerminal(0)
	}

	// Register early — journalctl -M works as soon as the child is
	// running, even before init inside has fully come up.
	machine.SetDir(p.RegistryDir)
	// Not reaped before the Wait below, so this is the container's.
	startTime, _ := machine.ProcStartTime(childPid)
	if err := machine.Register(machine.Machine{
		Name:    p.Name,
		PID:     childPid,
		Class:   "container",
		Service: "",
		Root:    p.Rootfs,

		StartTime: startTime,
	}); err != nil {
		// Best-effort — a registry write failure shouldn't tank the
		// container. Warn and continue.
		fmt.Fprintf(os.Stderr, "slinit-nspawn: registry write failed: %v\n", err)
	}
	defer func() {
		if err := machine.UnregisterOwn(p.Name, childPid, startTime); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-nspawn: registry cleanup failed: %v\n", err)
		}
	}()

	var initStart time.Time // to be read once initRuns is closed
	initRuns := make(chan struct{})
	go func() {
		_, _ = execR.Read(make([]byte, 1)) // nothing is written: the end
		initStart = time.Now()
		close(initRuns)
	}()
	// The goroutine above may be late on a busy machine; what the pipe says
	// is not, and an init that runs must not be killed for one that does
	// not.
	running := func() bool {
		select {
		case <-initRuns:
			return true
		default:
		}
		if !hungUp(execR) {
			return false
		}
		<-initRuns
		return true
	}
	stopped := make(chan syscall.Signal, 1) // before there was an init
	done := make(chan struct{})
	var holding sync.Map // the signals held; one of a kind is enough, as for the kernel
	go func() {
		for {
			select {
			case s := <-sigCh:
				if s == syscall.SIGHUP {
					s = syscall.SIGTERM
				}
				sig := s.(syscall.Signal)
				if running() {
					// Send to the child directly. Inside the container's
					// PID namespace it appears as PID 1, so init handles
					// it via its own signal wiring, once it is there. One
					// that is held does not hold up those behind it.
					held := func() bool {
						return time.Since(initStart) < signalGrace && !takesSignal(childPid, sig)
					}
					if !held() {
						_ = cmd.Process.Signal(sig)
						continue
					}
					if _, on := holding.LoadOrStore(sig, true); on {
						continue
					}
					go func() {
						defer holding.Delete(sig)
						for held() {
							select {
							case <-done:
								return
							case <-time.After(5 * time.Millisecond):
							}
						}
						_ = cmd.Process.Signal(sig)
					}()
				} else {
					// The child setting the container up is the PID 1 of
					// its namespace, for which the kernel drops a signal
					// without a handler; the container then came up as if
					// it had not been asked to stop.
					select {
					case stopped <- sig:
					default:
					}
					_ = cmd.Process.Kill()
				}
			case <-done:
				return
			}
		}
	}()

	if con != nil {
		go con.run(p.Name, func() { _ = cmd.Process.Kill() })
	}
	err = cmd.Wait()
	if con != nil {
		con.finish()
	}
	close(done)
	signal.Stop(sigCh)
	select {
	case sig := <-stopped:
		return exitStatus(128 + int(sig))
	default:
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			if code := exitCode(ee); code != 0 {
				return exitStatus(code)
			}
			return nil
		}
		return fmt.Errorf("wait: %w", err)
	}
	return nil
}

// hungUp reports whether the other end of the pipe r has been closed.
func hungUp(r *os.File) bool {
	c, err := r.SyscallConn()
	if err != nil {
		return false
	}
	var up bool
	err = c.Control(func(fd uintptr) {
		p := []unix.PollFd{{Fd: int32(fd)}} // POLLHUP is always looked for
		n, err := unix.Poll(p, 0)
		up = err == nil && n > 0 && p[0].Revents&unix.POLLHUP != 0
	})
	return err == nil && up
}

// signalGrace is the time after its start in which a signal to stop waits
// for an init that does not catch it yet: the kernel would drop it, as it
// does for the PID 1 of a namespace. An init that never catches it gets it
// after that, to no effect.
const signalGrace = 5 * time.Second

// takesSignal reports whether pid catches, blocks (as for a signalfd) or
// ignores sig; also when that cannot be read.
func takesSignal(pid int, sig syscall.Signal) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return true
	}
	return statusTakes(string(b), sig)
}

func statusTakes(status string, sig syscall.Signal) bool {
	known := false
	for l := range strings.Lines(status) {
		k, v, _ := strings.Cut(l, ":")
		switch k {
		case "SigBlk", "SigIgn", "SigCgt":
			set, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64)
			if err != nil || set&(1<<(sig-1)) != 0 {
				return true
			}
			known = true
		}
	}
	return !known
}

// rootCredential makes the container's init plain root, as
// systemd-nspawn's reset_uid_gid does: the launcher's real ids and
// supplementary groups (disk, say) name nothing in the container, and
// everything the init starts inherited them. Set before the parent death
// signal, which a change of ids clears. In a user namespace that does not
// allow setgroups(2), as setgroupsPath says, the groups have to stay.
func rootCredential(setgroupsPath string) *syscall.Credential {
	b, _ := os.ReadFile(setgroupsPath)
	return &syscall.Credential{NoSetGroups: strings.TrimSpace(string(b)) == "deny"}
}

// ownsTerminal reports whether fd is a terminal whose foreground
// process group is this process's own. Only then does the container
// take the terminal over: run in the background of a job-control
// shell, the launcher must not take it from the shell.
func ownsTerminal(fd int) bool {
	pgrp, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	return err == nil && pgrp == unix.Getpgrp()
}

// takeTerminal makes this process's group the foreground one of the
// terminal on fd again. Best effort: a terminal that was hung up
// refuses with EIO, and then there is no one to give it back to.
func takeTerminal(fd int) {
	_ = unix.IoctlSetPointerInt(fd, unix.TIOCSPGRP, unix.Getpgrp())
}

// childMain runs inside the new namespaces. Sets hostname, does
// mount setup, pivot_root into the container rootfs, exec init.
func childMain() error {
	name := os.Getenv("_SLINIT_NSPAWN_NAME")
	rootfs := os.Getenv("_SLINIT_NSPAWN_ROOTFS")
	initBin := os.Getenv("_SLINIT_NSPAWN_INIT")
	hostname := os.Getenv("_SLINIT_NSPAWN_HOSTNAME")
	privateNet := os.Getenv("_SLINIT_NSPAWN_PRIVATE_NET") != ""
	pty := os.Getenv("_SLINIT_NSPAWN_PTY") != ""
	setenv, initArgs := payloadList("SETENV"), payloadList("ARG")
	// The payload is read: drop it, so that nothing below, and no
	// slinit-nspawn started inside the container, takes it for its own.
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, payloadPrefix) {
			os.Unsetenv(k)
		}
	}
	initEnv := containerEnv(os.LookupEnv, isTerminal(0), setenv)
	_ = name

	// The bounding and inheritable sets are per thread: the thread that
	// narrows them must be the one that execs the init.
	runtime.LockOSThread()

	// The parent death signal is per thread too. The launcher set it on
	// this process's first thread, which may not be the one that execs
	// the init, and the init keeps only the exec'ing thread's. Set here,
	// it is in place before the exec, and the first thread's covers the
	// time until then.
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return fmt.Errorf("set the parent death signal: %w", err)
	}

	// Nothing the launcher inherited may reach the container: a host
	// file or directory fd would outlive pivot_root. Marked
	// close-on-exec rather than closed, since the Go runtime holds fds
	// of its own until the exec. Done here, while the host /proc the
	// fallback reads is still our root.
	if err := util.CloexecFrom(3); err != nil {
		return fmt.Errorf("mark inherited fds close-on-exec: %w", err)
	}

	if err := newSessionKeyring(); err != nil {
		return err
	}

	// UTS: hostname (no-op if empty).
	if hostname != "" {
		if err := unix.Sethostname([]byte(hostname)); err != nil {
			return fmt.Errorf("sethostname: %w", err)
		}
	}

	// Make host mount tree private in our new NS so subsequent mounts
	// don't leak back.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("mount(/, private): %w", err)
	}

	// Bind-mount rootfs onto itself so pivot_root has a mount point.
	if err := unix.Mount(rootfs, rootfs, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind rootfs onto itself: %w", err)
	}
	// nodev on the whole tree, so a device node shipped in the image is
	// unusable. systemd-nspawn leaves the root dev and closes devices
	// with the scope's DevicePolicy=closed instead; slinit-nspawn sets up
	// no device cgroup, so the mount flag is what stands in for it. Not
	// nosuid: the container's setuid binaries must keep working.
	if err := unix.MountSetattr(unix.AT_FDCWD, rootfs, unix.AT_RECURSIVE,
		&unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NODEV}); err != nil {
		return fmt.Errorf("rootfs nodev: %w", err)
	}
	// The device nodes the container's /dev gets, taken while the host
	// /dev is still reachable.
	nodes, err := cloneDevNodes()
	if err != nil {
		return err
	}
	console := -1 // giveConsole makes it
	if !pty {
		console, err = unix.OpenTree(unix.AT_FDCWD, consoleSource(), unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
		if err != nil {
			return fmt.Errorf("clone the console: %w", err)
		}
	}
	// /proc and /sys too: inside a user namespace the kernel mounts
	// them only while a full mount of the same kind is already visible
	// (mount_too_revealing), and once the old root is gone there is none.
	proc, procErr := newMount("proc", unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NOEXEC|unix.MOUNT_ATTR_NODEV)
	sys, sysErr := newMount("sysfs", unix.MOUNT_ATTR_RDONLY|unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NOEXEC|unix.MOUNT_ATTR_NODEV)

	// pivot_root(".", ".") from inside the new root stacks the old
	// root on top of it, and the umount below takes it off again. No
	// put_old directory: creating one inside the image would follow
	// the image's own symlinks (an absolute /mnt link) on the host.
	if err := unix.Chdir(rootfs); err != nil {
		return fmt.Errorf("chdir %s: %w", rootfs, err)
	}
	if err := unix.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	// Detach the old root. MNT_DETACH does a lazy unmount so any
	// lingering handles from init setup don't block us.
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("umount old root: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return fmt.Errorf("chdir /: %w", err)
	}

	// Standard virtual FS mounts.
	type m struct {
		src, dst, fstype string
		flags            uintptr
		data             string
	}
	// Create dirs first (idempotent) — some minimal rootfs don't ship
	// /proc /sys /dev/pts.
	for _, d := range []string{"/proc", "/sys", "/dev", "/run", "/tmp"} {
		if err := os.MkdirAll(d, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	if err := setupDev(nodes, console); err != nil {
		return err
	}
	mounts := []m{
		{"devpts", "/dev/pts", "devpts", unix.MS_NOSUID | unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=620,gid=5"},
		{"tmpfs", "/dev/shm", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_STRICTATIME, "mode=1777"},
		{"tmpfs", "/run", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_STRICTATIME, "mode=755"},
		{"tmpfs", "/tmp", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_STRICTATIME, "mode=1777"},
	}
	// For protectProc, opened before the mounts below: an image whose /tmp
	// is a link to /dev has them hide what is there.
	null, err := unix.Open("/dev/null", unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open /dev/null: %w", err)
	}
	for _, mnt := range mounts {
		err := unix.Mount(mnt.src, mnt.dst, mnt.fstype, mnt.flags, mnt.data)
		if data, ok := strings.CutSuffix(mnt.data, ",gid=5"); ok && err == unix.EINVAL {
			// A user namespace without that group.
			err = unix.Mount(mnt.src, mnt.dst, mnt.fstype, mnt.flags, data)
		}
		if err != nil {
			// Non-fatal — some kernels or rootfs
			// setups (e.g. an existing devtmpfs bind on /dev) refuse
			// remounts. Warn to stderr.
			fmt.Fprintf(os.Stderr, "slinit-nspawn (child): mount %s: %v\n", mnt.dst, err)
		}
	}
	attach(sys, sysErr, "/sys")
	if attach(proc, procErr, "/proc") {
		if err := protectProc(privateNet, null); err != nil {
			return err
		}
	}

	if err := dropCaps(privateNet); err != nil {
		return err
	}
	if err := installSeccomp(); err != nil {
		return err
	}

	// Late, so that what fails above is reported on the launcher's own
	// terminal.
	if pty {
		if err := giveConsole(consoleSock); err != nil {
			return err
		}
	}

	if err := defaultSignals(); err != nil {
		return err
	}

	// Exec the init. slinit expects PID 1 semantics; nothing to teach
	// it about our namespaces since it always is one.
	argv := append([]string{initBin}, initArgs...)
	if err := syscall.Exec(initBin, argv, initEnv); err != nil {
		// execve ENOENT is famously ambiguous — the target binary
		// missing, its dynamic interpreter missing, or a #! shebang
		// pointing at nothing all look identical. Investigate before
		// bubbling up so the operator gets a concrete pointer.
		hint := diagnoseExecFailure(initBin, err)
		return fmt.Errorf("exec %s: %w%s", initBin, err, hint)
	}
	return nil
}

// defaultPath is the init's PATH, systemd-nspawn's DEFAULT_PATH_COMPAT
// for a split /usr: the init and what it starts find programs whether
// or not the image has merged /usr.
const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// containerEnv is the environment the container's init starts with,
// systemd-nspawn's (nspawn.c, inner_child) less what slinit-nspawn
// does not provide (container_uuid, NOTIFY_SOCKET, LISTEN_FDS,
// credentials): PATH, container=, the terminal's TERM, COLORTERM and
// NO_COLOR when stdin is one (TERM=dumb otherwise), root's HOME, USER
// and LOGNAME, and then the --setenv assignments, which override.
// Nothing else of the launcher's environment, its secrets, SSH agent
// or the launch parameters for the child, reaches the container.
func containerEnv(lookup func(string) (string, bool), tty bool, setenv []string) []string {
	env := []string{"PATH=" + defaultPath, "container=slinit-nspawn"}
	if term, _ := lookup("TERM"); tty && term != "" && term != "dumb" {
		for _, k := range []string{"TERM", "COLORTERM", "NO_COLOR"} {
			if v, ok := lookup(k); ok {
				env = append(env, k+"="+v)
			}
		}
	} else {
		env = append(env, "TERM=dumb")
	}
	env = append(env, "HOME=/root", "USER=root", "LOGNAME=root")
	for _, a := range setenv {
		k, _, _ := strings.Cut(a, "=")
		i := slices.IndexFunc(env, func(kv string) bool { return strings.HasPrefix(kv, k+"=") })
		if i >= 0 {
			env[i] = a
		} else {
			env = append(env, a)
		}
	}
	return env
}

// withoutPayload is env less any variable named with payloadPrefix:
// the launcher passes the child only the parameters it sets itself,
// not ones it inherited, from a container it runs in, say.
func withoutPayload(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, payloadPrefix)
	})
}

// listPayload is list for the child's environment: a variable for each, so
// that one may be empty or hold any byte but NUL.
func listPayload(kind string, list []string) []string {
	env := make([]string, len(list))
	for i, a := range list {
		env[i] = fmt.Sprintf("%s%s_%d=%s", payloadPrefix, kind, i, a)
	}
	return env
}

// payloadList is the child's side of listPayload.
func payloadList(kind string) (list []string) {
	for {
		a, ok := os.LookupEnv(fmt.Sprintf("%s%s_%d", payloadPrefix, kind, len(list)))
		if !ok {
			return list
		}
		list = append(list, a)
	}
}

// setenvFlag collects --setenv NAME[=VALUE] assignments, as
// systemd-nspawn's: NAME alone takes the launcher's value, or the
// empty string.
type setenvFlag []string

func (f *setenvFlag) String() string { return strings.Join(*f, " ") }

func (f *setenvFlag) Set(a string) error {
	k, _, hasValue := strings.Cut(a, "=")
	if !validEnvName(k) {
		return fmt.Errorf("%q: not a valid environment variable name", k)
	}
	if strings.HasPrefix(k, payloadPrefix) {
		return fmt.Errorf("%q: reserved for slinit-nspawn itself", k)
	}
	if strings.ContainsRune(a, 0) {
		return fmt.Errorf("%q: NUL in the value", k)
	}
	if !hasValue {
		a = k + "=" + os.Getenv(k)
	}
	*f = append(*f, a)
	return nil
}

// validEnvName is systemd's env_name_is_valid: letters, digits and
// underscores, not starting with a digit.
func validEnvName(k string) bool {
	if k == "" || k[0] >= '0' && k[0] <= '9' {
		return false
	}
	for _, c := range []byte(k) {
		if !(c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// consoleSock is the child's end of the socket of newConsole.
const consoleSock = 3

// isTerminal reports whether fd is a terminal.
func isTerminal(fd int) bool {
	_, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	return err == nil
}

// devNodes are the host device nodes a container's /dev gets: the
// required set of systemd-nspawn's copy_devnodes.
var devNodes = []string{"null", "zero", "full", "random", "urandom", "tty"}

// cloneDevNodes takes a detached bind mount of each host /dev node in
// devNodes, for setupDev to attach once the host is out of reach.
// systemd-nspawn mknods them and bind-mounts only where mknod is
// refused; a bind always works, in a user namespace too, and keeps
// working on a nodev /dev.
func cloneDevNodes() ([]int, error) {
	fds := make([]int, len(devNodes))
	for i, n := range devNodes {
		fd, err := unix.OpenTree(unix.AT_FDCWD, "/dev/"+n, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
		if err != nil {
			return nil, fmt.Errorf("clone /dev/%s: %w", n, err)
		}
		fds[i] = fd
	}
	return fds, nil
}

// consoleSource is what the container gets as /dev/console: the
// terminal on stdin, which the init inherits, as systemd-nspawn binds
// its console pty, or /dev/null when stdin is not a terminal, as in
// nspawn's pipe and read-only modes. The terminal is named by the path
// /proc gives for fd 0, taken only if it is still that same device.
// Called before pivot_root: the path names a host file.
func consoleSource() string {
	if _, err := unix.IoctlGetTermios(0, unix.TCGETS); err != nil {
		return "/dev/null"
	}
	p, err := os.Readlink("/proc/self/fd/0")
	var fdSt, pathSt unix.Stat_t
	if err != nil || unix.Fstat(0, &fdSt) != nil || unix.Stat(p, &pathSt) != nil ||
		pathSt.Mode&unix.S_IFMT != unix.S_IFCHR || pathSt.Rdev != fdSt.Rdev {
		fmt.Fprintf(os.Stderr, "slinit-nspawn (child): cannot find the terminal on stdin, /dev/console is /dev/null\n")
		return "/dev/null"
	}
	return p
}

// setupDev gives the container a fresh /dev, as systemd-nspawn does:
// a tmpfs holding only the devNodes binds, console, unless -1, on /dev/console,
// the /dev/fd and stdio links,
// mount points for /dev/pts and /dev/shm, and /dev/ptmx pointing at
// the container's own devpts. The image's /dev, and any device node in
// it, is hidden underneath. The tmpfs is nodev, unlike nspawn's, which
// mknods into it: with no device cgroup here, a node the container
// creates must not open a host device.
func setupDev(nodes []int, console int) error {
	if err := unix.Mount("tmpfs", "/dev", "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_STRICTATIME, "mode=755"); err != nil {
		return fmt.Errorf("mount /dev: %w", err)
	}
	for i, n := range devNodes {
		p := "/dev/" + n
		if err := os.WriteFile(p, nil, 0o666); err != nil {
			return fmt.Errorf("create %s: %w", p, err)
		}
		if err := unix.MoveMount(nodes[i], "", unix.AT_FDCWD, p, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
			return fmt.Errorf("bind %s: %w", p, err)
		}
		unix.Close(nodes[i])
	}
	if console >= 0 {
		if err := os.WriteFile("/dev/console", nil, 0o600); err != nil {
			return fmt.Errorf("create /dev/console: %w", err)
		}
		if err := unix.MoveMount(console, "", unix.AT_FDCWD, "/dev/console", unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
			return fmt.Errorf("bind /dev/console: %w", err)
		}
		unix.Close(console)
	}
	for _, d := range []string{"/dev/pts", "/dev/shm"} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	for _, l := range [][2]string{
		{"/proc/self/fd", "/dev/fd"},
		{"/proc/self/fd/0", "/dev/stdin"},
		{"/proc/self/fd/1", "/dev/stdout"},
		{"/proc/self/fd/2", "/dev/stderr"},
		{"pts/ptmx", "/dev/ptmx"},
	} {
		if err := os.Symlink(l[0], l[1]); err != nil {
			return fmt.Errorf("symlink %s: %w", l[1], err)
		}
	}
	return nil
}

// newMount creates a detached mount of a new fstype instance, for the
// caller's namespaces, with the MOUNT_ATTR_* flags attr.
func newMount(fstype string, attr int) (int, error) {
	fsfd, err := unix.Fsopen(fstype, unix.FSOPEN_CLOEXEC)
	if err != nil {
		return -1, err
	}
	defer unix.Close(fsfd)
	if err := unix.FsconfigCreate(fsfd); err != nil {
		return -1, err
	}
	return unix.Fsmount(fsfd, unix.FSMOUNT_CLOEXEC, attr)
}

// attach moves the newMount result fd onto dst. A failure, of either,
// is reported and skipped, as for the other mounts.
func attach(fd int, err error, dst string) bool {
	if err == nil {
		err = unix.MoveMount(fd, "", unix.AT_FDCWD, dst, unix.MOVE_MOUNT_F_EMPTY_PATH)
		unix.Close(fd)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-nspawn (child): mount %s: %v\n", dst, err)
		return false
	}
	return true
}

// procReadOnly and procMasked are systemd-nspawn's read-only and
// inaccessible /proc entries (nspawn-mount.c, mount_all): /proc/sys
// holds host-wide tunables such as kernel.core_pattern, which runs a
// program as host root; the others expose hardware tunables or kernel
// internals.
var (
	procReadOnly = []string{"/proc/sys", "/proc/acpi", "/proc/apm", "/proc/asound",
		"/proc/bus", "/proc/fs", "/proc/irq", "/proc/scsi"}
	procMasked = []string{"/proc/kallsyms", "/proc/kcore", "/proc/keys",
		"/proc/sysrq-trigger", "/proc/timer_list"}
)

// protectProc makes procReadOnly read-only and covers procMasked with
// /dev/null, open as null. With a private network namespace /proc/sys/net stays
// writable, as under systemd-nspawn: its sysctls are the container's
// own. It is bound over the /proc/sys bind, which the read-only
// remount then leaves alone. An entry this kernel lacks is skipped.
func protectProc(privateNet bool, null int) error {
	for _, p := range procReadOnly {
		err := unix.Mount(p, p, "", unix.MS_BIND, "")
		if err == nil && p == "/proc/sys" && privateNet {
			err = unix.Mount("/proc/sys/net", "/proc/sys/net", "", unix.MS_BIND, "")
		}
		if err == nil {
			err = unix.Mount("", p, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|
				unix.MS_NOSUID|unix.MS_NOEXEC|unix.MS_NODEV, "")
		}
		if err != nil && err != unix.ENOENT {
			return fmt.Errorf("make %s read-only: %w", p, err)
		}
	}
	src := fmt.Sprintf("/proc/self/fd/%d", null)
	for _, p := range procMasked {
		if err := unix.Mount(src, p, "", unix.MS_BIND, ""); err != nil && err != unix.ENOENT {
			return fmt.Errorf("mask %s: %w", p, err)
		}
	}
	return nil
}

// retainedCaps is systemd-nspawn's default capability set (nspawn.c,
// arg_caps_retain): what a full init needs inside the container,
// CAP_SYS_ADMIN included. Everything else, CAP_SYS_MODULE, SYS_RAWIO,
// SYS_TIME, MAC_ADMIN, NET_ADMIN and the rest, leaves the container.
// As there, CAP_NET_ADMIN stays with a private network namespace, to
// configure it.
var retainedCaps = []uintptr{
	unix.CAP_AUDIT_CONTROL, unix.CAP_AUDIT_WRITE, unix.CAP_CHOWN,
	unix.CAP_DAC_OVERRIDE, unix.CAP_DAC_READ_SEARCH, unix.CAP_FOWNER,
	unix.CAP_FSETID, unix.CAP_IPC_OWNER, unix.CAP_KILL, unix.CAP_LEASE,
	unix.CAP_LINUX_IMMUTABLE, unix.CAP_MKNOD, unix.CAP_NET_BIND_SERVICE,
	unix.CAP_NET_BROADCAST, unix.CAP_NET_RAW, unix.CAP_SETFCAP,
	unix.CAP_SETGID, unix.CAP_SETPCAP, unix.CAP_SETUID, unix.CAP_SYS_ADMIN,
	unix.CAP_SYS_BOOT, unix.CAP_SYS_CHROOT, unix.CAP_SYS_NICE,
	unix.CAP_SYS_PTRACE, unix.CAP_SYS_RESOURCE, unix.CAP_SYS_TTY_CONFIG,
}

// dropCaps narrows the calling thread's bounding set to retainedCaps,
// as systemd-nspawn's drop_capabilities does, so the init and all it
// runs can never hold the others. The inheritable set is narrowed too:
// an exec as root adds it to the permitted set, bounding set or not,
// and ambient capabilities go with it.
func dropCaps(privateNet bool) error {
	var keep uint64
	for _, c := range retainedCaps {
		keep |= 1 << c
	}
	if privateNet {
		keep |= 1 << unix.CAP_NET_ADMIN
	}
	// Past the kernel's last capability PR_CAPBSET_DROP is EINVAL.
	for c := uintptr(0); c < 64; c++ {
		if keep&(1<<c) != 0 {
			continue
		}
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, c, 0, 0, 0); err != nil && err != unix.EINVAL {
			return fmt.Errorf("drop capability %d: %w", c, err)
		}
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capget: %w", err)
	}
	data[0].Inheritable &= uint32(keep)
	data[1].Inheritable &= uint32(keep >> 32)
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capset: %w", err)
	}
	return nil
}

// seccompDeny is what systemd-nspawn's system call filter
// (nspawn-seccomp.c) does not let through: the calls it excludes
// outright, quotactl_fd as quotactl's twin, and the groups and calls it
// admits only with a capability the container does not keep
// (CAP_SYS_TIME, SYS_MODULE, SYS_RAWIO, IPC_LOCK, SYS_PACCT, SYSLOG,
// BPF). nspawn allow-lists; this denies the same calls and leaves the
// rest alone. Most need a capability the container lacks anyway, but
// kexec_load needs only CAP_SYS_BOOT and open_by_handle_at only
// CAP_DAC_READ_SEARCH, both kept, and either reaches past the
// container: a new kernel for the host, any host file by handle.
var seccompDeny = []string{
	"@cpu-emulation", "@obsolete", "@pkey", "@swap",
	"fanotify_init", "fanotify_mark", "kexec_file_load", "kexec_load",
	"lookup_dcookie", "nfsservctl", "open_by_handle_at", "perf_event_open",
	"quotactl", "quotactl_fd",
	"@clock", "@module", "@raw-io", "@memlock", "acct", "syslog", "bpf",
}

// installSeccomp installs the seccompDeny filter on the calling thread,
// which must be the one that execs the init. The filter only knows the
// native architecture: a call through another (a 32-bit binary in the
// container) kills the process rather than slipping past it. On any
// architecture but x86-64 the container runs unfiltered, with a warning:
// 32-bit ARM containers run on arm64 hosts, and the filter would kill them.
func installSeccomp() error {
	if seccomp.NativeArch() != "x86-64" {
		fmt.Fprintf(os.Stderr, "slinit-nspawn (child): no filter for %s containers, running without a seccomp filter\n", seccomp.NativeArch())
		return nil
	}
	f, err := seccomp.Build(seccompDeny, seccomp.ModeDeny, nil, seccomp.ErrnoAction(unix.EPERM), nil)
	if err != nil {
		return err
	}
	prog, err := seccomp.Compile(f)
	if err != nil {
		return err
	}
	return seccomp.Install(prog)
}

// newSessionKeyring gives the calling thread, the one that execs the
// init, an empty session keyring, as systemd-nspawn's setup_keyring does:
// the one the launcher was started with, and root's keys in it, must not
// reach the container. A kernel without keyrings, or a policy that
// refuses them, is no reason to fail.
//
// Not unix.KeyctlJoinSessionKeyring, which cannot ask for an unnamed
// keyring.
func newSessionKeyring() error {
	_, err := unix.KeyctlInt(unix.KEYCTL_JOIN_SESSION_KEYRING, 0, 0, 0, 0)
	if err != nil && err != unix.ENOSYS && err != unix.EPERM && err != unix.EACCES {
		return fmt.Errorf("new session keyring: %w", err)
	}
	return nil
}

// defaultSignals gives the init default signal dispositions and an empty
// signal mask, as systemd-nspawn does, and not what the launcher was
// started with: nohup ignores SIGHUP, a shell without job control ignores
// SIGINT and SIGQUIT for a command it runs in the background, and an
// ignored signal stays ignored through exec, in the init and everything
// it starts. The mask is the calling thread's, which execs the init.
func defaultSignals() error {
	// The runtime cannot set a signal back to its default, but exec does
	// so for every signal with a handler, and Notify installs those.
	signal.Notify(make(chan os.Signal, 1))
	if err := unix.PthreadSigmask(unix.SIG_SETMASK, &unix.Sigset_t{}, nil); err != nil {
		return fmt.Errorf("reset the signal mask: %w", err)
	}
	return nil
}

// diagnoseExecFailure looks at the failed exec target and produces a
// human hint for the two most common causes: file-not-found and
// glibc-vs-musl interpreter mismatch. Returns "" when nothing useful
// can be surfaced (in that case the raw errno wins).
func diagnoseExecFailure(path string, execErr error) string {
	if !errors.Is(execErr, syscall.ENOENT) {
		return ""
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return fmt.Sprintf(" (%s does not exist inside the container — did setup-rootfs.sh copy it?)", path)
	}
	// Binary exists. Read the ELF interpreter path (PT_INTERP)
	// via the standard bytes at the start of the file to detect a
	// glibc-vs-musl mismatch.
	interp := readELFInterpreter(path)
	if interp == "" {
		return ""
	}
	if _, err := os.Stat(interp); errors.Is(err, fs.ErrNotExist) {
		return fmt.Sprintf(" (interpreter %s missing — %s is dynamically linked; rebuild with CGO_ENABLED=0 for musl containers)", interp, path)
	}
	return ""
}

// readELFInterpreter returns the PT_INTERP segment payload from an
// ELF64 binary, or "" if the file isn't a supported ELF or the
// segment can't be located quickly. Only meant as a diagnostic hint
// — a proper ELF parser lives in debug/elf but pulling that in for
// a one-shot error message is overkill.
func readELFInterpreter(path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 64 {
		return ""
	}
	// ELF64 magic + class byte 2 (64-bit)
	if string(data[:4]) != "\x7fELF" || data[4] != 2 {
		return ""
	}
	// Walk .interp section by scanning for the well-known interpreter
	// path prefixes. This is a heuristic — sufficient for the two
	// distros we care about (musl vs glibc) and avoids a full ELF
	// parse for a hint-only string.
	for _, prefix := range []string{"/lib64/ld-linux", "/lib/ld-linux", "/lib/ld-musl"} {
		if idx := indexOfString(data, prefix); idx >= 0 {
			// Read until NUL to get the full interpreter path.
			end := idx
			for end < len(data) && data[end] != 0 {
				end++
			}
			return string(data[idx:end])
		}
	}
	return ""
}

func indexOfString(haystack []byte, needle string) int {
	nb := []byte(needle)
	for i := 0; i+len(nb) <= len(haystack); i++ {
		match := true
		for j := 0; j < len(nb); j++ {
			if haystack[i+j] != nb[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
