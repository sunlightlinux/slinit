// slinit-runner is a tiny exec helper invoked by slinit when a service
// configures mlockall(2) or set_mempolicy(2). Both syscalls operate on
// the *calling* process — the parent cannot apply them to a freshly
// fork()ed child remotely, so slinit prepends this helper to the real
// command and the helper applies the syscalls before exec'ing the
// child binary in place.
//
// NB on mlockall(2): per POSIX and Linux, "Memory locks are ... auto-
// matically removed (unlocked) during an execve(2)." That means the
// runner's own mlockall call does NOT survive the upcoming exec into
// the service binary — VmLck on the exec'd task will be zero. The
// runner therefore does two things:
//
//  1. Raise RLIMIT_MEMLOCK to RLIM_INFINITY — rlimits DO survive
//     execve, so the exec'd service can now itself call
//     mlockall(2)/mlock(2) without hitting EPERM if it wants
//     pinned memory. This is what LimitMEMLOCK= gives you in
//     systemd and what rc_ulimit -l covers in OpenRC.
//  2. Call mlockall(2) on the runner's own address space for the
//     brief pre-exec setup phase — cheap (~5 MB), lets an RT-adjacent
//     operator reason about the setup window, but the state is
//     released at execve regardless.
//  3. Preload libslinit-mlock.so into the service, whose constructor
//     makes the mlockall(2) call inside the service before main() —
//     the only place a lock that outlives the exec can be taken. See
//     mlock.go for what is checked so the preload cannot silently
//     fail.
//
// Usage (always synthesised by slinit, never invoked by humans):
//
//	slinit-runner [--mlockall=N] [--mempolicy=MODE]
//	              [--numa-nodes=LIST] -- /path/to/svc args...
//
// MODE is one of bind, preferred, preferred-many, interleave,
// weighted-interleave, local, default.
// LIST is a comma- or hyphen-spec like "0,2,4" or "0-3".
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/lateexec"
	"github.com/sunlightlinux/slinit/pkg/network"
	"github.com/sunlightlinux/slinit/pkg/seccomp"
)

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

// The main goroutine stays on the main OS thread from here to the exec.
// Most of what this program sets is per thread, not per process: the
// seccomp filters (installed without TSYNC), no-new-privs, the bounding
// and ambient capabilities, securebits, personality, setgroups(2). The
// execve inherits only the calling thread's, so if the scheduler moved
// the goroutine between applying them and syscall.Exec, the service
// started without them. It did: under GOGC=1 about 1 run in 400 lost
// no-new-privs, and a functional case once saw every protect-* filter
// missing at once. Locking in init, before main, means nothing can run
// on another thread first; the lock is never released.
func init() { runtime.LockOSThread() }

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-runner version %s\n", version)
		return
	}
	status := takeExecStatus()
	if err := run(); err != nil {
		if status >= 0 && reportExec(status, err) {
			os.Exit(2) // slinit says it
		}
		fmt.Fprintf(os.Stderr, "slinit-runner: %v\n", err)
		os.Exit(2)
	}
}

func run() error {
	// The secure bits this process came with, read before anything here
	// can change them: --securebits adds to them rather than replacing
	// them, as systemd does since it gained a manager SecureBits=
	// (d2818fbcfa), so bits slinit was started with are not cleared by a
	// service that does not list them, and a locked one does not make
	// the service fail.
	inheritedSecurebits, err := unix.PrctlRetInt(unix.PR_GET_SECUREBITS, 0, 0, 0, 0)
	if err != nil {
		inheritedSecurebits = 0
	}

	fs := flag.NewFlagSet("slinit-runner", flag.ExitOnError)
	mlockall := fs.Int("mlockall", 0,
		"bitmask passed to mlockall(2): MCL_CURRENT=1, MCL_FUTURE=2, MCL_ONFAULT=4")
	keepMemlock := fs.Bool("keep-memlock", false,
		"with --mlockall, leave RLIMIT_MEMLOCK as set (rlimit-memlock) instead of raising it to unlimited")
	mempolicy := fs.String("mempolicy", "",
		"NUMA memory policy: bind, preferred, preferred-many, interleave, weighted-interleave, local, default")
	numaNodes := fs.String("numa-nodes", "",
		"NUMA node list, for every policy but local and default (e.g. '0-3' or '0,2,4')")
	apparmor := fs.String("apparmor", "",
		"AppArmor profile to transition into on the upcoming exec")
	selinuxContext := fs.String("selinux-context", "",
		"SELinux security context to transition into on the upcoming exec")
	smackLabel := fs.String("smack-label", "",
		"SMACK label to apply to the calling task (inherited across exec)")
	debug := fs.Bool("debug", false,
		"raise SIGSTOP before exec so a debugger can attach (resume with SIGCONT)")
	keyringMode := fs.String("keyring-mode", "",
		"session keyring for the service: private (a new one) | shared (a new one linked to the user's) (systemd KeyringMode=)")
	memoryTHP := fs.String("memory-thp", "",
		"Transparent Huge Page policy for this task: never | madvise | always (systemd MemoryTHP=). "+
			"Only 'never' has per-process effect (PR_SET_THP_DISABLE); madvise/always fall back to the system default.")
	privateDevices := fs.Bool("private-devices", false,
		"a /dev of pseudo devices only, no physical device (systemd PrivateDevices=)")
	privateTmp := fs.Bool("private-tmp", false,
		"mount a fresh tmpfs at /tmp and /var/tmp (systemd PrivateTmp=)")
	protectSystem := fs.String("protect-system", "",
		"remount system paths read-only: yes | full | strict (systemd ProtectSystem=)")
	protectHome := fs.String("protect-home", "",
		"hide /home, /root, /run/user: yes | read-only | tmpfs (systemd ProtectHome=)")
	protectProc := fs.String("protect-proc", "",
		"/proc hidepid= mode: noaccess | invisible | ptraceable (systemd ProtectProc=)")
	procSubset := fs.String("proc-subset", "",
		"/proc subset= filter: pid (systemd ProcSubset=)")
	var readOnlyPaths, readWritePaths, inaccessiblePaths stringList
	var noExecPaths, execPaths stringList
	netnsPath := fs.String("network-namespace-path", "",
		"join the network namespace this path names, as systemd NetworkNamespacePath=")
	ipcnsPath := fs.String("ipc-namespace-path", "",
		"join the IPC namespace this path names, as systemd IPCNamespacePath=")
	ipcnsJoin := fs.String("ipc-namespace-join", "",
		"join the IPC namespace this path names and mount nothing (no private mount namespace)")
	netnsJoin := fs.String("network-namespace-join", "",
		"join the network namespace this path names and mount nothing (no private mount namespace)")
	var bindPaths, bindROPaths, tmpfsPaths stringList
	var lateRlimits stringList
	schedKeep := fs.Bool("sched-keep-on-fork", false,
		"take the reset-on-fork flag off the scheduling policy slinit has set")
	nofile := fs.String("rlimit-nofile", "",
		"SOFT:HARD (numbers), the limit of open files the service gets")
	fs.Var(&lateRlimits, "rlimit-late",
		"RESOURCE:SOFT:HARD (numbers) to set just before exec; slinit passes rlimit-as, rlimit-data, rlimit-nproc and rlimit-stack this way (repeatable)")
	fs.Var(&readOnlyPaths, "read-only-path",
		"add a path to be bind-mounted read-only (repeatable)")
	fs.Var(&readWritePaths, "read-write-path",
		"add a path to remain writable when ProtectSystem= would make it read-only (repeatable)")
	fs.Var(&inaccessiblePaths, "inaccessible-path",
		"add a path to be hidden behind an empty inaccessible mount (repeatable)")
	fs.Var(&noExecPaths, "no-exec-path",
		"add a path whose files may not be executed, as systemd NoExecPaths= (repeatable)")
	fs.Var(&execPaths, "exec-path",
		"add a path whose files may be executed, as systemd ExecPaths= (repeatable)")
	fs.Var(&bindPaths, "bind-path",
		"add a writable bind-mount as src:dst (repeatable)")
	fs.Var(&bindROPaths, "bind-ro-path",
		"add a read-only bind-mount as src:dst (repeatable)")
	fs.Var(&tmpfsPaths, "tmpfs-path",
		"mount a fresh tmpfs at path[:options] (repeatable)")
	var serviceDirArgs stringList
	fs.Var(&serviceDirArgs, "service-dir",
		"DEPTH:PATH, a directory of the service's own that protect-system leaves writable; "+
			"no symlink is followed in its last DEPTH components (repeatable)")
	var syscallFilter, syscallArchs, syscallLog stringList
	syscallAction := fs.String("syscall-action", "",
		"seccomp default action for non-allowed syscalls (kill|log|trap|errno-name|errno-number)")
	fs.Var(&syscallFilter, "syscall-filter",
		"add a seccomp filter item: syscall name, @group, or ~ prefix on first item (repeatable)")
	fs.Var(&syscallArchs, "syscall-arch",
		"add an accepted architecture for seccomp filtering (repeatable)")
	var ioUringFilter stringList
	fs.Var(&ioUringFilter, "io-uring-filter",
		"an io-uring-filter assignment: io_uring operation names, '~' to deny (repeatable)")
	fs.Var(&syscallLog, "syscall-log",
		"add a syscall (or @group) always logged via SECCOMP_RET_LOG (repeatable)")
	// systemd-style Restrict*/Protect* hardening knobs (#7 v1). Each
	// is a bool flag; the runner expands actives into a deny-mode
	// seccomp filter plus a small set of mount ops in applyHardening.
	pkTun := fs.Bool("protect-kernel-tunables", false, "block /proc/sys writes + iopl/ioperm/swapon syscalls")
	pkMod := fs.Bool("protect-kernel-modules", false, "block init_module/finit_module/delete_module")
	pkLog := fs.Bool("protect-kernel-logs", false, "block syslog(2) + hide /dev/kmsg")
	pClock := fs.Bool("protect-clock", false, "block clock_settime/adjtime/settimeofday/adjtimex")
	pCG := fs.Bool("protect-control-groups", false, "remount /sys/fs/cgroup read-only")
	var pressurePaths stringList
	fs.Var(&pressurePaths, "pressure-path",
		"a PSI file of the service's cgroup that protect-control-groups leaves writable (repeatable)")
	pHost := fs.Bool("protect-hostname", false, "block sethostname/setdomainname")
	pPersonality := fs.Bool("lock-personality", false, "refuse personality(2) changes; querying is allowed")
	rRealtime := fs.Bool("restrict-realtime", false, "block sched_setscheduler with SCHED_FIFO/RR/DEADLINE + sched_setattr")
	rNamespaces := fs.Bool("restrict-namespaces", false, "block unshare/setns/clone with CLONE_NEW* + clone3 outright")
	rNamespacesAllow := fs.Uint("restrict-namespaces-allow", 0,
		"with --restrict-namespaces: CLONE_NEW* flags of the namespace types still allowed (0 = none)")
	rSUIDSGID := fs.Bool("restrict-suidsgid", false, "block chmod/fchmod/fchmodat modes with SUID/SGID bits")
	rFileSystems := fs.Bool("restrict-file-systems", false, "block mount/umount/fsopen/fsmount/move_mount/open_tree entirely")
	mDenyWX := fs.Bool("memory-deny-write-execute", false, "prctl(PR_SET_MDWE, PR_MDWE_REFUSE_EXEC_GAIN)")
	// Bucket B — legacy-safe niches.
	coredumpFilter := fs.String("coredump-filter", "", "hex mask written to /proc/self/coredump_filter (empty = leave untouched)")
	timerSlack := fs.Int64("timer-slack-nsec", 0, "prctl(PR_SET_TIMERSLACK, N); 0 = leave untouched")
	memoryKSM := fs.Bool("memory-ksm", false, "opt this process's anon pages into KSM merging via prctl(PR_SET_MEMORY_MERGE)")
	ignoreSigpipeYes := fs.Bool("ignore-sigpipe", false, "install SIG_IGN for SIGPIPE (systemd default; overrides parent's inherited SIG_DFL)")
	ignoreSigpipeNo := fs.Bool("no-ignore-sigpipe", false, "explicitly keep the inherited SIGPIPE handler (opts OUT of the default IGN)")
	personality := fs.String("personality", "", "personality(2) domain: x86-64|x86|arm|arm64")
	var restrictAFs stringList
	fs.Var(&restrictAFs, "restrict-address-family",
		"allowlist an AF_* family for socket()/socketpair(); repeatable (empty list denies all)")
	rAFEnabled := fs.Bool("restrict-address-families-enable", false,
		"enable restrict-address-families with the accumulated --restrict-address-family list")
	// run-as: when the service combines a non-root credential with any
	// sandbox feature, the parent slinit can't drop UID at fork time
	// because the mount/seccomp ops below require CAP_SYS_ADMIN. We
	// stay root through setup, then drop just before exec. AmbientCaps
	// are restored after setresuid using PR_SET_KEEPCAPS + a fresh
	// PR_CAP_AMBIENT_RAISE per cap (the kernel clears the ambient set
	// on UID change otherwise).
	runAsUID := fs.Int("run-as-uid", -1,
		"drop to this UID just before exec (post-sandbox/seccomp); -1 = no change")
	runAsGID := fs.Int("run-as-gid", -1,
		"drop to this GID just before exec; -1 = no change")
	var ambientCaps stringList
	fs.Var(&ambientCaps, "ambient-cap",
		"capability number to raise in the ambient set after run-as drop (repeatable)")
	var suppGIDs stringList
	fs.Var(&suppGIDs, "supp-gid",
		"supplementary GID to install before setresgid/setresuid (repeatable). Requires --run-as-uid/-gid.")
	var boundingCaps stringList
	fs.Var(&boundingCaps, "bounding-cap",
		"capability number to retain in CapBnd; every other cap is PR_CAPBSET_DROP'd (repeatable)")
	boundingEmpty := fs.Bool("bounding-set-empty", false,
		"drop every capability from CapBnd (capability-bounding-set = none); not with --bounding-cap")
	noNewPrivs := fs.Bool("no-new-privs", false,
		"set PR_SET_NO_NEW_PRIVS before exec; mirrors dinit's options=no-new-privs (run-child-proc.cc:470)")
	securebits := fs.Int("securebits", -1,
		"PR_SET_SECUREBITS bitmask to apply before exec; -1 = leave untouched")
	listenPID := fs.Bool("listen-pid", false,
		"export LISTEN_PID=<own pid> before exec, for socket-activated services (sd_listen_fds)")
	chrootDir := fs.String("chroot", "",
		"enter this directory with chroot(2) after the sandbox and hardening setup, before the credential drop")
	privateMounts := fs.Bool("private-mounts", false,
		"the runner was cloned into a mount namespace of its own: make / a slave (MS_SLAVE|MS_REC), then shared, as systemd's PrivateMounts= does")
	privateCreds := fs.String("private-credentials", "",
		"cover /run/credentials but for this service's own directory in it, or all of it: DIR or none")
	userNamespace := fs.Bool("user-namespace", false,
		"slinit cloned the runner into a user namespace made for the service: an owner its ID map leaves out may be any local user, and is not trusted as a container's host root is")
	loopbackUp := fs.Bool("loopback-up", false,
		"the runner was cloned into a network namespace of its own: bring its lo up, as systemd's PrivateNetwork= does; a failure is logged, not fatal")
	privateMountsOptional := fs.Bool("private-mounts-optional", false,
		"with --private-mounts: only another setting brought the mount namespace; where its mounts cannot be kept off the host, log it, mount none of the --private-* file systems and start")
	privateSys := fs.Bool("private-sys", false,
		"mount a sysfs of the network namespace the runner was cloned into on /sys, with what is mounted below the old one; a failure is logged, not fatal")
	privateMqueue := fs.Bool("private-mqueue", false,
		"mount the message queues of the IPC namespace the runner was cloned into on /dev/mqueue; a failure is logged, not fatal")
	privatePIDs := fs.Bool("private-pids", false,
		"mount a /proc of the PID namespace the runner was cloned into, in a mount namespace of its own")
	mountAPIFS := fs.Bool("mount-api-vfs", false,
		"with --chroot, mount /proc, /dev, /sys and a private /run in the jail, in a mount namespace of its own")
	chdirDir := fs.String("chdir", "",
		"the service's working directory, entered after the credential drop (inside the jail with --chroot)")
	argv0 := fs.String("argv0", "",
		"override argv[0] presented to the exec'd target; default is args[0]")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	ownUserNS = *userNamespace
	// "Keep nothing" and "keep these" at once: refuse rather than pick.
	if *boundingEmpty && len(boundingCaps) > 0 {
		return fmt.Errorf("--bounding-set-empty and --bounding-cap contradict each other")
	}
	if len(boundingCaps) > 0 || *boundingEmpty {
		// Before any sandbox, chroot or filter: none can change it then.
		primeLastCap()
	}
	cgroupProcs, err := takeCgroupProcs()
	if err != nil {
		return err
	}
	// Start gate: slinit sets nice, rlimits, affinity, scheduling, ioprio
	// and oom_score_adj on this process from outside, after the fork.
	// Wait until it has (it closes the pipe's other end), so neither
	// this setup nor the service runs a moment without them.
	if err := waitStartGate(); err != nil {
		return err
	}
	if *schedKeep {
		if err := schedKeepOnFork(); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-runner: warn: sched-reset-on-fork = no: %v; what the service forks runs under the ordinary scheduler\n", err)
		}
	}
	if err := setNofile(*nofile); err != nil {
		return err
	}
	limits, err := lateexec.ParseLimits(lateRlimits)
	if err != nil {
		return fmt.Errorf("--rlimit-late %w", err)
	}
	lateexec.RaiseHardLimits("slinit-runner", limits)
	args := fs.Args()
	if len(args) == 0 {
		return fmt.Errorf("missing target command after flags")
	}

	if *mempolicy != "" {
		mode, nodes, err := parseMempolicy(*mempolicy, *numaNodes)
		if err != nil {
			return fmt.Errorf("mempolicy: %w", err)
		}
		if err := setMempolicy(mode, nodes); err != nil {
			return fmt.Errorf("set_mempolicy: %w", err)
		}
	} else if *numaNodes != "" {
		return fmt.Errorf("numa-nodes set without mempolicy")
	}

	var mlockLib string
	if *mlockall != 0 {
		// Raise RLIMIT_MEMLOCK to unlimited FIRST so the exec'd service
		// can call mlockall/mlock/mlock2 without CAP_IPC_LOCK. Rlimits
		// are preserved across execve; the mlockall lock we take next
		// is not (see the package-level comment). Set both soft and
		// hard to infinity; if the runner is unprivileged the raise
		// will fail with EPERM — degrade gracefully rather than kill
		// the whole service over it, since the intent is expressed
		// declaratively and the target may still work without a real
		// lock.
		//
		// An explicit rlimit-memlock wins: slinit has already set it on
		// this process, and raising it here would undo what the
		// configuration asked for.
		if !*keepMemlock {
			inf := unix.Rlimit{Cur: unix.RLIM_INFINITY, Max: unix.RLIM_INFINITY}
			if err := unix.Setrlimit(unix.RLIMIT_MEMLOCK, &inf); err != nil {
				fmt.Fprintf(os.Stderr,
					"slinit-runner: warn: setrlimit(RLIMIT_MEMLOCK, INF): %v\n", err)
			}
		}
		if err := unix.Mlockall(*mlockall); err != nil {
			return fmt.Errorf("mlockall(0x%x): %w", *mlockall, err)
		}
		// Checked now, as root and before any setup, so a service that
		// cannot be locked fails fast with the reason.
		lib, err := findMlockLib(mlockLibCandidates())
		if err != nil {
			return fmt.Errorf("mlockall: %w", err)
		}
		if err := checkPreloadTarget(args[0], lib); err != nil {
			return fmt.Errorf("mlockall: %w", err)
		}
		mlockLib = lib
	}

	if *memoryTHP != "" {
		if err := applyMemoryTHP(*memoryTHP); err != nil {
			return fmt.Errorf("memory-thp: %w", err)
		}
	}

	// Filesystem sandbox: must happen before AppArmor transition (since
	// the kernel binds the apparmor onexec change to *this* task and any
	// intervening fork/exec via mount helpers would lose it) but after
	// the mlockall/mempolicy calls above (those are pure per-task
	// syscalls unaffected by the mount setup). The runner already runs
	// inside the fresh mount namespace created by the parent's
	// CLONE_NEWNS, so the mount(2) calls below are confined to it.
	serviceDirs, err := parseServiceDirs(serviceDirArgs)
	if err != nil {
		return err
	}
	spec := sandboxSpec{
		serviceDirs:         serviceDirs,
		privateTmp:          *privateTmp,
		privateDevices:      *privateDevices,
		protectSystem:       *protectSystem,
		readOnlyPaths:       readOnlyPaths,
		readWritePaths:      readWritePaths,
		protectHome:         *protectHome,
		inaccessiblePaths:   inaccessiblePaths,
		noExecPaths:         noExecPaths,
		execPaths:           execPaths,
		netnsPath:           *netnsPath,
		ipcnsPath:           *ipcnsPath,
		protectProc:         *protectProc,
		procSubset:          *procSubset,
		bindPaths:           bindPaths,
		bindROPaths:         bindROPaths,
		temporaryFilesystem: tmpfsPaths,
		privateSys:          *privateSys,
		privateMqueue:       *privateMqueue,
	}
	// Both are mounts: never in the host's namespace.
	if (*privateSys || *privateMqueue) && !*privateMounts {
		return fmt.Errorf("--private-sys and --private-mqueue need --private-mounts")
	}
	// The sandbox and the hardening mounts name host paths, and the
	// jail is entered after them, so with chroot they would protect the
	// host's /tmp, /etc, /proc/sys... and leave the jail's alone. Until
	// they resolve under the jail (as systemd's RootDirectory= does), the
	// combination is refused here as well as at load.
	if *chrootDir != "" && (*apparmor != "" || *selinuxContext != "" || *smackLabel != "") {
		// The LSM transitions check /sys and write /proc/self/attr after
		// the chroot, so the jail would decide whether they happen.
		return fmt.Errorf("chroot cannot be combined with an AppArmor, SELinux or " +
			"SMACK label: the transition would be judged inside the jail")
	}
	if *chrootDir != "" && (spec.active() || (*pkTun || *pCG || *pkLog || *pkMod || *pHost)) {
		return fmt.Errorf("chroot cannot be combined with the filesystem sandbox or " +
			"protect-kernel-*/protect-control-groups/protect-hostname: they would apply to the host, not the jail")
	}
	// Before anything is mounted: from here on no mount made in the
	// service's namespace reaches the host's.
	if *privateMounts {
		if err := applyPrivateMounts(); err != nil {
			if !*privateMountsOptional {
				return err
			}
			// namespace-net or namespace-ipc brought the namespace, for the
			// mounts below. A container may allow no mount at all (AppArmor,
			// seccomp), and there such a service started before 4.24.0 too.
			// Nothing is mounted then: it could show on the host.
			fmt.Fprintf(os.Stderr, "slinit-runner: %v; /sys, /dev/mqueue and the services' credentials stay the host's\n", err)
			*privateCreds, spec.privateSys, spec.privateMqueue = "", false, false
		}
	}
	// Before the credential drop (CAP_NET_ADMIN) and the seccomp filters
	// (restrict-address-families could refuse the socket). systemd
	// ignores a failure here, logging it (loopback_setup); so does this.
	if *loopbackUp {
		if err := network.BringUpLoopback(); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-runner: bringing lo up in the network namespace, continuing without: %v\n", err)
		}
	}
	if *netnsJoin != "" {
		if err := setnsNet(*netnsJoin); err != nil {
			return err
		}
	}
	if *ipcnsJoin != "" {
		if err := setnsIPC(*ipcnsJoin); err != nil {
			return err
		}
	}
	// The API file systems in the jail and the PID namespace's /proc,
	// before the sandbox and the hardening: those mount over /proc
	// (protect-proc) or under it (/proc/sys read-only) and must act on
	// this instance, and restrict-namespaces and restrict-file-systems
	// install seccomp filters that refuse the unshare and the mounts
	// made here. systemd builds the namespace before its seccomp too.
	if *chrootDir != "" {
		// Before the jail's /sys and /dev are bound from these.
		if err := mountOwnAPIFS(spec.privateSys, spec.privateMqueue); err != nil {
			return err
		}
	}
	switch {
	case *chrootDir != "" && *mountAPIFS:
		if err := mountAPIVFS(*chrootDir); err != nil {
			return err
		}
	case *chrootDir == "" && *privatePIDs:
		if err := mountPrivateProc(); err != nil {
			return err
		}
	}
	// After the private /proc: what is mounted by descriptor keeps the
	// /proc it starts with (procSelf), which must be that one.
	if *privateCreds != "" {
		if err := applyPrivateCredentials(*privateCreds, *chrootDir, spec.credentialPaths()); err != nil {
			if !*privateMountsOptional {
				return fmt.Errorf("private credentials: %w", err)
			}
			fmt.Fprintf(os.Stderr, "slinit-runner: private credentials: %v; those of other services may stay visible\n", err)
		}
	}
	if spec.active() {
		if err := applySandbox(spec); err != nil {
			return fmt.Errorf("sandbox: %w", err)
		}
	} else if *chrootDir == "" {
		// The sandbox does it itself, between its other mounts. After the
		// private /proc, as above, and before protect-kernel-tunables and
		// protect-control-groups, which act on the /sys they find.
		if err := mountOwnAPIFS(spec.privateSys, spec.privateMqueue); err != nil {
			return err
		}
	}

	// Restrict*/Protect* hardening cluster (#7). Layered on top of the
	// user filter: the kernel runs every loaded seccomp filter on
	// every syscall and picks the most restrictive action, so a deny
	// here always wins over an allow above. Mount ops happen first
	// (they need MS_PRIVATE on /), seccomp install last.
	afsParsed, err := parseAFList(restrictAFs)
	if err != nil {
		return err
	}
	// Bucket B applied here (before the hardening seccomp filters —
	// personality() and prctl(PR_SET_MEMORY_MERGE / PR_SET_TIMERSLACK)
	// must succeed before a filter that denies prctl could ever be
	// installed). Ignore-sigpipe writes the SIG_IGN handler which is
	// inherited across execve.
	if err := applyBucketB(bucketBSpec{
		coredumpFilter:   *coredumpFilter,
		timerSlackNsec:   *timerSlack,
		memoryKSM:        *memoryKSM,
		ignoreSigpipeYes: *ignoreSigpipeYes,
		ignoreSigpipeNo:  *ignoreSigpipeNo,
		personality:      *personality,
	}); err != nil {
		return err
	}
	if err := applyHardening(hardeningSpec{
		protectKernelTunables:   *pkTun,
		protectKernelModules:    *pkMod,
		protectKernelLogs:       *pkLog,
		protectClock:            *pClock,
		protectControlGroups:    *pCG,
		pressurePaths:           pressurePaths,
		protectHostname:         *pHost,
		lockPersonality:         *pPersonality,
		restrictRealtime:        *rRealtime,
		restrictNamespaces:      *rNamespaces,
		restrictNamespacesAllow: uint32(*rNamespacesAllow),
		restrictSUIDSGID:        *rSUIDSGID,
		restrictFileSystems:     *rFileSystems,
		restrictAddressFamilies: afsParsed,
		restrictAFEnabled:       *rAFEnabled,
		memoryDenyWriteExecute:  *mDenyWX,
	}); err != nil {
		return err
	}

	// Without --chdir the service keeps the working directory slinit had,
	// and that was entered before the mounts above: see reenterWorkingDir.
	if *chdirDir == "" && *chrootDir == "" &&
		(spec.active() || *pkTun || *pCG || *pkLog || *pkMod || *pHost || *privatePIDs || spec.privateSys) {
		if err := reenterWorkingDir(); err != nil {
			return err
		}
	}

	// Developer debug stop: all runner setup is done, so freeze here
	// with SIGSTOP. The operator attaches a debugger to this PID and
	// resumes it with SIGCONT, after which the profile transition and
	// exec happen — the debugger lands in the service from its first
	// instruction.
	if *debug {
		if err := syscall.Kill(syscall.Getpid(), syscall.SIGSTOP); err != nil {
			return fmt.Errorf("debug SIGSTOP: %w", err)
		}
	}

	// Bounding-set narrowing. Must happen BEFORE the setresuid drop:
	// PR_CAPBSET_DROP needs CAP_SETPCAP, which the kernel strips at the
	// UID change. Iterate 0..lastCap() (the kernel rejects out-of-range
	// numbers anyway) and drop any cap not on the keep list.
	// chroot: slinit leaves it to the runner, since a chroot at fork
	// would have made the kernel look this binary up inside the jail.
	// After the sandbox and hardening mounts, which name host paths;
	// before the bounding-set narrowing and the credential drop, which
	// would take CAP_SYS_CHROOT away.
	if *chrootDir != "" {
		if err := unix.Chroot(*chrootDir); err != nil {
			return fmt.Errorf("chroot %s: %w", *chrootDir, err)
		}
		// Never leave the working directory outside the jail; --chdir is
		// applied after the credential drop below.
		if err := unix.Chdir("/"); err != nil {
			return fmt.Errorf("chdir / (in chroot %s): %w", *chrootDir, err)
		}
	}

	if len(boundingCaps) > 0 || *boundingEmpty {
		if err := narrowBoundingSet(boundingCaps); err != nil {
			return err
		}
	}

	// run-as drop: now that every privileged setup step is done, lower
	// the credentials. PR_SET_KEEPCAPS makes the kernel preserve our
	// Permitted set across setresuid; we then re-raise each configured
	// capability into the ambient set so it survives the upcoming
	// execve. Without this dance ambient would be cleared by the UID
	// change and the child would exec with no capabilities.
	if *runAsUID >= 0 || *runAsGID >= 0 {
		if err := dropCredentials(*runAsUID, *runAsGID, ambientCaps, suppGIDs); err != nil {
			return err
		}
	}

	// keyring-mode, after the drop, so the new session keyring is the
	// service user's and "shared" links that user's keyring; before the
	// seccomp filter, which may not allow keyctl.
	if *keyringMode != "" {
		if err := applyKeyringMode(*keyringMode); err != nil {
			return fmt.Errorf("keyring-mode: %w", err)
		}
	}

	// The working directory, entered as the service's user (after the
	// drop, and inside the jail when there is one), as exec.Command does
	// for a service slinit starts directly: a directory the user cannot
	// enter fails the start instead of being entered as root.
	if *chdirDir != "" {
		if err := enterServiceDir(*chdirDir); err != nil {
			return err
		}
	}

	// no-new-privs: set PR_SET_NO_NEW_PRIVS on this task so the upcoming
	// exec can't gain privileges via SUID/SGID bits or file capabilities.
	// Idempotent — installSeccomp() above already sets it when a filter
	// is configured, but we call unconditionally so a service that asked
	// for NNP without a seccomp filter still gets it. Matches dinit
	// run-child-proc.cc:470 semantics. Must come before the AppArmor
	// onexec switch (no fork may intervene between the switch and exec).
	if *noNewPrivs {
		if err := seccomp.EnsureNoNewPrivs(); err != nil {
			return fmt.Errorf("no-new-privs: %w", err)
		}
	}

	// Securebits: PR_SET_SECUREBITS affects the calling thread only.
	// Setting it here (post-run-as, pre-exec) is the safe seam: this
	// process is about to become the child via syscall.Exec, so bits are
	// inherited by the target program and no other slinit-managed task
	// is affected. Setting them after the drop rather than before keeps
	// no-setuid-fixup from changing what the drop itself does (systemd
	// orders it the same way).
	//
	// PR_SET_SECUREBITS needs CAP_SETPCAP in the effective set, which the
	// UID change cleared. KEEPCAPS kept it in permitted, so raise it back
	// for this one call; execve recomputes the effective set for a
	// non-root task, so it does not reach the service.
	if bits := uint32(*securebits) | uint32(inheritedSecurebits); *securebits >= 0 && int(bits) != inheritedSecurebits {
		if *runAsUID > 0 {
			if err := capRaiseEffective(unix.CAP_SETPCAP); err != nil {
				return fmt.Errorf("securebits: regain CAP_SETPCAP after run-as: %w", err)
			}
		}
		if _, _, errno := syscall.Syscall(unix.SYS_PRCTL,
			uintptr(unix.PR_SET_SECUREBITS), uintptr(bits), 0); errno != 0 {
			return fmt.Errorf("PR_SET_SECUREBITS(0x%x): %w", bits, errno)
		}
	}

	// SMACK label: applied immediately (not exec-transition), the
	// kernel keeps the label across execve. Runs BEFORE the SELinux
	// / AppArmor blocks so those transitions carry the SMACK label
	// as their starting state on hosts running both LSMs (rare but
	// legal since kernel 4.16 LSM stacking).
	if *smackLabel != "" {
		if err := smackSetProcessLabel(*smackLabel); err != nil {
			return fmt.Errorf("smack label %q: %w", *smackLabel, err)
		}
	}

	// SELinux domain transition: writes to /proc/self/attr/exec so
	// the kernel schedules the transition for the upcoming execve.
	// Same fail-closed contract as AppArmor — a silently-succeeded
	// write on a non-SELinux system leaves the service unconfined.
	if *selinuxContext != "" {
		if err := selinuxChangeOnExec(*selinuxContext); err != nil {
			return fmt.Errorf("selinux context %q: %w", *selinuxContext, err)
		}
	}

	// AppArmor domain transition. This must be the last thing before
	// exec: the kernel attaches the profile change to *this* task's
	// next execve, so no fork may intervene. A failure aborts rather
	// than exec'ing the service unconfined.
	if *apparmor != "" {
		if err := changeOnExec(*apparmor); err != nil {
			return fmt.Errorf("apparmor switch %q: %w", *apparmor, err)
		}
	}

	// Replace ourselves with the target program. exec inherits the
	// locked memory and the active mempolicy, so the bandwidth promise
	// the operator made via the config takes effect from the first
	// instruction of the real service.
	//
	// argv0 override honours Debian's --startas semantics when the
	// runner is prepended by slinit-start-stop-daemon: the child sees a
	// distinct argv[0] while the kernel exec's a different path.
	// The mlock library must still be reachable from here: a sandbox set
	// up above (protect-system, inaccessible-paths, ...) can hide it, and
	// ld.so would then run the service unlocked with only a warning.
	if mlockLib != "" {
		if _, err := os.Stat(mlockLib); err != nil {
			return fmt.Errorf("mlockall: %s not visible to the service: %w", mlockLib, err)
		}
		if err := setPreloadEnv(mlockLib, *mlockall); err != nil {
			return fmt.Errorf("mlockall: %w", err)
		}
	}

	// LISTEN_PID names the process the LISTEN_FDS are for. Only this
	// process knows the pid the service will run as (exec keeps it),
	// which is why slinit leaves it to the runner.
	if *listenPID {
		if err := os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid())); err != nil {
			return fmt.Errorf("LISTEN_PID: %w", err)
		}
		// systemd 258's LISTEN_PIDFDID names the process beyond a pid,
		// which a pid namespace or a reuse can repeat; sd_listen_fds
		// checks it when set. Only where the kernel has pidfs, as
		// systemd sets it only there.
		if id, ok := selfPidfdID(); ok {
			if err := os.Setenv("LISTEN_PIDFDID", strconv.FormatUint(id, 10)); err != nil {
				return fmt.Errorf("LISTEN_PIDFDID: %w", err)
			}
		}
	}

	execArgv := args
	if *argv0 != "" {
		execArgv = append([]string{*argv0}, args[1:]...)
	}

	// The service's own system-call-filter goes on last, with nothing
	// but the execve after it, as systemd keeps its filter "as close to
	// the execve() as possible". Installed earlier, it filtered the
	// runner's own work too: the SIGPIPE handler, prctl for bucket B,
	// the seccomp() calls of the hardening filters, the credential drop.
	// An allowlist then had to admit all of that, and one that did not —
	// any list without rt_sigaction — killed the runner with SIGSYS
	// before the service ever ran. The install also sets
	// PR_SET_NO_NEW_PRIVS, so a service run as another user can still
	// install it without CAP_SYS_ADMIN.
	// A bare command name is looked up in the service's PATH, as
	// execvp does for dinit and exec.Command does for a service slinit
	// starts directly. Here, after the chroot and the credential drop,
	// so it is found inside the jail and as the service's user; before
	// the seccomp filters, which may refuse the stat calls.
	execPath := args[0]
	if !strings.Contains(execPath, "/") {
		resolved, err := exec.LookPath(execPath)
		if err != nil {
			return fmt.Errorf("exec %s: %w", execPath, err)
		}
		execPath = resolved
	}

	// io_uring filters first: the system call filter below may refuse
	// io_uring_register(), which registering them needs.
	if err := applyIOUring(ioUringSpec{
		syscallFilter: syscallFilter,
		syscallArchs:  syscallArchs,
		syscallAction: *syscallAction,
		restrictAF:    *rAFEnabled,
		afs:           afsParsed,
		restrictSUID:  *rSUIDSGID,
		opFilter:      ioUringFilter,
	}); err != nil {
		return err
	}
	progs, err := compileSeccomp(seccompSpec{
		filter:    syscallFilter,
		archs:     syscallArchs,
		errorAct:  *syscallAction,
		logFilter: syscallLog,
	})
	if err != nil {
		return err
	}
	execEnv := os.Environ()
	// rlimit-as, rlimit-data, rlimit-nproc and rlimit-stack, and a cgroup
	// with little room: the very last thing, as the Go runtime cannot live
	// under them.
	if len(limits) > 0 || cgroupProcs != 0 {
		return lateexec.Exec{Prog: "slinit-runner", Limits: limits, Filters: progs, CgroupProcs: cgroupProcs,
			Path: execPath, Argv: execArgv, Env: execEnv}.Do()
	}
	if err := installSeccomp(progs); err != nil {
		return err
	}
	if err := syscall.Exec(execPath, execArgv, execEnv); err != nil {
		return fmt.Errorf("exec %s: %w", execPath, err)
	}
	return nil // unreachable
}

// startGateEnv is process.StartGateEnv, repeated so the runner does not
// link pkg/process; TestStartGateEnvMatches keeps the two equal.
const startGateEnv = "SLINIT_RUNNER_START_GATE_FD"

// waitStartGate reads the fd named by SLINIT_RUNNER_START_GATE_FD to
// EOF, closes it, and removes the variable so the service never sees it.
func waitStartGate() error {
	v, ok := os.LookupEnv(startGateEnv)
	if !ok {
		return nil
	}
	os.Unsetenv(startGateEnv)
	fd, err := strconv.Atoi(v)
	if err != nil || fd < 3 {
		return fmt.Errorf("%s=%q: not an inherited fd", startGateEnv, v)
	}
	var b [64]byte
	for {
		n, err := syscall.Read(fd, b[:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			syscall.Close(fd)
			return fmt.Errorf("start gate: %w", err)
		}
		if n == 0 {
			break
		}
	}
	return syscall.Close(fd)
}

// cgroupProcsEnv is process.CgroupProcsEnv, as startGateEnv.
const cgroupProcsEnv = "SLINIT_RUNNER_CGROUP_PROCS_FD"

// takeCgroupProcs returns the descriptor of the cgroup.procs to enter right
// before the exec, or 0 when slinit moves this process itself.
func takeCgroupProcs() (int, error) {
	v, ok := os.LookupEnv(cgroupProcsEnv)
	if !ok {
		return 0, nil
	}
	os.Unsetenv(cgroupProcsEnv)
	fd, err := strconv.Atoi(v)
	if err != nil || fd < 3 {
		return 0, fmt.Errorf("%s=%q: not an inherited fd", cgroupProcsEnv, v)
	}
	syscall.CloseOnExec(fd)
	return fd, nil
}

// schedKeepOnFork takes SCHED_FLAG_RESET_ON_FORK off this thread. slinit
// leaves that to the runner under SCHED_DEADLINE, where the kernel refuses a
// thread without the flag every new one: the Go runtime starts one before
// main. Threads it needs later it starts from another one, which has the
// ordinary policy, as this one is locked (init) and has been from the start.
func schedKeepOnFork() error {
	attr, err := unix.SchedGetAttr(0, 0)
	if err != nil {
		return err
	}
	attr.Flags &^= unix.SCHED_FLAG_RESET_ON_FORK
	return unix.SchedSetAttr(0, attr, 0)
}

// setNofile makes spec, the service's rlimit-nofile, the limit it gets.
// slinit has set it on this process from outside already, but the Go
// runtime raises the soft limit to one below the hard one at startup and
// syscall.Exec puts the old one back: what slinit set in between, or
// between the runtime's reading the limit and raising it, was lost. Setting
// it from here makes the runtime forget the old one. What slinit set is
// still needed: in a user namespace of its own the runner may not raise the
// hard limit.
//
// A slinit from before 4.21.0, still running as PID 1 after an upgrade,
// passes no spec; a limit the runtime cannot have set is then slinit's.
func setNofile(spec string) error {
	var rl unix.Rlimit
	if spec == "" {
		if unix.Getrlimit(unix.RLIMIT_NOFILE, &rl) == nil && rl.Cur != rl.Max-1 {
			_ = unix.Prlimit(0, unix.RLIMIT_NOFILE, &rl, nil)
		}
		return nil
	}
	if _, err := fmt.Sscanf(spec, "%d:%d", &rl.Cur, &rl.Max); err != nil {
		return fmt.Errorf("--rlimit-nofile %q: %w", spec, err)
	}
	// Refused, the limit stays what it was, as when slinit is refused.
	if err := unix.Prlimit(0, unix.RLIMIT_NOFILE, &rl, nil); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-runner: warn: rlimit-nofile %s: %v\n", spec, err)
	}
	return nil
}

func setgroupsDenied() bool {
	b, err := os.ReadFile("/proc/self/setgroups")
	return err == nil && strings.TrimSpace(string(b)) == "deny"
}

// dropCredentials lowers the runner's UID/GID and re-raises ambient
// caps. Order is critical: PR_SET_KEEPCAPS before setresuid (else the
// kernel clears Permitted on the UID change), then setgroups (needs
// CAP_SETGID), then setresgid, then setresuid, then ambient raise.
func dropCredentials(uid, gid int, ambient []string, supp []string) error {
	// Preserve Permitted across the upcoming setresuid.
	if err := unix.Prctl(unix.PR_SET_KEEPCAPS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_KEEPCAPS: %w", err)
	}
	// Supplementary groups: install BEFORE setresgid/setresuid so we
	// still have CAP_SETGID. Always, even with none configured: the
	// runner inherits slinit's groups (root's, under PID 1), and the
	// direct path, Go's syscall.Credential, clears them too.
	gids := make([]int, 0, len(supp))
	for _, s := range supp {
		g, err := strconv.Atoi(s)
		if err != nil || g < 0 {
			return fmt.Errorf("supp-gid %q: not a non-negative integer", s)
		}
		gids = append(gids, g)
	}
	// In a user namespace that denies setgroups(2) there is nothing to
	// call it for without groups: the direct path leaves it out then.
	if err := unix.Setgroups(gids); err != nil && (len(gids) > 0 || !setgroupsDenied()) {
		return fmt.Errorf("setgroups(%v): %w", gids, err)
	}
	if gid >= 0 {
		if err := unix.Setresgid(gid, gid, gid); err != nil {
			return fmt.Errorf("setresgid(%d): %w", gid, err)
		}
	}
	if uid >= 0 {
		if err := unix.Setresuid(uid, uid, uid); err != nil {
			return fmt.Errorf("setresuid(%d): %w", uid, err)
		}
	}
	// Re-raise ambient. PR_CAP_AMBIENT_RAISE refuses caps not already
	// in Permitted+Inheritable, so we mirror them in first.
	for _, capStr := range ambient {
		capNum, err := strconv.Atoi(capStr)
		if err != nil {
			return fmt.Errorf("ambient-cap %q: %w", capStr, err)
		}
		// One that private-devices, protect-clock or the like, or
		// capability-bounding-set, took out of the bounding set: it may not
		// be made inheritable any more, and that failed the start. Left out,
		// as systemd's capability_ambient_set_apply leaves it.
		if in, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, uintptr(capNum), 0, 0, 0); droppedCaps[uintptr(capNum)] || (err == nil && in == 0) {
			warnCapLeftOut(uintptr(capNum))
			continue
		}
		// Add to inheritable (already in permitted via KEEPCAPS).
		if err := capRaiseInheritable(uintptr(capNum)); err != nil {
			return fmt.Errorf("cap %d: inheritable raise: %w", capNum, err)
		}
		if err := unix.Prctl(unix.PR_CAP_AMBIENT,
			unix.PR_CAP_AMBIENT_RAISE, uintptr(capNum), 0, 0); err != nil {
			return fmt.Errorf("cap %d: ambient raise: %w", capNum, err)
		}
	}
	return nil
}

// apparmorSecurityDir is the sysfs indicator that the AppArmor LSM is
// live on this kernel. Overridable for tests so we can exercise both
// the active-LSM and no-LSM branches without needing a chroot.
var apparmorSecurityDir = "/sys/kernel/security/apparmor"

// changeOnExec performs an AppArmor onexec transition, the same
// operation as libapparmor's aa_change_onexec(): write "exec <profile>"
// to /proc/self/attr/exec in a single write(2). The kernel applies the
// profile when this task next calls execve, which is the syscall.Exec
// immediately after this returns.
//
// Fail-closed contract: the profile switch must have real effect. On a
// kernel with the LSM framework compiled in but AppArmor NOT active
// (lsm=none or a different LSM chosen), /proc/self/attr/exec exists
// AND the write to it succeeds silently — no profile transition takes
// place and the service would run unconfined, exactly the outcome the
// operator asked to prevent. Detect AppArmor via /sys/kernel/security/
// apparmor (populated only when the LSM is active) and abort the start
// otherwise.
func changeOnExec(profile string) error {
	if _, err := os.Stat(apparmorSecurityDir); err != nil {
		return fmt.Errorf(
			"AppArmor LSM not active (no %s); "+
				"cannot switch to %q without the profile being enforced",
			apparmorSecurityDir, profile)
	}
	f, err := os.OpenFile("/proc/self/attr/exec", os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open /proc/self/attr/exec: %w", err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("exec " + profile)); err != nil {
		return fmt.Errorf("write attr/exec: %w", err)
	}
	return nil
}

func parseMempolicy(mode, nodesStr string) (uint32, []uint, error) {
	var (
		modeNum   uint32
		needNodes bool
	)
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "default":
		modeNum = unix.MPOL_DEFAULT
	case "bind":
		modeNum, needNodes = unix.MPOL_BIND, true
	case "preferred":
		if modeNum = unix.MPOL_PREFERRED; strings.TrimSpace(nodesStr) == "" {
			return modeNum, nil, nil // the node the thread runs on
		}
		needNodes = true
	case "interleave":
		modeNum, needNodes = unix.MPOL_INTERLEAVE, true
	case "preferred-many":
		modeNum, needNodes = unix.MPOL_PREFERRED_MANY, true
	case "weighted-interleave":
		modeNum, needNodes = unix.MPOL_WEIGHTED_INTERLEAVE, true
	case "local":
		modeNum = unix.MPOL_LOCAL
	default:
		return 0, nil, fmt.Errorf("unknown mode %q (expected bind|preferred|preferred-many|interleave|weighted-interleave|local|default)", mode)
	}
	nodes, err := parseNodeList(nodesStr)
	if err != nil {
		return 0, nil, err
	}
	if needNodes && len(nodes) == 0 {
		return 0, nil, fmt.Errorf("mode %q requires --numa-nodes", mode)
	}
	if !needNodes && len(nodes) > 0 {
		return 0, nil, fmt.Errorf("mode %q does not accept node list", mode)
	}
	return modeNum, nodes, nil
}

// parseNodeList accepts comma-separated single nodes and hyphen ranges,
// e.g. "0,2,4" or "0-3" or "0-1,3,5-7".
func parseNodeList(s string) ([]uint, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	seen := make(map[uint]struct{})
	var out []uint
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			rng := strings.SplitN(part, "-", 2)
			lo, err1 := strconv.ParseUint(strings.TrimSpace(rng[0]), 10, 32)
			hi, err2 := strconv.ParseUint(strings.TrimSpace(rng[1]), 10, 32)
			if err1 != nil || err2 != nil || lo > hi {
				return nil, fmt.Errorf("invalid node range %q", part)
			}
			for n := lo; n <= hi; n++ {
				if _, ok := seen[uint(n)]; !ok {
					seen[uint(n)] = struct{}{}
					out = append(out, uint(n))
				}
			}
			continue
		}
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid node %q", part)
		}
		if _, ok := seen[uint(n)]; !ok {
			seen[uint(n)] = struct{}{}
			out = append(out, uint(n))
		}
	}
	return out, nil
}

// setMempolicy invokes the raw set_mempolicy(2) syscall. Linux exposes
// the system call via SYS_SET_MEMPOLICY; we build the bitmask from the
// node list here. maxnode is "highest node index + 1" rounded up — see
// numa(7) and set_mempolicy(2) for the gnarly mask layout.
func setMempolicy(mode uint32, nodes []uint) error {
	var (
		maskPtr uintptr
		maxnode uintptr
	)
	if len(nodes) > 0 {
		highest := uint(0)
		for _, n := range nodes {
			if n > highest {
				highest = n
			}
		}
		// nodemask is an array of unsigned long. Allocate enough words
		// to cover (highest+1) bits, plus one trailing word so the
		// kernel's bounds check on maxnode passes (it requires
		// maxnode ≤ 8 * sizeof(mask) + 1).
		const bitsPerWord = 64
		words := int(highest/bitsPerWord) + 1
		mask := make([]uint64, words)
		for _, n := range nodes {
			mask[n/bitsPerWord] |= 1 << (n % bitsPerWord)
		}
		maskPtr = uintptr(unsafe.Pointer(&mask[0]))
		maxnode = uintptr(highest + 2) // +1 for inclusive, +1 to clear kernel's off-by-one
	}

	_, _, errno := syscall.Syscall(unix.SYS_SET_MEMPOLICY,
		uintptr(mode), maskPtr, maxnode)
	if errno != 0 {
		return errno
	}
	return nil
}

// applyMemoryTHP implements systemd's MemoryTHP=. Only "never" has a
// per-process effect: the kernel offers PR_SET_THP_DISABLE which
// opts this task and its descendants out of THP. "madvise" and
// "always" are accepted for config parity but leave the task at the
// system default (they are only meaningful as a system-wide policy
// under /sys/kernel/mm/transparent_hugepage/enabled).
func applyMemoryTHP(mode string) error {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "never":
		return unix.Prctl(unix.PR_SET_THP_DISABLE, 1, 0, 0, 0)
	case "madvise", "always":
		// Explicit no-op: system default carries.
		return nil
	default:
		return fmt.Errorf("unknown mode %q (expected never|madvise|always)", mode)
	}
}
