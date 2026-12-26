package process

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/dirtrust"
	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/seccomp"
)

// bytesReader wraps a []byte as an io.Reader for stdin injection.
// os/exec accepts any io.Reader as Cmd.Stdin; it copies through a
// pipe in a goroutine and closes the write end when the reader
// returns io.EOF, giving the child the "read data, then see EOF"
// contract required by StandardInputText= / StandardInputData=.
func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// StartProcess starts a child process with the given parameters.
// It returns the PID and a channel that will receive exactly one ChildExit
// when the process terminates. The caller must read from the channel.
//
// If the command cannot be started at all (e.g., binary not found),
// an error is returned and no channel/PID is produced.
// waitStatusGrace bounds how long the wait goroutine will hold out for a
// routed status after cmd.Wait() admits it has none. It is a safety net
// against a hang, not part of the normal path: the router keeps statuses
// reaped before registration, so the value only has to be longer than the
// gap between a reap and its Route call.
var waitStatusGrace = 5 * time.Second

// consoleDevice is what options = runs-on-console opens; a variable for
// the tests.
var consoleDevice = "/dev/console"

// notApplied reports what a start that goes ahead does without.
func notApplied(params *ExecParams, msg string) {
	switch {
	case params.NotApplied != nil:
		params.NotApplied(msg)
	case params.Warn != nil:
		params.Warn(msg)
	default:
		fmt.Fprintf(os.Stderr, "slinit: %s: %s\n", params.ServiceName, msg)
	}
}

func StartProcess(params ExecParams) (int, <-chan ChildExit, error) {
	if len(params.Command) == 0 {
		return 0, nil, &ExecError{Stage: StageDoExec, Err: os.ErrInvalid}
	}

	// private-pids: the main process only. systemd leaves control
	// processes in the manager's PID namespace (exec_needs_pid_namespace),
	// where a reload-command's kill $MAINPID finds the service.
	if params.ControlProcess {
		params.PrivatePIDs = false
	}
	if params.PrivatePIDs {
		params.Cloneflags |= syscall.CLONE_NEWPID
	}

	// Load any service-shipped AppArmor profile into the kernel before
	// the child starts. This is a kernel-side operation (not per-task),
	// so the parent does it; a failure aborts the start because a
	// security control must never silently degrade to unconfined.
	if params.AppArmorLoadProfile != "" {
		if err := loadAppArmorProfile(params.AppArmorLoadProfile); err != nil {
			return 0, nil, &ExecError{Stage: StageDoExec, Err: err}
		}
	}

	// Who the process is on the host: with a namespace-user not the IDs
	// of run-as, which are the namespace's.
	ids, err := params.userNSIDs()
	if err != nil {
		return 0, nil, &ExecError{Stage: StageDoExec, Err: err}
	}

	// Create the service's runtime/state/cache/logs/configuration
	// directories before the child starts, owned by the run-as user.
	// A failure aborts the start: a service that cannot get its
	// StateDirectory must not run as if it had one.
	if err := EnsureServiceDirs(params); err != nil {
		return 0, nil, &ExecError{Stage: StageDoExec, Err: err}
	}

	// Populate $CREDENTIALS_DIRECTORY from the configured sources.
	// A failure aborts the start — running without an expected
	// credential is worse than not running, and secrets are by design
	// the kind of input you must not silently degrade away from.
	//
	// A stop-command runs while the main process still uses the
	// directory: remounting it would swap the daemon's credentials out
	// from under it, and the undo below would unmount and remove them
	// all if the stop-command then failed to start. So it reuses a
	// directory that is already mounted and leaves cleanup to the
	// service's stop.
	var credDir string
	ownCreds := false
	if len(params.Credentials) > 0 && params.ReuseCredentials && credentialsMounted(params.ServiceName) {
		credDir = CredentialsDir(params.ServiceName)
	} else {
		sources := resolveInherited(params.Credentials, func(s CredentialSource) {
			if params.Info != nil {
				params.Info(fmt.Sprintf("load-credential: %q is neither among slinit's own credentials nor in a credential store; the service starts without it", s.Inherit))
			}
		})
		credDir, err = SetupCredentials(params.ServiceName, sources, ids.uid, ids.gid)
		if err != nil {
			return 0, nil, &ExecError{Stage: StageDoExec, Err: err}
		}
		ownCreds = credDir != ""
	}
	params.credentialsDir = credDir

	// Everything acquired from here until the child is started is
	// released by undo if StartProcess returns without starting it.
	// Only the cmd.Start failure used to clean up; every earlier
	// return leaked, and a leaked lock-file descriptor kept its flock,
	// so the next start failed "lock-file already locked" until slinit
	// itself restarted.
	var undo []func()
	started := false
	defer func() {
		if started {
			return
		}
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}()

	if ownCreds {
		// Roll back the credentials tmpfs so a failed start does not
		// leave a populated /run/credentials/<svc>/ behind.
		undo = append(undo, func() { _ = CleanupCredentials(params.ServiceName) })
	}
	if credDir != "" {
		// Add CREDENTIALS_DIRECTORY to env, building Env if needed.
		if cap(params.Env) == 0 {
			params.Env = []string{"CREDENTIALS_DIRECTORY=" + credDir}
		} else {
			params.Env = append(params.Env, "CREDENTIALS_DIRECTORY="+credDir)
		}
	}

	// mlockall and set_mempolicy operate on the calling process, so
	// they cannot be applied to a fork()ed child from outside. When
	// either is configured we prepend slinit-runner to the command —
	// the runner applies the syscalls then exec()s the real program
	// in place, so the running process is the one slinit ultimately
	// supervises (PID and signals match).
	// inetd `nowait`: prepend slinit-inetd, which takes the listener,
	// accepts, and runs one instance of the real program per connection
	// with the connected socket on stdio.
	//
	// This happens BEFORE the runner decision, so when both apply the
	// composition is runner -> slinit-inetd -> program. That order is
	// deliberate: the hardening lands on the helper, and seccomp
	// filters, the capability bounding set, namespaces and the dropped
	// credential are all inherited across the helper's fork and exec,
	// so every per-connection instance runs confined too.
	//
	// Fail closed when the helper is absent. Starting anyway would hand
	// the service its LISTENER instead, which is not a degraded version
	// of per-connection semantics but a different protocol: the program
	// would accept once itself, or read a listening socket as if it
	// were a connection, and look like it started fine either way. That
	// is the same reasoning confinement uses — an invisible behaviour
	// change is worse than a service that does not start.
	if params.SocketAccept {
		if params.InetdPath == "" {
			return 0, nil, fmt.Errorf(
				"service asks for socket-accept but slinit-inetd was not found: " +
					"refusing to start it with the listener on stdio instead " +
					"(install slinit-inetd beside the slinit binary, or in /sbin)")
		}
		// The limits a Go program cannot run under are the instance's.
		// On the helper, 64M of address space kept it from starting.
		if late, rest := splitRunnerRlimits(params.Rlimits); len(late) > 0 {
			if filterDenies(params, "prlimit64") {
				if params.Warn != nil {
					params.Warn("system-call-filter refuses prlimit64: rlimit-as, rlimit-data, " +
						"rlimit-nproc and rlimit-stack apply to slinit-inetd as well as to each instance")
				}
			} else {
				params.inetdRlimits, params.Rlimits = late, rest
				// The helper runs as the service's user, who may
				// not raise a hard limit.
				params.raiseRlimits = late
			}
		}
		params.Command = append(inetdArgs(params), params.Command...)
	}

	command := params.Command
	// A service with attributes slinit sets from outside after the fork
	// (nice, rlimits, affinity, scheduling, ioprio, oom_score_adj) also
	// goes through the runner, which waits at a start gate until they
	// are in place; see startGate below.
	params.bornOutside = params.CgroupPath != "" && cgroupNotOurs(params)
	if params.bornOutside && params.Cloneflags&syscall.CLONE_NEWCGROUP != 0 {
		return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: fmt.Errorf(
			"cgroup %s is under another user's control: no cgroup namespace can be made in it", params.CgroupPath)}
	}
	// Where clone3 is refused the child is born in slinit's cgroup too, if the
	// service's can be made (cgroupFD below).
	params.noCloneInto = params.CgroupPath != "" && params.Cloneflags&syscall.CLONE_NEWCGROUP == 0 && clone3Refused()
	wrapped := (needsRunnerWrap(params) || hasPostForkAttrs(params)) && params.RunnerPath != ""
	execReported := !wrapped && (runAsNeedsRunner(params) || ipcNeedsRunner(params))
	// Here and not in the loader: a service that would not start through
	// slinit-runner, or not as it did, goes without.
	if wrapped || execReported {
		params.implyMountNS()
	}
	if params.Cloneflags&syscall.CLONE_NEWNS != 0 && os.Geteuid() == 0 {
		// There before the runner covers it: made later, for another
		// service, it would be uncovered in this one's namespace. Where
		// it cannot be made no service gets credentials either.
		_ = os.Mkdir(credentialsRoot, 0o755)
	}
	if execReported {
		if err := resolveForRunner(&params); err != nil {
			return 0, nil, &ExecError{Stage: StageDoExec, Err: err}
		}
		// Unasked, the runner has the service ignore SIGPIPE.
		params.IgnoreSIGPIPESet, params.IgnoreSIGPIPE = true, false
		command, wrapped = params.Command, true
	}
	if (bornOutside(params) || params.noCloneInto) && !wrapped && hasCgroupFilter(params) {
		// Without the start gate the first instructions would run
		// outside the cgroup, past the filter.
		return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: errors.New(
			"a device, IP or bind filter on a delegated cgroup, or without clone3(2), needs slinit-runner, which was not found")}
	}

	// Without the runner, everything it would have applied is silently
	// skipped — and this used to be literally silent: no error, no log, a
	// service running with none of the seccomp, LSM confinement or
	// capability bounds its configuration asked for, looking perfectly
	// healthy. no-new-privs already refused to start in that situation
	// (see applyNoNewPrivs); the rest did not.
	//
	// Confinement now fails closed like it does, because a service whose
	// configuration claims it is sandboxed and is not is worse than a
	// service that does not start: the first is a hole nobody sees, the
	// second is an error somebody fixes. Everything else the runner does —
	// mlockall, NUMA policy, THP, coredump filters, debug=yes — is reported
	// loudly and skipped, since refusing to boot over a lost performance
	// knob would be the larger harm.
	if (needsRunnerWrap(params) || ImpliesMountNS(params.Cloneflags, params.HostMounts)) && params.RunnerPath == "" {
		if missing := runnerSecurityFeatures(params); len(missing) > 0 {
			return 0, nil, fmt.Errorf(
				"service asks for %s but slinit-runner was not found: refusing to "+
					"start it unconfined (install slinit-runner beside the slinit "+
					"binary, or in /sbin)", strings.Join(missing, ", "))
		}
		msg := "slinit-runner not found — mlockall/NUMA/THP/debug " +
			"options, LISTEN_PID, a private network's loopback and /sys and a private IPC namespace's /dev/mqueue were skipped; the service starts without them " +
			"(a socket-activated daemon will not find its sockets)"
		if params.Warn != nil {
			params.Warn(msg)
		} else {
			fmt.Fprintf(os.Stderr, "slinit: %s: %s\n", params.ServiceName, msg)
		}
	}

	if wrapped {
		// AS and DATA go to the runner, which sets them just before its
		// exec; the rest are still applied from outside behind the start
		// gate.
		params.runnerRlimits, params.Rlimits = splitRunnerRlimits(params.Rlimits)
		// The runner raises a hard limit itself, except in a user
		// namespace of its own, where it may not.
		if params.Cloneflags&syscall.CLONE_NEWUSER != 0 || params.PrivateUsers != "" {
			params.raiseRlimits = append(params.raiseRlimits, params.runnerRlimits...)
		}
		command = wrapWithRunner(params)
	}

	cmd := exec.Command(command[0], command[1:]...)

	// argv[0] override (runit chpst -b). Only apply in the unwrapped
	// path — wrapWithRunner emits --argv0 so the runner does the
	// substitution across its own exec.
	if !wrapped && params.Argv0 != "" {
		cmd.Args[0] = params.Argv0
	}

	// Working directory. Under the runner, the runner changes into it
	// after the credential drop (see wrapWithRunner).
	if params.WorkingDir != "" && !wrapped {
		cmd.Dir = params.WorkingDir
	}

	// Environment: slinit's own (filtered by InheritEnv), then the
	// service's. Nil leaves exec to inherit everything; baseEnv is that
	// everything, for the additions below to start from.
	if len(params.Env) > 0 || params.InheritEnv != nil {
		cmd.Env = InheritedEnv(params.Env, params.InheritEnv)
	}
	baseEnv := os.Environ()
	if params.Chroot == "" {
		findInOwnPath(cmd, command[0])
	}

	// Set process group so we can signal the group later
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	// Credential setup (run as different user/group).
	//
	// When the service combines a non-root credential with any runner
	// feature (mlockall, mempolicy, AppArmor, sandbox, seccomp,
	// hardening) the credential drop has to happen *inside*
	// slinit-runner instead of at fork time: every one of those ops
	// either needs CAP_SYS_ADMIN / CAP_IPC_LOCK / CAP_MAC_ADMIN, all of
	// which a UID drop to (say) nobody would strip before the runner
	// ever started. wrapWithRunner emits matching
	// --run-as-uid/--run-as-gid/--ambient-cap flags so the runner does
	// the drop after setup, keeping AmbientCaps preserved via
	// PR_SET_KEEPCAPS + a fresh PR_CAP_AMBIENT_RAISE.
	setsCredential := params.setsCredential()
	deferRunAsToRunner := wrapped && setsCredential
	if !deferRunAsToRunner && setsCredential {
		cmd.SysProcAttr.Credential = &syscall.Credential{
			Uid:    params.RunAsUID,
			Gid:    params.RunAsGID,
			Groups: params.SupplementaryGIDs,
		}
	}

	// Ambient capabilities (applied in child between fork and exec).
	// Same caveat as above: when run-as is deferred to the runner, the
	// kernel would clear the ambient set on the UID drop, so we let the
	// runner re-raise them after setresuid.
	if len(params.AmbientCaps) > 0 && !deferRunAsToRunner {
		cmd.SysProcAttr.AmbientCaps = params.AmbientCaps
	}

	// Chroot support. Under the runner it is the runner that enters the
	// jail: chrooting at fork made the kernel resolve the runner's own
	// path inside the jail, so the service either failed to start or ran
	// whatever binary the jail held at that path, as root and with none
	// of the confinement it asked for.
	if params.Chroot != "" && !wrapped {
		cmd.SysProcAttr.Chroot = params.Chroot
	}

	// New session (setsid) — overrides default Setpgid
	if params.NewSession && !params.OnConsole {
		cmd.SysProcAttr.Setpgid = false
		cmd.SysProcAttr.Setsid = true
	}

	// Namespace isolation via clone flags
	if params.Cloneflags != 0 {
		cmd.SysProcAttr.Cloneflags = params.Cloneflags

		// User namespace requires UID/GID mappings
		if params.Cloneflags&syscall.CLONE_NEWUSER != 0 {
			if len(params.UidMappings) > 0 {
				cmd.SysProcAttr.UidMappings = params.UidMappings
			} else {
				cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{
					{ContainerID: 0, HostID: os.Getuid(), Size: 1},
				}
			}
			if len(params.GidMappings) > 0 {
				cmd.SysProcAttr.GidMappings = params.GidMappings
			} else {
				cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{
					{ContainerID: 0, HostID: os.Getgid(), Size: 1},
				}
			}
			// The map leaves slinit's user out: the process becomes the
			// namespace's root, see userNSIDs. So does the runner that
			// drops to run-as later; where the namespace has no root it
			// stays as it is, and fails at the drop.
			first := ids
			if deferRunAsToRunner {
				root := params
				root.RunAsUID, root.RunAsGID, root.SupplementaryGIDs = 0, 0, nil
				if first, err = root.userNSIDs(); err != nil {
					first = userNSIDs{}
				}
			}
			if first.become {
				cmd.SysProcAttr.Credential = &syscall.Credential{Uid: first.insideUID, Gid: first.insideGID}
			}
			// Without setgroups(2) a process that changes its user
			// would keep slinit's supplementary groups.
			if first.become || setsCredential {
				cmd.SysProcAttr.GidMappingsEnableSetgroups = setgroupsAllowed()
			}
		}
	}
	if params.PrivateUsers != "" {
		if err := setPrivateUsers(cmd.SysProcAttr, &params, os.Getuid(), os.Getgid()); err != nil {
			return 0, nil, &ExecError{Stage: StageDoExec, Err: err}
		}
	}

	// Lock file: acquire exclusive non-blocking flock before exec.
	// O_NOFOLLOW prevents an attacker from pre-creating the path as a
	// symlink to a system file — slinit runs as root so following the
	// link would let any local user influence which file gets locked
	// (DoS by holding a lock on a real lockfile elsewhere).
	var lockFD *os.File
	if params.LockFile != "" {
		var err error
		// O_NONBLOCK: a FIFO at the path with no reader fails with
		// ENXIO instead of blocking PID 1 in open(2). The fd is only
		// ever flocked, so its mode does not matter.
		// Resolved by safepath: a symlink a service's user planted on
		// the path does not have root create the file elsewhere.
		lfd, err := safepath.OpenFileFor(params.LockFile, unix.O_CREAT|unix.O_WRONLY|unix.O_NONBLOCK, 0600, pathSelf())
		if err != nil {
			return 0, nil, &ExecError{Stage: StageDoExec, Err: fmt.Errorf("lock-file open: %w", err)}
		}
		lockFD = os.NewFile(uintptr(lfd), params.LockFile)
		if err := syscall.Flock(int(lockFD.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			lockFD.Close()
			return 0, nil, &ExecError{Stage: StageDoExec, Err: fmt.Errorf("lock-file already locked: %s", params.LockFile)}
		}
		undo = append(undo, func() { lockFD.Close() })
		// lockFD stays open for the lifetime of the process (flock released on close)
	}

	// Virtual TTY: open slave PTY as stdin/stdout/stderr, create new session
	var ptySlaveFd *os.File
	if params.PTYSlave != "" {
		var err error
		ptySlaveFd, err = os.OpenFile(params.PTYSlave, os.O_RDWR|syscall.O_NOCTTY, 0)
		if err != nil {
			// Without it the process ran on /dev/null and an attach to
			// its terminal showed nothing, with no word of why.
			return 0, nil, &ExecError{Stage: StageDoExec, Err: fmt.Errorf("virtual tty: %w", err)}
		}
		undo = append(undo, func() { ptySlaveFd.Close() })
		cmd.Stdin = ptySlaveFd
		cmd.Stdout = ptySlaveFd
		cmd.Stderr = ptySlaveFd
		cmd.SysProcAttr.Setpgid = false
		cmd.SysProcAttr.Setsid = true
		cmd.SysProcAttr.Setctty = true
		cmd.SysProcAttr.Ctty = 0 // fd 0 (stdin) = pty slave
	}

	// Console handling: open /dev/console (or an operator-picked TTY
	// via TTYPath), create new session, set controlling terminal.
	// TTYPath is more specific and wins over OnConsole when both are
	// set — a getty-style service configures a specific tty and
	// doesn't want /dev/console instead.
	var consoleFd *os.File
	usePTS := params.PTYSlave == "" && (params.OnConsole || params.TTYPath != "")
	if usePTS {
		var err error
		if params.TTYPath != "" {
			consoleFd, err = setupTTY(params)
		} else {
			consoleFd, err = os.OpenFile(consoleDevice, os.O_RDWR, 0)
		}
		if err != nil {
			what := "tty-path"
			if params.TTYPath == "" {
				what = "the console"
			}
			notApplied(&params, fmt.Sprintf("%s cannot be used: %v; the service runs on slinit's own input and output instead", what, err))
			// Fallback to inherited stdin/stdout/stderr
			cmd.Stdin = os.Stdin
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
		} else {
			undo = append(undo, func() { consoleFd.Close() })
			cmd.Stdin = consoleFd
			cmd.Stdout = consoleFd
			cmd.Stderr = consoleFd
			// Create new session so the child is session leader.
			cmd.SysProcAttr.Setpgid = false // Setsid implies new pgid
			cmd.SysProcAttr.Setsid = true
			// Only set /dev/console as controlling terminal when unmask-intr
			// is enabled. With a controlling terminal, the child receives
			// terminal-generated signals (SIGINT from Ctrl+C, SIGQUIT, SIGTSTP).
			// Without it, the child can still read/write the console via fds
			// but is shielded from keyboard signals — matching dinit's default
			// behavior of masking SIGINT for console services.
			if params.UnmaskSigint {
				cmd.SysProcAttr.Setctty = true
				cmd.SysProcAttr.Ctty = 0 // fd 0 (stdin) = /dev/console
			}
		}
	} else {
		// Capture stdout/stderr to a pipe for log buffering or piping.
		// When ErrorPipe is set, stderr goes to a separate pipe (used by
		// the error-logger feature for piping stderr to a different command).
		// Either can be set without the other: stderr-logfile with no
		// logfile captures stderr alone.
		if params.OutputPipe != nil {
			cmd.Stdout = params.OutputPipe
			cmd.Stderr = params.OutputPipe
		}
		if params.ErrorPipe != nil {
			cmd.Stderr = params.ErrorPipe
		}
	}

	// Wire stdin from input pipe (consumer-of)
	if params.InputPipe != nil && !params.OnConsole {
		cmd.Stdin = params.InputPipe
	}

	// systemd StandardInputText= / StandardInputData= — pre-feed the
	// child's stdin with the bytes the operator baked into the
	// config. Wins over CloseStdin: closing an already-fed pipe
	// still lets the child read the bytes before seeing EOF, which
	// is the expected semantics for one-shot services that consume
	// their config off stdin.
	if params.StdinBytes != nil {
		cmd.Stdin = bytesReader(params.StdinBytes)
	}

	// launchd StandardInPath: fd 0 reads from a file. Opened here
	// rather than in the child because a failure has to be reported as
	// a start failure — a service told to read a file that is not there
	// should not come up reading /dev/null instead and look healthy.
	if params.StdinFile != "" {
		// O_NONBLOCK so a FIFO with no writer cannot block PID 1 in
		// open(2); the child gets fd 0 back in blocking mode.
		fd, err := unix.Open(params.StdinFile, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err == nil {
			// Read-only, a FIFO opened that way reads end-of-file
			// until a writer connects, so a daemon fed through it
			// would exit at start. Opened read-write (Linux allows it
			// without blocking), fd 0 waits for data, as it did when
			// the open itself waited for a writer. Without write
			// permission it stays read-only.
			var st unix.Stat_t
			if unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFIFO {
				if rw, err := unix.Open(params.StdinFile, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0); err == nil {
					unix.Close(fd)
					fd = rw
				}
			}
			if err = unix.SetNonblock(fd, false); err != nil {
				unix.Close(fd)
			}
		}
		if err != nil {
			return 0, nil, fmt.Errorf("standard-input-file %s: %w", params.StdinFile,
				&os.PathError{Op: "open", Path: params.StdinFile, Err: err})
		}
		f := os.NewFile(uintptr(fd), params.StdinFile)
		defer f.Close()
		cmd.Stdin = f
	}

	// Close stdin/stdout/stderr: redirect to /dev/null (runit -0/-1/-2 style)
	if params.CloseStdin && cmd.Stdin == nil {
		devNull, err := os.Open("/dev/null")
		if err == nil {
			cmd.Stdin = devNull
			defer devNull.Close()
		}
	}
	if params.CloseStdout && cmd.Stdout == nil {
		devNull, err := os.OpenFile("/dev/null", os.O_WRONLY, 0)
		if err == nil {
			cmd.Stdout = devNull
			defer devNull.Close()
		}
	}
	if params.CloseStderr && cmd.Stderr == nil {
		devNull, err := os.OpenFile("/dev/null", os.O_WRONLY, 0)
		if err == nil {
			cmd.Stderr = devNull
			defer devNull.Close()
		}
	}

	// Set up extra file descriptors for the child process.
	// ExtraFiles[i] becomes fd 3+i in the child.
	//
	// Ordering: socket activation fd MUST be fd 3 (systemd convention),
	// so socket goes first. Readiness notification pipe follows.
	var extraFdNullFiles []*os.File // /dev/null files to close after start

	// Socket activation: pre-opened listening sockets starting at fd 3.
	// Order: fd-store handoffs first (so a restart re-attaches its old
	// sockets at the same fd numbers), then SocketFD + extras.
	var storedNames []string
	nFDs := 0
	for _, e := range params.StoredFDs {
		if e.File == nil {
			continue
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, e.File)
		storedNames = append(storedNames, e.Name)
		nFDs++
	}
	nSockets := 0
	if params.SocketFD != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, params.SocketFD)
		nSockets++
		for _, extraFD := range params.ExtraSocketFDs {
			cmd.ExtraFiles = append(cmd.ExtraFiles, extraFD)
			nSockets++
		}
	}
	nFDs += nSockets
	// systemd OpenFile= — open each configured path, append to
	// ExtraFiles, and carry the fdname alongside LISTEN_FDNAMES so
	// the child can look it up by name. Opened files are closed on
	// the parent side after cmd.Start(); the kernel keeps the file
	// alive as long as the child holds its fd.
	openedForClose := make([]*os.File, 0, len(params.OpenFiles))
	openNames := make([]string, 0, len(params.OpenFiles))
	for _, of := range params.OpenFiles {
		f, err := openConfiguredFile(of)
		if err != nil {
			return 0, nil, fmt.Errorf("open-file %q: %w", of.Path, err)
		}
		undo = append(undo, func() { f.Close() })
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
		openedForClose = append(openedForClose, f)
		openNames = append(openNames, of.FDName)
		nFDs++
	}

	if nFDs > 0 {
		listenEnv := fmt.Sprintf("LISTEN_FDS=%d", nFDs)
		if cmd.Env == nil {
			cmd.Env = append(baseEnv[:len(baseEnv):len(baseEnv)], listenEnv)
		} else {
			cmd.Env = append(cmd.Env, listenEnv)
		}
		if names, ok := listenFDNames(storedNames, nSockets, params.SocketFDNames, openNames); ok {
			cmd.Env = append(cmd.Env, "LISTEN_FDNAMES="+names)
		}
		// LISTEN_PID is exported by slinit-runner (--listen-pid), which
		// is the only code that runs as the service's pid before exec.
	}

	// $NOTIFY_SOCKET for sd_notify FDSTORE=1 messages.
	if params.NotifySocketPath != "" {
		notifyEnv := "NOTIFY_SOCKET=" + params.NotifySocketPath
		if cmd.Env == nil {
			cmd.Env = append(baseEnv[:len(baseEnv):len(baseEnv)], notifyEnv)
		} else {
			cmd.Env = append(cmd.Env, notifyEnv)
		}
	}

	// Readiness notification pipe
	if params.NotifyPipe != nil {
		targetFD := 3 // default: first ExtraFile slot = fd 3
		if params.ForceNotifyFD >= 3 {
			targetFD = params.ForceNotifyFD
		}

		// If socket already occupies fd 3, shift notify target up
		baseOffset := len(cmd.ExtraFiles)
		if targetFD < 3+baseOffset {
			targetFD = 3 + baseOffset
		}

		// Fill ExtraFiles up to the target slot
		slotIndex := targetFD - 3
		for len(cmd.ExtraFiles) < slotIndex {
			devNull, err := os.Open("/dev/null")
			if err != nil {
				return 0, nil, &ExecError{Stage: StageArrangeFDs, Err: err}
			}
			extraFdNullFiles = append(extraFdNullFiles, devNull)
			undo = append(undo, func() { devNull.Close() })
			cmd.ExtraFiles = append(cmd.ExtraFiles, devNull)
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, params.NotifyPipe)

		// Set environment variable with the actual fd number
		actualFD := 3 + len(cmd.ExtraFiles) - 1
		if params.NotifyVar != "" {
			if cmd.Env == nil {
				cmd.Env = make([]string, len(baseEnv), len(baseEnv)+2)
				copy(cmd.Env, baseEnv)
			}
			cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", params.NotifyVar, actualFD))
		}
	}

	// Control socket fd (pass-cs-fd): append after other extra fds
	if params.ControlSocketFD != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, params.ControlSocketFD)
		csFD := 3 + len(cmd.ExtraFiles) - 1
		if cmd.Env == nil {
			cmd.Env = make([]string, len(baseEnv), len(baseEnv)+2)
			copy(cmd.Env, baseEnv)
		}
		cmd.Env = append(cmd.Env, fmt.Sprintf("SLINIT_CS_FD=%d", csFD))
		// DINIT_CS_FD is the name documented in dinit-service.5 and
		// consumed by dinit-native scripts + `dinitctl
		// --use-passed-cfd`. Exported alongside SLINIT_CS_FD so both
		// vocabularies see the same fd number.
		cmd.Env = append(cmd.Env, fmt.Sprintf("DINIT_CS_FD=%d", csFD))
	}

	// Start gate. The attributes applyPostForkAttrs sets act on the
	// child from outside, after cmd.Start, and the child is already
	// running then: whatever a service forked in its first moments ran
	// without them (a FIFO service's first child was SCHED_OTHER even
	// with sched-reset-on-fork = no). The runner reads this pipe to EOF
	// before anything else, and slinit closes the write end only once
	// the attributes are set, so nothing of the service runs before.
	// The fd number travels in the environment because the runner's
	// argv is built before the extra fds are laid out; the runner
	// removes it before its exec.
	var gateW *os.File
	if wrapped && hasPostForkAttrs(params) {
		gateR, w, err := os.Pipe()
		if err != nil {
			return 0, nil, &ExecError{Stage: StageArrangeFDs, Err: err}
		}
		gateW = w
		undo = append(undo, func() { gateR.Close(); w.Close() })
		openedForClose = append(openedForClose, gateR)
		cmd.ExtraFiles = append(cmd.ExtraFiles, gateR)
		if cmd.Env == nil {
			cmd.Env = make([]string, len(baseEnv), len(baseEnv)+1)
			copy(cmd.Env, baseEnv)
		}
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", StartGateEnv, 3+len(cmd.ExtraFiles)-1))
	}
	defer func() {
		if gateW != nil {
			gateW.Close()
		}
	}()

	var status *execStatus
	if execReported {
		if cmd.Env == nil {
			cmd.Env = baseEnv
		}
		var err error
		if status, err = newExecStatus(cmd, params.Command[0]); err != nil {
			return 0, nil, &ExecError{Stage: StageArrangeFDs, Err: err}
		}
		undo = append(undo, status.close)
	}

	// Cgroup pre-attach: open the target cgroup as a directory fd and
	// route fork through clone3+CLONE_INTO_CGROUP. Without this, the
	// child shell could fork (e.g. setsid'd) grandchildren in the root
	// cgroup before the parent's post-fork cgroup.procs write lands,
	// defeating `kill-all-on-stop`. Best-effort: on older kernels we
	// fall back to the post-fork attach in applyPostForkAttrs.
	var cgroupFD *os.File
	if params.CgroupPath != "" {
		for _, s := range params.SliceSettings {
			s.Written(applyCgroupSettings(s.Path, s.Settings, params.cgroupLevels()))
		}
		if params.CgroupWriting != nil {
			params.CgroupWriting()
		}
		if fd, written, err := PrepareCgroupForFD(params.CgroupPath, params.CgroupSettings, params.cgroupLevels()); err == nil {
			cgroupFD, params.cgroupWritten = fd, written
			if params.Cloneflags&syscall.CLONE_NEWCGROUP != 0 && clone3Refused() {
				fd.Close()
				return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: errors.New(
					"namespace-cgroup needs a process born in the service's cgroup, and clone3(2) is refused here " +
						"(by a container's seccomp filter, or a kernel before 5.3)")}
			}
			cmd.SysProcAttr.UseCgroupFD = true
			cmd.SysProcAttr.CgroupFD = int(fd.Fd())
		}
	}
	defer func() {
		if cgroupFD != nil {
			cgroupFD.Close()
		}
	}()

	// The device filter, on the cgroup before the fork: the child is
	// born in it (CLONE_INTO_CGROUP), so nothing of the service runs
	// without the filter. It confines, so one that cannot be put in
	// place fails the start, where systemd runs the service with every
	// device and a warning.
	if err := applyDeviceFilter(params, cgroupFD); err != nil {
		return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: err}
	}
	if len(params.IPAddressAllow) > 0 || len(params.IPAddressDeny) > 0 || params.DetachIPFilter {
		if err := applyIPFilter(params, cgroupFD); err != nil {
			return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: err}
		}
	}
	if len(params.SocketBindAllow) > 0 || len(params.SocketBindDeny) > 0 || params.DetachBindFilter {
		if err := applyBindFilter(params, cgroupFD); err != nil {
			return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: err}
		}
	}
	if err := applyIfaceFilter(params, cgroupFD); err != nil {
		return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: err}
	}

	// Delegation, once the directory exists and before the payload can
	// look at it. Deliberately after the settings above: slinit's own
	// limits are written while it still owns the files, so a delegated
	// payload inherits a subtree that is already constrained rather than
	// one it could have widened first.
	if params.Delegate && params.CgroupPath != "" {
		ctrls := params.DelegateControllers
		if len(ctrls) == 0 {
			// Everything the levels above can pass down.
			ctrls = params.cgroupLevels().offered(params.CgroupPath)
		}
		levels := params.cgroupLevels()
		if params.DelegateMissing != nil {
			levels.Warn = params.DelegateMissing
		}
		uid, gid := -1, -1
		if ids.uid != 0 {
			uid = int(ids.uid)
		}
		if ids.gid != 0 {
			gid = int(ids.gid)
		}
		if err := DelegateCgroup(params.CgroupPath, ctrls, uid, gid, levels); err != nil {
			// Fatal for a cgroup the service asked for (slice or cgroup):
			// a payload that expects to manage its own cgroups must not
			// start without them. A cgroup slinit gave a systemd unit on
			// its own is best-effort: such a unit had nothing delegated
			// before it got one, so it starts without, and says so.
			if !params.CgroupBestEffort {
				return 0, nil, fmt.Errorf("delegate cgroup %s: %w", params.CgroupPath, err)
			}
			if params.Warn != nil {
				params.Warn(fmt.Sprintf("delegate cgroup %s: %v; started without the delegation", params.CgroupPath, err))
			}
			params.Delegate = false
			if params.DelegationSkipped != nil {
				params.DelegationSkipped()
			}
		}
		// The main process in its delegate-subgroup, a control process
		// in ".control" (SpawnCgroupPath): made after the delegation and
		// handed to the service's user as the delegated cgroup is, and
		// the child moved there after the fork (bornOutside). The limits
		// and filters above stay on the service's cgroup, which its
		// children inherit.
		// With a cgroup namespace the child is still born in the
		// service's cgroup, which then becomes the namespace's root, and
		// is moved into the subgroup at the start gate (moveAfterFork):
		// born in the subgroup, the payload would see only that, and
		// could not manage the delegated cgroup it was given. systemd
		// unshares in the service's cgroup and attaches after, too.
		if sp := params.SpawnCgroupPath(); params.Delegate && sp != params.CgroupPath {
			if err := DelegateCgroup(sp, nil, uid, gid, CgroupLevels{}); err != nil {
				return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: fmt.Errorf("cgroup %s: %w", sp, err)}
			}
		}
	}
	// Not into a cgroup somebody else can freeze (cgroupNotOurs): the
	// child is born in slinit's own and moved at the start gate.
	outside := bornOutside(params) || params.noCloneInto && cgroupFD != nil
	if outside && cgroupFD != nil {
		cgroupFD.Close()
		cgroupFD = nil
		cmd.SysProcAttr.UseCgroupFD = false
	}
	if outside && !wrapped && params.Warn != nil { // no gate to wait at
		params.Warn("slinit-runner not found: the service enters its cgroup only after it has started")
	}

	// A cgroup the child is about to enter may still hand controllers
	// down from an earlier use; the kernel would refuse the entry.
	if params.CgroupPath != "" {
		err := releaseControllers(params.SpawnCgroupPath(), params.Warn)
		if err == nil && moveAfterFork(params) {
			err = releaseControllers(params.CgroupPath, params.Warn)
		}
		if err != nil {
			return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: err}
		}
	}

	entersItself := outside && wrapped && runnerEnters(params)
	if entersItself {
		// The kernel asks whether the opener may move a process, not the
		// writer, who is the service's user by then.
		f, err := os.OpenFile(filepath.Join(params.SpawnCgroupPath(), "cgroup.procs"), os.O_WRONLY, 0)
		if err != nil {
			return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: err}
		}
		undo = append(undo, func() { f.Close() })
		openedForClose = append(openedForClose, f)
		if cmd.Env == nil {
			cmd.Env = baseEnv
		}
		cmd.Env = append(cmd.Env[:len(cmd.Env):len(cmd.Env)], fmt.Sprintf("%s=%d", CgroupProcsEnv, 3+len(cmd.ExtraFiles)))
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}

	// The PSI watches, now that the cgroup and its pressure files exist.
	if env := pressureEnv(params, params.Env); len(env) > 0 {
		if cmd.Env == nil {
			cmd.Env = make([]string, len(baseEnv), len(baseEnv)+len(env))
			copy(cmd.Env, baseEnv)
		}
		cmd.Env = append(cmd.Env, env...)
	}

	if cgroupFD != nil || outside {
		if err := refuseFrozenCgroup(params.SpawnCgroupPath()); err != nil {
			return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: err}
		}
	}

	// Per-service umask: apply just before fork so the child inherits it,
	// then restore immediately. Safe because every StartProcess call runs
	// serialized under ServiceSet.queueMu — no other goroutine forks or
	// changes the process umask concurrently. Done this late so slinit's
	// own file/dir creation above keeps the daemon's normal umask.
	prevUmask := -1
	if params.Umask != nil {
		prevUmask = syscall.Umask(int(*params.Umask))
	}

	// Ask clone for a pidfd: the wait below parks in the netpoller on
	// it instead of holding an OS thread per child (see pidfdwait.go).
	pidfd := -1
	cmd.SysProcAttr.PidFD = &pidfd

	// Start the process
	if beforeFork != nil {
		beforeFork()
	}
	err = cmd.Start()
	if prevUmask >= 0 {
		syscall.Umask(prevUmask)
	}
	if err != nil {
		if cgroupFD != nil && errors.Is(err, syscall.EBUSY) {
			if why := innerProcessError(cgroupFD.Name(), err); why != nil {
				return 0, nil, &ExecError{Stage: StageEnterCgroup, Err: why}
			}
		}
		if params.PrivateUsers != "" {
			err = explainPrivateUsersError(err)
		}
		return 0, nil, &ExecError{Stage: StageDoExec, Err: err}
	}
	started = true

	// Close our copy of PTY slave and console fd after fork
	if ptySlaveFd != nil {
		ptySlaveFd.Close()
	}
	if consoleFd != nil {
		consoleFd.Close()
	}

	// Close /dev/null filler fds after fork
	for _, f := range extraFdNullFiles {
		f.Close()
	}
	// Close our copies of OpenFile= fds — the child inherited them
	// via ExtraFiles, so the kernel keeps them alive on that side.
	for _, f := range openedForClose {
		f.Close()
	}

	pid := cmd.Process.Pid

	// Apply post-fork process attributes.
	// Register with the exit router before anything else is done with the
	// pid. The child is already running by now, and a short-lived one —
	// /bin/false as a scripted service's command — can exit and be reaped
	// by PID 1's Wait4(-1) while this function is still setting it up.
	// The router holds a status reaped before registration, so arriving
	// late is no longer fatal; registering first keeps that path rare
	// rather than routine, because applyPostForkAttrs below writes cgroup
	// files and is not instant.
	routedCh := DefaultExitRouter.Register(pid)
	watch := newExitWatch(cmd.Process, pidfd)

	// These are best-effort: failures are logged but don't prevent startup.
	// A cgroup PrepareCgroupForFD could not prepare is among them: it is
	// tried again there.
	var missed []string
	for _, err := range applyPostForkAttrs(pid, params, cgroupFD != nil || outside) {
		// A child that is already gone has nothing to be set on.
		if !errors.Is(err, syscall.ESRCH) {
			missed = append(missed, err.Error())
		}
	}
	if outside && !entersItself {
		// Out of its cgroup it would run without the limits and filters,
		// and no stop would find what it leaves behind: it is killed
		// while it still waits at the gate.
		sp := params.SpawnCgroupPath()
		if err := applyCgroup(pid, sp); err != nil {
			msg := fmt.Sprintf("killed before its first instruction: it could not be moved into cgroup %s: %v", sp, err)
			if params.Warn != nil {
				params.Warn(msg)
			} else {
				fmt.Fprintf(os.Stderr, "slinit: %s: pid %d: %s\n", params.ServiceName, pid, msg)
			}
			if watch != nil {
				watch.kill() // cmd.Process is released
			} else {
				_ = cmd.Process.Kill()
			}
		}
	} else if cgroupFD != nil && moveAfterFork(params) {
		sp := params.SpawnCgroupPath()
		if err := applyCgroup(pid, sp); err != nil && !errors.Is(err, syscall.ESRCH) {
			missed = append(missed, fmt.Sprintf("cgroup(%s): %v", sp, err))
		}
	}
	if len(missed) > 0 {
		notApplied(&params, "started without what could not be set: "+strings.Join(missed, "; "))
	}
	// Open the start gate: the runner may go on to exec the service.
	if gateW != nil {
		gateW.Close()
		gateW = nil
	}

	var execDone <-chan error // nil: the command runs
	if status != nil {
		execDone = status.watch(params.Running)
	} else if params.Running != nil {
		params.Running <- true
	}

	exitCh := make(chan ChildExit, 1)

	// Goroutine that waits for the process to finish
	crashguard.Go("process.StartProcess", func() {
		defer close(exitCh)
		defer DefaultExitRouter.unregisterIf(pid, routedCh)
		// Release lock file when process exits
		if lockFD != nil {
			defer lockFD.Close()
		}

		// `known` is the whole point. cmd.Wait() has three outcomes, not
		// two: a clean exit (status 0, real), an ExitError (status from
		// it, real), or a failure with no status at all — ECHILD, which
		// is what it returns when PID 1's Wait4(-1) reaped the child
		// first. That third case used to be flattened into a zero
		// WaitStatus and raced against the router as though it were a
		// genuine "exited cleanly with 0", and whenever it won, the real
		// exit code was lost. /bin/false as a scripted service's command
		// then looked successful, the service went STARTED, and a failing
		// dependency stopped blocking its dependents — reproduced at
		// about 6 losses in 3000 starts.
		type waitResult struct {
			status syscall.WaitStatus
			known  bool
		}
		wait := func() waitResult {
			if watch != nil {
				status, known := watch.wait()
				// The process was released, so cmd.Wait has no status to
				// give and its error says only that. It returns once the
				// copying to the child's stdin is done, which something
				// the child left behind may hold up.
				if copiesStdio(cmd) {
					crashguard.Go("process.StartProcess", func() { _ = cmd.Wait() })
				} else {
					_ = cmd.Wait()
				}
				return waitResult{status: status, known: known}
			}
			err := cmd.Wait()
			if err == nil {
				return waitResult{known: true}
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return waitResult{status: exitErr.Sys().(syscall.WaitStatus), known: true}
			}
			if cmd.ProcessState != nil {
				// Reaped by cmd.Wait() itself, which reported a
				// context or WaitDelay error in place of the
				// status; the router will never see this pid.
				return waitResult{status: cmd.ProcessState.Sys().(syscall.WaitStatus), known: true}
			}
			// No status to report. Say so rather than inventing one.
			// A failed Wait keeps the Process's pidfd: let it go, or
			// it stays open until a GC runs the Process's cleanup.
			cmd.Process.Release()
			return waitResult{known: false}
		}

		// With a pidfd the wait ends as soon as the child has, whoever
		// reaps it, so it needs no race with the router: the router's
		// status is waited for below when there is one. cmd.Wait() does,
		// in a goroutine of its own, which every running service would
		// have for good. Buffered, so that its send never blocks if the
		// router wins.
		waitDone := make(chan waitResult, 1)
		if watch != nil {
			waitDone <- wait()
		} else {
			crashguard.Go("process.StartProcess", func() { waitDone <- wait() })
		}

		var status syscall.WaitStatus
		select {
		case status = <-routedCh:
			// Orphan reaper got there first. Drain the cmd.Wait() goroutine
			// in the background so it doesn't leak — Wait4 will eventually
			// return ECHILD now that the child is reaped.
			crashguard.Go("process.StartProcess", func() { <-waitDone })
		case res := <-waitDone:
			if res.known {
				// cmd.Wait() won the race and has the real status.
				status = res.status
				break
			}
			// cmd.Wait() lost the child and has nothing to say. The real
			// status went to the reaper, which routes it here — either
			// already waiting in the router's pending table, or arriving
			// within microseconds. Wait for it rather than reporting a
			// zero we would be making up.
			select {
			case status = <-routedCh:
			case <-time.After(waitStatusGrace):
				// Should be unreachable: the router holds a status reaped
				// before registration, so the only way here is a reaper
				// that never routes. Loud, because a wrong exit code is
				// worse than a late one and this would be the cause.
				fmt.Fprintf(os.Stderr,
					"slinit: pid %d: exit status lost — cmd.Wait() returned "+
						"no status and none was routed within %s; reporting 0\n",
					pid, waitStatusGrace)
			}
		}

		exit := ChildExit{PID: pid, Status: status}
		if execDone != nil {
			if err := <-execDone; err != nil {
				exit.ExecErr = &ExecError{Stage: StageDoExec, Err: err}
			}
		}
		exitCh <- exit
	})

	return pid, exitCh, nil
}

// copiesStdio reports whether cmd.Wait has data to copy to or from the
// process, and so may take longer than the process does.
func copiesStdio(cmd *exec.Cmd) bool {
	for _, f := range []any{cmd.Stdin, cmd.Stdout, cmd.Stderr} {
		if _, file := f.(*os.File); f != nil && !file {
			return true
		}
	}
	return false
}

// SignalProcess sends a signal to a process.
// If signalGroupOnly is false, signals the process group (negative PID).
// SignalDaemonGroup signals an adopted daemon and the rest of its process
// group — its worker children, typically.
//
// Unlike SignalProcess it does not assume the group id equals the pid:
// a daemon read from a pid file was forked by something else and need not
// lead its own group. dinit resolves it the same way (baseproc-service.cc
// kill_pg), including the fallback for a process in another session that
// getpgid refuses to report on.
//
// Signalling only the main pid, which is what slinit used to do here,
// leaves workers running. For nginx that meant an orphan holding port 80
// across a soft reboot, and every later start failing to bind.
func SignalDaemonGroup(pid int, sig syscall.Signal, processOnly bool) error {
	if pid <= 0 {
		return nil
	}
	// PID 1 is never a service's daemon, and a signal to it is a
	// shutdown request when it is us; getpgid(1) is 1, so the group
	// branch below would even have sent kill(-1), every process.
	if pid == 1 {
		return fmt.Errorf("refusing to signal PID 1")
	}
	if processOnly {
		return syscall.Kill(pid, sig)
	}
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		// Not queryable means a different session, which means the
		// process leads its own group.
		pgid = pid
	}
	// Never signal our own group. A pid file naming anything inside it
	// would otherwise turn a service stop into a signal to PID 1 and
	// every service it started — a pid file is operator-supplied input,
	// so this is a boundary worth checking.
	if own, ownErr := syscall.Getpgid(0); ownErr == nil && pgid == own {
		return syscall.Kill(pid, sig)
	}
	// Nor a group id that kill(2) reads as something else: a kernel
	// thread reports pgid 0, and kill(0) is our own group, while
	// kill(-1) is every process.
	if pgid <= 1 {
		return syscall.Kill(pid, sig)
	}
	return syscall.Kill(-pgid, sig)
}

// isGroup reports whether kill(-pgid) reaches one process group: 0 is the
// caller's own, and kill(-1) is every process there is.
func isGroup(pgid int) bool { return pgid > 1 }

func SignalProcess(pid int, sig syscall.Signal, processOnly bool) error {
	if pid <= 0 {
		return nil
	}
	if processOnly {
		return syscall.Kill(pid, sig)
	}
	if !isGroup(pid) {
		return nil
	}
	return syscall.Kill(-pid, sig)
}

// KillProcessGroup sends SIGKILL to all remaining processes in a process
// group and reaps their zombie entries. The group leader should already have
// been reaped by cmd.Wait(). Because each service uses Setpgid, the pgid
// equals the leader's PID. Using wait4(-pgid) is safe: it only reaps
// children in this specific group, never other managed service processes.
func KillProcessGroup(pgid int) {
	if !isGroup(pgid) {
		return
	}
	// Kill remaining group members (ESRCH if group is already empty)
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	// Reap zombies from this specific group
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-pgid, &status, syscall.WNOHANG, nil)
		if pid <= 0 || err != nil {
			break
		}
	}
}

// ensureServiceDirs creates each directory (parents included), sets its
// mode explicitly (MkdirAll is umask-masked), and chowns it to the
// run-as user when one is configured. Missing parents are created; an
// existing directory is left in place but its mode/owner are corrected.
//
// For a dynamic-user service (pool, the dynamic UID range, not nil) a
// directory the service owns whose owner differs from uid is re-owned with everything in it
// (reownTree), unless the service's own stop closed it for this same
// UID (LockDynamicServiceDir). A failure fails the start: a dynamic
// service must not run on a tree another UID owns.
//
// Its configuration directory is not the service's: see
// ensureDynamicConfigDir.
//
// A start that is not dynamic-user and knows the pool's range
// (serviceDirSetup.leftPool) takes over a directory a dynamic-user
// service left, with what is in it: see reownStaticServiceDir.
func ensureServiceDirs(dirs []ServiceDir, uid, gid uint32, pool *UIDRange) error {
	return ensureServiceDirsWarn(dirs, uid, gid, pool, nil)
}

// ensureServiceDirsWarn is ensureServiceDirs with somewhere to say what
// it had to put right (warn may be nil).
func ensureServiceDirsWarn(dirs []ServiceDir, uid, gid uint32, pool *UIDRange, warn func(string)) error {
	return ensureServiceDirsWith(dirs, serviceDirSetup{uid: uid, gid: gid, pool: pool, warn: warn})
}

// serviceDirSetup is what a start brings to its directories besides
// their list.
type serviceDirSetup struct {
	uid, gid uint32
	// pool is the dynamic-user range when uid came from it, else nil.
	pool *UIDRange
	// uidBusy: processes may still run under uid
	// (ExecParams.DynamicUIDBusy).
	uidBusy bool
	// leftPool is that range on a start that is not dynamic-user, when
	// the caller knows it: a directory a dynamic-user service left is
	// then taken over with what is in it (reownStaticServiceDir).
	leftPool *UIDRange
	// others are the directories other running services name: a re-own
	// leaves them, and what is in them, alone. Read through othersSet,
	// which asks othersOf for them the first time a directory is about
	// to be walked or shows that it may be another's: most starts walk
	// nothing, and the list costs a look at every loaded service.
	others   map[DirID]struct{}
	othersOf func() (others, held []DirID)
	// heldIDs are those among them of stopped services whose UID the
	// pool keeps (ExecParams.OtherServiceDirs), there once othersSet
	// was called.
	heldIDs []DirID
	// control: the start of a stop-command or another auxiliary
	// command of a service that is running.
	control bool
	// opened, when set, is told what each directory is.
	opened func(path string, id DirID)
	// leftToOther, when set, is told each directory a start without
	// dynamic-user left to the service that holds it
	// (ExecParams.ServiceDirLeftToOther).
	leftToOther func(path string)
	// given, when set, is told each directory a dynamic-user start
	// gives its UID, before anything of the directory changes; refused
	// the one the start is refused for (ExecParams.ServiceDirGiven,
	// ServiceDirRefused).
	given   func(d ServiceDir)
	refused func(path string)
	warn    func(string)
	// info, when set, is told what a walk left alone.
	info func(string)
}

// othersSet is the set of the other running services' directories.
func (s *serviceDirSetup) othersSet() map[DirID]struct{} {
	if s.othersOf != nil {
		ids, held := s.othersOf()
		s.othersOf = nil
		s.heldIDs = held
		if len(ids) > 0 && s.others == nil {
			s.others = make(map[DirID]struct{}, len(ids))
		}
		for _, id := range ids {
			s.others[id] = struct{}{}
		}
	}
	return s.others
}

// tell reports what the walk of the directory at path left alone.
func (s *serviceDirSetup) tell(path string, n *walkNotes) {
	if n.rootLeft > 0 && s.warn != nil {
		s.warn(fmt.Sprintf("%d entries owned by root left in place in %s: a re-own for a dynamic user never takes root's files, "+
			"and the service cannot change them", n.rootLeft, path))
	}
	if n.linked+n.linkedMore > 0 && s.warn != nil {
		s.warn(linkedLeft(n, path))
	}
	if s.info == nil {
		return
	}
	for _, c := range n.closed {
		s.info(fmt.Sprintf("service directory %s: %s inside it is closed (a stopped dynamic-user service's, "+
			"or one whose re-own did not end) and was not entered: the start of the service that names it takes it over",
			path, strconv.Quote(c)))
	}
	if n.closedMore > 0 {
		s.info(fmt.Sprintf("service directory %s: %d more closed directories inside it were not entered", path, n.closedMore))
	}
	if n.mounts > 0 {
		s.info(fmt.Sprintf("service directory %s: %d mount points inside it were not crossed: what is mounted there keeps its owners",
			path, n.mounts))
	}
	if n.others > 0 {
		s.info(fmt.Sprintf("service directory %s: %d directories of other running services inside it were left as they are",
			path, n.others))
	}
}

// EnsureServiceDirs prepares the directories of params for a start
// (ensureServiceDirs); StartProcess calls it before the child exists.
func EnsureServiceDirs(params ExecParams) error {
	if len(params.ServiceDirs) == 0 {
		return nil
	}
	ids := userNSIDs{uid: params.RunAsUID, gid: params.RunAsGID}
	if !params.DynamicUser { // whose directories are told by the pool's UIDs
		var err error
		if ids, err = params.userNSIDs(); err != nil {
			return err
		}
	}
	s := serviceDirSetup{uid: ids.uid, gid: ids.gid, opened: params.ServiceDirOpened, warn: params.Warn, info: params.Info,
		othersOf: params.OtherServiceDirs, uidBusy: params.DynamicUIDBusy, control: params.ControlProcess,
		given: params.ServiceDirGiven, refused: params.ServiceDirRefused, leftToOther: params.ServiceDirLeftToOther}
	if r := (UIDRange{Min: params.DynamicUIDMin, Max: params.DynamicUIDMax}); params.DynamicUser {
		s.pool = &r
	} else if r.Max != 0 {
		s.leftPool = &r
	}
	return ensureServiceDirsWith(params.ServiceDirs, s)
}

func ensureServiceDirsWith(dirs []ServiceDir, s serviceDirSetup) error {
	uid, gid, pool, warn := s.uid, s.gid, s.pool, s.warn
	for _, d := range dirs {
		fd, created, err := openServiceDirNew(d.Path, serviceDirStrictFrom(d), d.Mode)
		if err != nil {
			return fmt.Errorf("service directory %s: %w", d.Path, err)
		}
		var found unix.Stat_t
		statErr := unix.Fstat(fd, &found)
		if s.opened != nil && statErr == nil {
			s.opened(d.Path, dirIDOf(&found))
		}
		if pool != nil && !dynamicOwnsKind(d.Kind) {
			err := ensureDynamicConfigDir(fd, d, created, *pool, warn)
			unix.Close(fd)
			if err != nil {
				return fmt.Errorf("service directory %s: %w", d.Path, err)
			}
			continue
		}
		// Mode and owner go through the descriptor, never the path.
		// An Lstat-then-Chmod by path was what this used to do, and a
		// service user who owns the parent of the leaf could swap the
		// leaf for a symlink between the two calls (renameat2
		// RENAME_EXCHANGE in a loop won within a few dozen starts),
		// handing root's chmod/chown any file on the system.
		// Before the chmod below, which would erase the 0700 of a
		// directory closed at stop.
		if pool != nil && dynamicOwnsKind(d.Kind) && (uid != 0 || gid != 0) {
			var st unix.Stat_t
			err := unix.Fstat(fd, &st)
			// The owner decides, not the group: the service may
			// chgrp its directory, and that alone must not force a
			// walk at every start.
			walk := err == nil && st.Uid != uid && !lockedForGID(&st, gid)
			// One this start made is nobody else's and has nothing
			// in it: it is given its owner like any other, without
			// asking who else holds what. Made, and still as root's
			// mkdir left it: a directory moved into its place since
			// is neither root:root nor without the mark of a closed
			// one.
			fresh := created && err == nil && st.Uid == 0 && st.Gid == 0 && st.Mode&unix.S_ISVTX == 0
			if walk && !fresh {
				// Another service's directory as well, one that is
				// not stopped (or stopped with its UID kept for this
				// directory): the tree is that service's, and a walk
				// here took it away under it, files and all, at each
				// start of either. Two UIDs cannot both own it, so
				// the start is refused. The two cannot hold the same
				// UID (the pool gives one to one service), and a
				// directory that is this UID's already never gets
				// here.
				if _, shared := s.othersSet()[dirIDOf(&st)]; shared {
					unix.Close(fd)
					if s.control {
						// An auxiliary command of a running service
						// must still run: the directory is left as
						// it is, to whoever has it.
						if warn != nil {
							warn(fmt.Sprintf("%s directory %s is owned by UID %d and is another running service's as well: "+
								"left as it is for this command", d.Kind, d.Path, st.Uid))
						}
						continue
					}
					// Refused before anything of the directory is this
					// start's: the caller hears of it, and its stop
					// leaves the directory exactly as it is.
					if s.refused != nil {
						s.refused(d.Path)
					}
					return fmt.Errorf("service directory %s: it is owned by UID %d and is also a directory of another service "+
						"that is running, or that keeps its UID reserved for it: two services under different UIDs cannot both own it; "+
						"give each dynamic-user service a directory of its own, or stop the other one first", d.Path, st.Uid)
				}
			}
			// From here the directory is the UID's: whatever comes of
			// this start, the UID must not go back to the pool before
			// the directory is closed. A walk says so itself, once it
			// has made its first change: one that can change nothing
			// (a read-only file system) leaves no UID kept.
			given := func() {
				if s.given != nil {
					s.given(d)
				}
			}
			if !walk {
				given()
			}
			if walk {
				var notes walkNotes
				var others map[DirID]struct{}
				if !fresh {
					others = s.othersSet()
				}
				err = reownServiceDir(fd, d.Path, &st, uid, gid, *pool, others, &notes, given, s.uidBusy)
				s.tell(d.Path, &notes)
			}
			if err != nil {
				unix.Close(fd)
				return fmt.Errorf("service directory %s: re-own for dynamic user %d: %w", d.Path, uid, err)
			}
		}
		// A start that is not dynamic-user, of a directory a
		// dynamic-user service left: owned by a pool UID, or closed at
		// that service's stop. Chmod and chown of the directory alone,
		// below, opened it again with everything in it still the pool
		// UID's, which the pool gives to the next dynamic-user service.
		// Not one a pool UID owns while another service holds this very
		// directory (OtherServiceDirs), nor a closed one whose UID the
		// pool still keeps (held, there): the files are that
		// service's. A directory that shows no such sign is not looked
		// into.
		taken := false
		if pool == nil && s.leftPool != nil && !created && os.Geteuid() == 0 {
			if statErr != nil {
				unix.Close(fd)
				return fmt.Errorf("service directory %s: %w", d.Path, statErr)
			}
			left := leftByDynamic(&found, uid, gid, *s.leftPool)
			if left {
				id := dirIDOf(&found)
				_, shared := s.othersSet()[id]
				// A closed one is nobody's, whoever names it, unless
				// the pool still keeps the UID it was closed for: the
				// processes its service left may still run under it.
				if shared && found.Uid == 0 {
					shared = false
					for _, h := range s.heldIDs {
						if h == id {
							shared = true
							break
						}
					}
				}
				if shared {
					left = false
					if s.leftToOther != nil {
						s.leftToOther(d.Path)
					}
				}
			}
			if left {
				var notes walkNotes
				err := reownStaticServiceDir(fd, d.Path, uid, gid, *s.leftPool, s.othersSet(), &notes)
				s.tell(d.Path, &notes)
				if err != nil {
					unix.Close(fd)
					return fmt.Errorf("service directory %s: taking over what a dynamic-user service left: %w", d.Path, err)
				}
				taken = true
				if warn != nil {
					except := ""
					if n := len(notes.closed) + notes.closedMore + notes.others; n > 0 {
						except = fmt.Sprintf(", except in the %d directories inside it that were not entered", n)
					}
					warn(fmt.Sprintf("%s directory %s was left by a dynamic-user service: "+
						"every entry in it that a UID of the dynamic-user pool owned is now %d:%d's%s", d.Kind, d.Path, uid, gid, except))
				}
			}
		}
		err = unix.Fchmod(fd, d.mode())
		if err != nil {
			unix.Close(fd)
			return fmt.Errorf("service directory %s: chmod: %w", d.Path, err)
		}
		// A root service's directory keeps the owner it has, except
		// one just taken over: that owner was root with a pool GID.
		if uid != 0 || gid != 0 || taken {
			if err := unix.Fchown(fd, int(uid), int(gid)); err != nil {
				unix.Close(fd)
				return fmt.Errorf("service directory %s: chown: %w", d.Path, err)
			}
		}
		unix.Close(fd)
	}
	return nil
}

// openServiceDir creates path one component at a time and returns a
// descriptor for the leaf directory, never following a symlink that
// someone other than root (or us) could have placed.
//
// os.MkdirAll short-circuits on an existing path via os.Stat, which
// follows a symlink, and these names may have several components —
// parseServiceDirNames rejects absolute paths and '.'/'..' but permits
// "myapp/data" — so once a start has chowned "myapp" to the service
// user, that user owns the parent of the leaf and can leave (or race
// in) a symlink there. Refused rather than skipped: the admin asked for
// a directory with a mode and an owner, and quietly not applying them
// would leave the service running against permissions nobody chose.
//
// A symlink in an intermediate component of the base (/var/lib and the
// others) is still followed when its directory can only be written by
// root or by us (a /var/log that points at another disk is legitimate);
// below the base (components from strictFrom on), and anywhere else, it
// is refused: a directory only root can write there may be a root
// service's own, and a link it left in /var/lib/foo had PID 1 create,
// chmod and chown directories at its target.
func openServiceDir(path string, strictFrom int, mode os.FileMode) (int, error) {
	fd, _, err := openServiceDirNew(path, strictFrom, mode)
	return fd, err
}

// openServiceDirNew is openServiceDir, and reports whether it created
// the leaf directory itself.
func openServiceDirNew(path string, strictFrom int, mode os.FileMode) (int, bool, error) {
	created := false
	start := "."
	if filepath.IsAbs(path) {
		start = "/"
	}
	fd, err := unix.Open(start, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, false, err
	}
	comps := strings.Split(strings.Trim(filepath.Clean(path), "/"), "/")
	for i, c := range comps {
		if c == "" || c == "." {
			continue
		}
		last := i == len(comps)-1
		nfd, err := unix.Openat(fd, c, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT {
			// Only the leaf gets the configured mode (and, in the
			// caller, the owner). A missing parent is 0755 as in
			// systemd: given the leaf's 0700 it was root's and
			// closed, and a run-as service could not reach
			// "myapp/data".
			perm := uint32(0o755)
			if last {
				perm = uint32(mode.Perm())
			}
			err = unix.Mkdirat(fd, c, perm)
			if err == nil && last {
				created = true
			}
			if err == nil || err == unix.EEXIST {
				nfd, err = unix.Openat(fd, c, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			}
		}
		if err != nil {
			var st unix.Stat_t
			if unix.Fstatat(fd, c, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
				follow := !last && i < strictFrom && onlyTrustedCanWrite(fd)
				if i >= strictFrom {
					follow = dirtrust.FollowBelowBase(fd, c, i, strictFrom, last)
				}
				if !follow {
					unix.Close(fd)
					return -1, false, fmt.Errorf("%s is a symbolic link; "+
						"refusing to chmod/chown its target",
						filepath.Join(append([]string{start}, comps[:i+1]...)...))
				}
				nfd, err = unix.Openat(fd, c, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			}
		}
		unix.Close(fd)
		if err != nil {
			return -1, false, err
		}
		fd = nfd
	}
	return fd, created, nil
}

// onlyTrustedCanWrite reports whether the directory open at dirfd can
// have entries created or replaced only by root or by this process's
// own user — i.e. whether a symlink found in it was put there by one
// of them.
func onlyTrustedCanWrite(dirfd int) bool { return dirtrust.OnlyTrustedCanWrite(dirfd) }

// loadAppArmorProfile parses and replaces an AppArmor profile by
// running `apparmor_parser -r <path>`. The binary normally lives in
// /sbin; fall back there if it is not on PATH (apparmor_parser is
// frequently outside a minimal service PATH).
func loadAppArmorProfile(path string) error {
	bin, err := exec.LookPath("apparmor_parser")
	if err != nil {
		bin = "/sbin/apparmor_parser"
		if _, statErr := os.Stat(bin); statErr != nil {
			return fmt.Errorf("apparmor_parser not found: %w", err)
		}
	}
	out, runErr := CombinedOutputAdhoc(exec.Command(bin, "-r", path))
	if runErr != nil {
		return fmt.Errorf("apparmor_parser -r %s: %w: %s",
			path, runErr, strings.TrimSpace(string(out)))
	}
	return nil
}

// needsRunnerWrap reports whether the command needs to be prefixed with
// slinit-runner because mlockall(2) and/or set_mempolicy(2) — both
// per-calling-process syscalls — were requested.
// runnerSecurityFeatures lists the confinement a service asked for that
// only slinit-runner can apply, so a caller that cannot find the runner can
// say what is missing instead of starting the service without it.
//
// The split is between confinement and everything else. A service that
// asked for a seccomp filter, an LSM label, a capability bound or a sandbox
// and does not get it is running unconfined while its configuration says
// otherwise — that is a hole, and it fails closed. mlockall, NUMA policy,
// THP, coredump filters and debug=yes are not confinement: losing one costs
// performance or convenience, and refusing to boot over it would be the
// larger harm.
func runnerSecurityFeatures(p ExecParams) []string {
	var missing []string
	if seccompActive(p) {
		missing = append(missing, "seccomp filter")
	}
	if hardeningActive(p) {
		missing = append(missing, "hardening (protect-*/restrict-*)")
	}
	if sandboxActive(p) {
		missing = append(missing, "sandbox (private-tmp/protect-system/...)")
	}
	if p.Cloneflags&syscall.CLONE_NEWNS != 0 {
		missing = append(missing, "mount namespace kept from the host (namespace-mount)")
	}
	if p.AppArmorProfile != "" {
		missing = append(missing, "AppArmor profile")
	}
	if p.SELinuxContext != "" {
		missing = append(missing, "SELinux context")
	}
	if p.SMACKProcessLabel != "" {
		missing = append(missing, "SMACK label")
	}
	if len(p.BoundingCaps) > 0 || p.BoundingCapsNone {
		missing = append(missing, "capability bounding set")
	}
	if p.NoNewPrivs {
		missing = append(missing, "no-new-privs")
	}
	if p.Securebits != 0 {
		missing = append(missing, "securebits")
	}
	if p.PrivatePIDs {
		missing = append(missing, "private /proc (private-pids)")
	}
	return missing
}

// StartGateEnv names the environment variable that tells slinit-runner
// which fd to read to EOF before it does anything else.
const StartGateEnv = "SLINIT_RUNNER_START_GATE_FD"

// hasPostForkAttrs reports whether applyPostForkAttrs has a process
// attribute to set on the child, from outside and after the fork.
func hasPostForkAttrs(p ExecParams) bool {
	return p.Nice != nil || p.OOMScoreAdj != nil || len(p.Rlimits) > 0 || len(p.raiseRlimits) > 0 ||
		p.IOPrioClass > 0 || len(p.CPUAffinity) > 0 || p.SchedPolicy != 0 ||
		moveAfterFork(p) || bornOutside(p) || p.noCloneInto
}

// beforeFork, when a test sets it, runs right before the fork.
var beforeFork func()

// moveAfterFork reports whether the child is born in the service's cgroup
// and moved into its subgroup (SpawnCgroupPath) after the fork, before
// the start gate opens: with a cgroup namespace, whose root is the cgroup
// the child is born in.
func moveAfterFork(p ExecParams) bool {
	return p.Cloneflags&syscall.CLONE_NEWCGROUP != 0 && p.CgroupPath != "" &&
		p.SpawnCgroupPath() != p.CgroupPath
}

// inetdArgs is the slinit-inetd command line that goes before the
// service's command under socket-accept. The connection caps are passed
// only when set, so the helper's own defaults (64 concurrent, no
// per-source cap — systemd's MaxConnections= and
// MaxConnectionsPerSource= defaults) apply otherwise.
func inetdArgs(p ExecParams) []string {
	args := []string{p.InetdPath}
	if p.SocketMaxConnections > 0 {
		args = append(args, "--max-concurrent="+strconv.Itoa(p.SocketMaxConnections))
	}
	if p.SocketMaxPerSource > 0 {
		args = append(args, "--max-per-source="+strconv.Itoa(p.SocketMaxPerSource))
	}
	if p.SocketAcceptFDs != "" && p.SocketAcceptFDs != "stdio" {
		args = append(args, "--fds="+p.SocketAcceptFDs)
	}
	for _, rl := range p.inetdRlimits {
		args = append(args, fmt.Sprintf("--rlimit=%d:%d:%d", rl.Resource, rl.Soft, rl.Hard))
	}
	return append(args, "--")
}

// splitRunnerRlimits separates the limits a Go program cannot run under
// (runnerRlimit) from those slinit sets from outside.
func splitRunnerRlimits(limits []Rlimit) (runner, outside []Rlimit) {
	for _, rl := range limits {
		if runnerRlimit(rl.Resource) {
			runner = append(runner, rl)
		} else {
			outside = append(outside, rl)
		}
	}
	return runner, outside
}

// filterDenies reports whether the service's system-call-filter refuses
// the system call. A filter that does not build is slinit-runner's to
// report.
func filterDenies(p ExecParams, name string) bool {
	if len(p.SeccompFilter) == 0 {
		return false
	}
	def, err := seccomp.ParseAction(p.SeccompErrorAction)
	if err != nil {
		return false
	}
	f, err := seccomp.Build(p.SeccompFilter, seccomp.ModeAllow, p.SeccompArchitectures, def, nil)
	return err == nil && f.Denies(name)
}

// listenFDNames returns the value of LISTEN_FDNAMES for the descriptors
// passed from fd 3 on, in the order they are passed: the fd store's
// (stored), then the socket-listen sockets (nSockets of them, named by
// socketNames), then the open-file entries (openNames). One name per
// descriptor, so sd_listen_fds_with_names(3) pairs each fd with its own.
//
// socketNames holds either one name, which every socket takes (systemd's
// FileDescriptorName= names all the fds of its socket unit), or one per
// socket; the loader refuses any other count, and here a mismatch names
// the sockets "" rather than shifting a name onto the wrong fd.
//
// ok is false when nothing passed has a name source at all — sockets
// without socket-fdname and nothing else — which leaves LISTEN_FDNAMES
// unset, as it always was for such a service. Otherwise an unnamed
// socket is an empty field, which sd_listen_fds_with_names reports as
// "unknown".
func listenFDNames(stored []string, nSockets int, socketNames, openNames []string) (string, bool) {
	if len(stored) == 0 && len(openNames) == 0 && (nSockets == 0 || len(socketNames) == 0) {
		return "", false
	}
	names := make([]string, 0, len(stored)+nSockets+len(openNames))
	names = append(names, stored...)
	for i := 0; i < nSockets; i++ {
		switch len(socketNames) {
		case 1:
			names = append(names, socketNames[0])
		case nSockets:
			names = append(names, socketNames[i])
		default:
			names = append(names, "")
		}
	}
	names = append(names, openNames...)
	return strings.Join(names, ":"), true
}

// passesListenFDs reports whether the child gets LISTEN_FDS: sockets,
// stored fds or OpenFile= entries.
func passesListenFDs(p ExecParams) bool {
	if p.SocketFD != nil || len(p.OpenFiles) > 0 {
		return true
	}
	for _, e := range p.StoredFDs {
		if e.File != nil {
			return true
		}
	}
	return false
}

// ImpliesMountNS reports whether the clone flags ask for a network or IPC
// namespace of the service's own, which brings a mount namespace for the
// /sys and /dev/mqueue that show it, as systemd's PrivateNetwork= and
// PrivateIPC= do. hostMounts is an explicit namespace-mount = no.
func ImpliesMountNS(cloneflags uintptr, hostMounts bool) bool {
	return !hostMounts && cloneflags&(syscall.CLONE_NEWNET|syscall.CLONE_NEWIPC) != 0
}

// implyMountNS adds that mount namespace to a service that goes through
// the runner.
func (p *ExecParams) implyMountNS() {
	if p.Cloneflags&syscall.CLONE_NEWNS == 0 && ImpliesMountNS(p.Cloneflags, p.HostMounts) {
		p.Cloneflags |= syscall.CLONE_NEWNS
		p.mountNSImplied = true
	}
}

func needsRunnerWrap(p ExecParams) bool {
	return passesListenFDs(p) || p.MlockallFlags != 0 || p.NumaMempolicySet ||
		p.AppArmorProfile != "" || p.SELinuxContext != "" ||
		p.SMACKProcessLabel != "" ||
		p.DebugStop || p.MemoryTHP != "" || p.KeyringMode != "" ||
		sandboxActive(p) || seccompActive(p) || hardeningActive(p) ||
		len(p.BoundingCaps) > 0 || p.BoundingCapsNone || p.NoNewPrivs || p.Securebits != 0 ||
		bucketBActive(p) || (p.MountAPIVFS && p.Chroot != "") || p.PrivatePIDs ||
		p.Cloneflags&(syscall.CLONE_NEWNS|syscall.CLONE_NEWNET) != 0
}

// bucketBActive reports whether any legacy-safe niche needs the
// runner. Each of these requires runner-side work — a prctl, a
// procfs write, a personality() syscall, or a SIG_IGN install.
func bucketBActive(p ExecParams) bool {
	return p.CoredumpFilter != "" || p.TimerSlackNsec > 0 ||
		p.MemoryKSM || p.Personality != "" || p.IgnoreSIGPIPESet
}

// hardeningActive reports whether any Restrict*/Protect* knob is set.
// Each active knob expands at runner-side to a seccomp deny filter or
// a mount op; an unwrapped command would silently lose the protection.
func hardeningActive(p ExecParams) bool {
	return p.ProtectKernelTunables || p.ProtectKernelModules ||
		p.ProtectKernelLogs || p.ProtectClock ||
		p.ProtectControlGroups || p.ProtectHostname ||
		p.LockPersonality ||
		p.RestrictRealtime || p.RestrictNamespaces ||
		p.RestrictSUIDSGID || p.RestrictFileSystems ||
		p.RestrictAFEnabled || p.MemoryDenyWriteExecute
}

// seccompActive reports whether any seccomp field is set. seccomp must
// be installed in the calling task (the one that becomes the service),
// which is the runner, so any presence flips this on.
func seccompActive(p ExecParams) bool {
	return len(p.SeccompFilter) > 0 || len(p.SeccompLogFilter) > 0 ||
		p.SeccompErrorAction != "" || len(p.SeccompArchitectures) > 0 ||
		len(p.IOUringFilter) > 0
}

// sandboxActive reports whether any filesystem-sandbox field is set.
// The runner needs the wrap whenever ANY of them is requested because
// mount(2) and tmpfs setup happen inside the child's mount namespace
// before exec.
func sandboxActive(p ExecParams) bool {
	return p.PrivateTmp || p.PrivateDevices ||
		p.ProtectSystem != "" || len(p.ReadOnlyPaths) > 0 || len(p.ReadWritePaths) > 0 ||
		p.ProtectHome != "" || len(p.InaccessiblePaths) > 0 ||
		len(p.NoExecPaths) > 0 || len(p.ExecPaths) > 0 || p.NetworkNamespacePath != "" || p.IPCNamespacePath != "" ||
		p.ProtectProc != "" || p.ProcSubset != "" ||
		len(p.BindPaths) > 0 || len(p.BindReadOnlyPaths) > 0 ||
		len(p.TemporaryFileSystem) > 0
}

// serviceDirArg is a --service-dir value: the number of components of
// the path that lie below its base, a colon, and the path. Without a
// base (or one the path is not under) only the leaf counts as the
// service's.
func serviceDirArg(d ServiceDir) string {
	depth := 1
	if rel, err := filepath.Rel(d.Base, d.Path); d.Base != "" && err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		depth = len(strings.Split(rel, "/"))
	}
	return strconv.Itoa(depth) + ":" + d.Path
}

// hasRlimit reports whether limits sets resource.
func hasRlimit(limits []Rlimit, resource int) bool {
	for _, rl := range limits {
		if rl.Resource == resource {
			return true
		}
	}
	return false
}

// wrapWithRunner returns a new argv that invokes slinit-runner with
// the appropriate flags before the real command.
func wrapWithRunner(p ExecParams) []string {
	args := []string{p.RunnerPath}
	if p.MlockallFlags != 0 {
		args = append(args, "--mlockall="+strconv.Itoa(p.MlockallFlags))
		if hasRlimit(p.Rlimits, unix.RLIMIT_MEMLOCK) {
			args = append(args, "--keep-memlock")
		}
	}
	if p.NumaMempolicySet {
		args = append(args, "--mempolicy="+mempolicyName(p.NumaMempolicy))
		if len(p.NumaNodes) > 0 {
			args = append(args, "--numa-nodes="+formatNodeList(p.NumaNodes))
		}
	}
	if p.AppArmorProfile != "" {
		args = append(args, "--apparmor="+p.AppArmorProfile)
	}
	if p.SELinuxContext != "" {
		args = append(args, "--selinux-context="+p.SELinuxContext)
	}
	if p.SMACKProcessLabel != "" {
		args = append(args, "--smack-label="+p.SMACKProcessLabel)
	}
	if p.DebugStop {
		args = append(args, "--debug")
	}
	if p.KeyringMode != "" {
		args = append(args, "--keyring-mode="+p.KeyringMode)
	}
	if p.MemoryTHP != "" {
		args = append(args, "--memory-thp="+p.MemoryTHP)
	}
	// A mount namespace of its own: the runner makes / a slave there
	// before anything is mounted, so nothing mounted in it reaches the
	// host (systemd's PrivateMounts=). Only with CLONE_NEWNS: without
	// one the runner would remount the host's /.
	if p.Cloneflags&syscall.CLONE_NEWNS != 0 {
		args = append(args, "--private-mounts")
		if p.mountNSImplied {
			args = append(args, "--private-mounts-optional")
		}
		// The other services' credentials are hidden there, as under
		// systemd, unless the description names one of them: the runner
		// tells, which can look the paths up.
		own := "none"
		if p.credentialsDir != "" {
			own = p.credentialsDir
		}
		args = append(args, "--private-credentials="+own)
	}
	// In a user namespace made for the service the runner must not take
	// an owner the map leaves out for a container's host root: see
	// ownUserNS there.
	if p.Cloneflags&syscall.CLONE_NEWUSER != 0 || p.PrivateUsers != "" {
		args = append(args, "--user-namespace")
	}
	// A network namespace of its own has lo down; the runner brings it
	// up, as systemd's loopback_setup does for PrivateNetwork=.
	if p.Cloneflags&syscall.CLONE_NEWNET != 0 {
		args = append(args, "--loopback-up")
	}
	// The /sys and /dev/mqueue of the namespaces made for the service, in
	// its mount namespace. A joined one (below) brings its own.
	if p.Cloneflags&syscall.CLONE_NEWNS != 0 {
		if p.Cloneflags&syscall.CLONE_NEWNET != 0 && p.NetworkNamespacePath == "" {
			args = append(args, "--private-sys")
		}
		if p.Cloneflags&syscall.CLONE_NEWIPC != 0 && p.IPCNamespacePath == "" {
			args = append(args, "--private-mqueue")
		}
	}
	// Filesystem sandbox flags. These are applied inside the child's
	// fresh mount namespace (CLONE_NEWNS, auto-implied by the loader) by
	// slinit-runner before exec'ing the real service.
	if p.PrivateTmp {
		args = append(args, "--private-tmp")
	}
	if p.PrivateDevices {
		args = append(args, "--private-devices")
	}
	if p.ProtectSystem != "" {
		args = append(args, "--protect-system="+p.ProtectSystem)
	}
	for _, ro := range p.ReadOnlyPaths {
		args = append(args, "--read-only-path="+ro)
	}
	for _, rw := range p.ReadWritePaths {
		args = append(args, "--read-write-path="+rw)
	}
	// The service's own directories stay writable under protect-system,
	// as systemd keeps them: runtime, state, cache and logs, not
	// configuration. Without this a state-directory under
	// protect-system=strict was read-only, and a runtime-directory
	// worked only because all of /run was left writable. Not as
	// read-write-paths: the part below the base is the service's own,
	// where the runner must follow no symlink the service left there.
	if p.ProtectSystem != "" {
		for _, d := range p.ServiceDirs {
			if d.Kind != "configuration" {
				args = append(args, "--service-dir="+serviceDirArg(d))
			}
		}
	}
	if p.ProtectHome != "" {
		args = append(args, "--protect-home="+p.ProtectHome)
	}
	for _, ip := range p.InaccessiblePaths {
		args = append(args, "--inaccessible-path="+ip)
	}
	for _, np := range p.NoExecPaths {
		args = append(args, "--no-exec-path="+np)
	}
	for _, ep := range p.ExecPaths {
		args = append(args, "--exec-path="+ep)
	}
	if p.NetworkNamespacePath != "" {
		if p.Cloneflags&syscall.CLONE_NEWNS != 0 {
			args = append(args, "--network-namespace-path="+p.NetworkNamespacePath)
		} else {
			// No mount namespace of its own (a "+" command, which lifts
			// the sandbox): join the network namespace and mount nothing,
			// which would be the host's mounts. systemd joins it there
			// too, without the private /sys.
			args = append(args, "--network-namespace-join="+p.NetworkNamespacePath)
		}
	}
	if p.IPCNamespacePath != "" {
		if p.Cloneflags&syscall.CLONE_NEWNS != 0 {
			args = append(args, "--ipc-namespace-path="+p.IPCNamespacePath)
		} else {
			args = append(args, "--ipc-namespace-join="+p.IPCNamespacePath) // as the netns one
		}
	}
	if p.ProtectProc != "" {
		args = append(args, "--protect-proc="+p.ProtectProc)
	}
	if p.ProcSubset != "" {
		args = append(args, "--proc-subset="+p.ProcSubset)
	}
	for _, b := range p.BindPaths {
		args = append(args, "--bind-path="+b)
	}
	for _, b := range p.BindReadOnlyPaths {
		args = append(args, "--bind-ro-path="+b)
	}
	for _, t := range p.TemporaryFileSystem {
		args = append(args, "--tmpfs-path="+t)
	}
	for _, s := range p.SeccompFilter {
		args = append(args, "--syscall-filter="+s)
	}
	for _, a := range p.SeccompArchitectures {
		args = append(args, "--syscall-arch="+a)
	}
	if p.SeccompErrorAction != "" {
		args = append(args, "--syscall-action="+p.SeccompErrorAction)
	}
	for _, s := range p.SeccompLogFilter {
		args = append(args, "--syscall-log="+s)
	}
	for _, s := range p.IOUringFilter {
		args = append(args, "--io-uring-filter="+s)
	}
	if p.ProtectKernelTunables {
		args = append(args, "--protect-kernel-tunables")
	}
	if p.ProtectKernelModules {
		args = append(args, "--protect-kernel-modules")
	}
	if p.ProtectKernelLogs {
		args = append(args, "--protect-kernel-logs")
	}
	if p.ProtectClock {
		args = append(args, "--protect-clock")
	}
	if p.ProtectControlGroups {
		args = append(args, "--protect-control-groups")
		for _, f := range pressureWritable(p) {
			args = append(args, "--pressure-path="+f)
		}
	}
	if p.ProtectHostname {
		args = append(args, "--protect-hostname")
	}
	if p.LockPersonality {
		args = append(args, "--lock-personality")
	}
	if p.RestrictRealtime {
		args = append(args, "--restrict-realtime")
	}
	if p.RestrictNamespaces {
		args = append(args, "--restrict-namespaces")
		// No mask is "none allowed" to the runner.
		if p.RestrictNamespacesAllow != 0 {
			args = append(args, "--restrict-namespaces-allow="+strconv.FormatUint(uint64(p.RestrictNamespacesAllow), 10))
		}
	}
	if p.RestrictSUIDSGID {
		args = append(args, "--restrict-suidsgid")
	}
	if p.RestrictFileSystems {
		args = append(args, "--restrict-file-systems")
	}
	if p.RestrictAFEnabled {
		args = append(args, "--restrict-address-families-enable")
		for _, af := range p.RestrictAddressFamilies {
			args = append(args, "--restrict-address-family="+af)
		}
	}
	if p.MemoryDenyWriteExecute {
		args = append(args, "--memory-deny-write-execute")
	}
	// Bucket B — legacy-safe niches.
	if p.CoredumpFilter != "" {
		args = append(args, "--coredump-filter="+p.CoredumpFilter)
	}
	if p.TimerSlackNsec > 0 {
		args = append(args, "--timer-slack-nsec="+strconv.FormatInt(p.TimerSlackNsec, 10))
	}
	if p.MemoryKSM {
		args = append(args, "--memory-ksm")
	}
	if p.Personality != "" {
		args = append(args, "--personality="+p.Personality)
	}
	if p.IgnoreSIGPIPESet {
		if p.IgnoreSIGPIPE {
			args = append(args, "--ignore-sigpipe")
		} else {
			args = append(args, "--no-ignore-sigpipe")
		}
	}
	// Deferred run-as + ambient caps. Always emit when a non-root
	// credential is configured: by the time wrapWithRunner is being
	// called the parent has already decided to use the runner, so the
	// runner is responsible for the credential drop in every code path
	// where it runs. (See exec.go: deferRunAsToRunner.)
	if p.setsCredential() {
		args = append(args, "--run-as-uid="+strconv.Itoa(int(p.RunAsUID)))
		args = append(args, "--run-as-gid="+strconv.Itoa(int(p.RunAsGID)))
		for _, c := range p.AmbientCaps {
			args = append(args, "--ambient-cap="+strconv.FormatUint(uint64(c), 10))
		}
		for _, g := range p.SupplementaryGIDs {
			args = append(args, "--supp-gid="+strconv.FormatUint(uint64(g), 10))
		}
	}
	// Bounding-set narrowing: pass the positive keep-list; the runner
	// PR_CAPBSET_DROPs every cap not on it. Must run before the
	// setresuid drop above (the kernel strips CAP_SETPCAP at UID
	// change, which is the gate for PR_CAPBSET_DROP).
	for _, c := range p.BoundingCaps {
		args = append(args, "--bounding-cap="+strconv.FormatUint(uint64(c), 10))
	}
	// The empty set has a flag of its own: no --bounding-cap means
	// "leave the bounding set alone" to the runner.
	if p.BoundingCapsNone {
		args = append(args, "--bounding-set-empty")
	}
	// no-new-privs: parent-side applyNoNewPrivs is a stub (prctl can't
	// target a peer task — attrs.go:345). Defer to the runner, which sets
	// PR_SET_NO_NEW_PRIVS on its own task before exec.
	if p.NoNewPrivs {
		args = append(args, "--no-new-privs")
	}
	// securebits: PR_SET_SECUREBITS acts on the calling task only, so it
	// cannot be set from the parent without changing slinit's own bits.
	if p.Securebits != 0 {
		args = append(args, "--securebits="+strconv.FormatUint(uint64(p.Securebits), 10))
	}
	// argv[0] override survives the runner's own exec via --argv0.
	if p.Argv0 != "" {
		args = append(args, "--argv0="+p.Argv0)
	}
	// Set from outside too, but only the runner can make it last.
	for _, rl := range p.Rlimits {
		if rl.Resource == unix.RLIMIT_NOFILE {
			args = append(args, fmt.Sprintf("--rlimit-nofile=%d:%d", rl.Soft, rl.Hard))
		}
	}
	if schedKeptByRunner(p) {
		args = append(args, "--sched-keep-on-fork")
	}
	for _, rl := range p.runnerRlimits {
		args = append(args, fmt.Sprintf("--rlimit-late=%d:%d:%d", rl.Resource, rl.Soft, rl.Hard))
	}
	// LISTEN_PID must be the service's own pid, which exists only after
	// the fork, so the runner exports it just before its exec (its pid
	// is the service's). sd_listen_fds() ignores LISTEN_FDS without it.
	if passesListenFDs(p) {
		args = append(args, "--listen-pid")
	}
	// chroot is entered by the runner, not at fork: a chroot at fork
	// would make the kernel look the runner up inside the jail.
	if p.Chroot != "" {
		args = append(args, "--chroot="+p.Chroot)
		// A /proc of the PID namespace in the jail, as systemd's
		// PrivatePIDs= implies MountAPIVFS=.
		if p.MountAPIVFS || p.PrivatePIDs {
			args = append(args, "--mount-api-vfs")
		}
	} else if p.PrivatePIDs {
		args = append(args, "--private-pids")
	}
	// The working directory too: the runner enters it after dropping to
	// the service's user (and inside the jail), as a direct start does.
	if p.WorkingDir != "" {
		args = append(args, "--chdir="+p.WorkingDir)
	}
	args = append(args, "--")
	args = append(args, p.Command...)
	return args
}

func mempolicyName(mode uint32) string {
	switch mode {
	case unix.MPOL_DEFAULT:
		return "default"
	case unix.MPOL_BIND:
		return "bind"
	case unix.MPOL_PREFERRED:
		return "preferred"
	case unix.MPOL_INTERLEAVE:
		return "interleave"
	case unix.MPOL_LOCAL:
		return "local"
	case unix.MPOL_PREFERRED_MANY:
		return "preferred-many"
	case unix.MPOL_WEIGHTED_INTERLEAVE:
		return "weighted-interleave"
	default:
		return "default"
	}
}

func formatNodeList(nodes []uint) string {
	parts := make([]string, len(nodes))
	for i, n := range nodes {
		parts[i] = strconv.FormatUint(uint64(n), 10)
	}
	return strings.Join(parts, ",")
}

// InheritedEnv returns the environment a service's process gets: the
// variables slinit itself has, less those keep rejects (nil keeps all),
// followed by env, so that env wins a name both have (os/exec keeps the
// last of duplicate names). Commands slinit
// runs for a service besides its process (hooks, checks) use it too, so
// they see what the process sees.
func InheritedEnv(env []string, keep func(name string) bool) []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+len(env)+3)
	for _, kv := range base {
		if keep != nil {
			if eq := strings.IndexByte(kv, '='); eq <= 0 || !keep(kv[:eq]) {
				continue
			}
		}
		out = append(out, kv)
	}
	return append(out, env...)
}
