% SLINIT-RUNNER 8 "2026-07-20" "slinit" "Sunlight Linux"

## NAME

slinit-runner - exec helper that applies per-service post-fork setup
(sandbox, seccomp, capabilities, NUMA, AppArmor) before running a
service

## SYNOPSIS

**slinit-runner** [*setup-options*] **\--** *COMMAND* [*ARGS*...]

## DESCRIPTION

**slinit-runner** is a small `execve`-style helper invoked by
**slinit**(8) when a service description sets any option that must be
applied to the *calling* process rather than to the parent. Examples:

- **mlockall**(2), **set_mempolicy**(2) — affect the caller's own
  memory policy, so slinit cannot apply them to a fork()ed child from
  the parent side.
- Filesystem sandbox mounts (**private-tmp**, **protect-system**,
  bind-paths, tmpfs-paths, …) — require the child's own mount
  namespace and must be set up before **execve**.
- Seccomp filters, capability sets, ambient caps, **PR_SET_NO_NEW_PRIVS**,
  **PR_CAPBSET_DROP** — attach to the current task and are inherited
  through **execve**.
- AppArmor `aa_change_onexec` — kernel binds the profile transition
  to the task that performs the exec.

The helper:

1. Parses the flags below.
2. Applies each active setup step in a fixed order: NUMA policy,
   memory locking and THP policy → joining a network or IPC namespace
   without a mount namespace of its own (**\--\*-namespace-join**) →
   the API file systems of a chroot jail (**\--mount-api-vfs**) or a
   PID namespace's */proc* (**\--private-pids**) → sandbox mounts →
   other process attributes (coredump filter, timer slack, KSM,
   SIGPIPE, personality) → the **restrict-\*** / **protect-\***
   hardening filters → the **\--debug** stop → **\--chroot** →
   capability bounding set → run-as UID/GID drop with ambient caps
   restored → session keyring → working directory (**\--chdir**) →
   **PR_SET_NO_NEW_PRIVS** → securebits → SMACK label → SELinux `exec`
   context → AppArmor `exec` profile → *LISTEN_PID* → the
   **io-uring-filter** filters → the **system-call-filter** seccomp
   filter, then the late resource limits (**\--rlimit-late**).
3. Replaces itself with *COMMAND* via **execve**(2).

After **execve**(2) the running process is the real service binary,
not slinit-runner — its PID matches what **slinitctl status** reports
and signals reach the right place.

slinit-runner is not intended for direct human use; the daemon
synthesises invocations from the corresponding keys in
**slinit-service**(5). Most flags are named after their key, but not
all (for example **\--tmpfs-path** carries **temporary-filesystem**,
and **\--syscall-filter** carries **system-call-filter**).

## OPTIONS


**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

### NUMA & memory locking

**\--mlockall**=*N*
:   Bitmask passed to **mlockall**(2). The flag values follow
    **<sys/mman.h>**: **MCL_CURRENT**=1, **MCL_FUTURE**=2,
    **MCL_ONFAULT**=4. The slinit daemon translates the symbolic
    config keywords (*current*, *future*, *both*, *onfault*) into the
    numeric mask before invoking the helper.

    The runner raises **RLIMIT_MEMLOCK** to unlimited before the call,
    unless **\--keep-memlock** is given.

    The runner's own lock ends at **execve**(2), so it also preloads
    *libslinit-mlock.so* into *COMMAND* (**LD_PRELOAD**, plus
    **SLINIT_MLOCKALL**=*N* and **SLINIT_MLOCKALL_PID**=*its PID*); the
    library calls **mlockall**(2) in that process before *main*, and in
    every program the process later execs into. It refuses (exit 2)
    when the library is not found beside the runner, in
    *\<prefix\>/lib/slinit/*, */usr/lib/slinit*, */usr/local/lib/slinit*
    or */lib/slinit*, is writable by group or others or (when run as
    root) not owned by root, is not visible after the sandbox setup, or
    when *COMMAND* (or a script's interpreter) is not a dynamically
    linked ELF of the library's class and machine, is setuid/setgid,
    or has file capabilities — every case in which the loader would
    run the program unlocked with only a warning.

**\--keep-memlock** (since 3.9.0)
:   With **\--mlockall**, leave **RLIMIT_MEMLOCK** as it is instead of
    raising it to unlimited. slinit passes it when the service sets
    **rlimit-memlock**, which it has already applied to this process.

**\--mempolicy**=*MODE*
:   NUMA memory allocation mode for **set_mempolicy**(2). One of
    **bind**, **preferred**, **preferred-many**, **interleave**,
    **weighted-interleave**, **local**, **default**.

**\--numa-nodes**=*LIST*
:   Node mask for every mode but *local* and *default*. Accepts
    comma-separated singles and hyphen ranges (e.g. *0-3* or
    *0,2,4*). Rejected for *local* and *default*.

### Debugging

**\--debug**
:   Raise **SIGSTOP** before **execve** so a debugger can attach.
    Resume with **SIGCONT**. Intended for developer use only.

### Filesystem sandbox

**\--private-tmp**
:   Mount a fresh **tmpfs** at `/tmp` and `/var/tmp`. Mirrors systemd
    **PrivateTmp=**.

**\--protect-system**=*MODE*
:   Remount system paths, and the mounts below them, read-only.
    *MODE* is one of **yes**,
    **full**, or **strict**. Mirrors systemd **ProtectSystem=**.

**\--protect-home**=*MODE*
:   Hide `/home`, `/root`, `/run/user`. *MODE* is one of **yes**,
    **read-only**, or **tmpfs**. Mirrors systemd **ProtectHome=**.

**\--protect-proc**=*MODE*
:   `/proc` **hidepid=** mode. *MODE* is one of **noaccess**,
    **invisible**, or **ptraceable**. Mirrors systemd **ProtectProc=**.

**\--proc-subset**=*MODE*
:   `/proc` **subset=** filter. Currently supports **pid**. Mirrors
    systemd **ProcSubset=**.

**\--read-only-path**=*PATH*
:   Bind-mount *PATH* read-only over itself, with every mount below
    it. Repeatable.

**\--read-write-path**=*PATH*
:   Keep *PATH* writable even when **\--protect-system**=full/strict
    would make it read-only. Repeatable.

**\--service-dir**=*DEPTH*:*PATH* (since 4.15.0)
:   One of the directories slinit made for the service
    (**runtime-directory**, **state-directory**, **cache-directory**,
    **logs-directory**), which **\--protect-system** leaves writable.
    *DEPTH* counts the components of *PATH* below its base (`/var/lib`,
    `/var/cache`, ...): those are the service's own, and the runner
    opens each of them by descriptor without following a symlink, so a
    link the service left there is not followed. Two links are: one on
    the path of the base itself (`/var/run` -> `/run`), and an admin's
    link made directly in the base for a directory that is not the
    last component (`ln -s /data/foo /var/lib/foo` for
    `/var/lib/foo/bar`), when only root (or slinit's own user) can
    write the base and owns the link, as systemd follows it. slinit
    passes the option; it is not meant to be given by hand. Repeatable.

**\--inaccessible-path**=*PATH*
:   Hide *PATH* behind an empty inaccessible mount. Repeatable.

**\--bind-path**=*SRC*:*DST*
:   Writable bind-mount *SRC* onto *DST*. Repeatable.

**\--bind-ro-path**=*SRC*:*DST*
:   Read-only bind-mount *SRC* onto *DST*. Repeatable.

**\--tmpfs-path**=*PATH*[:*OPTIONS*]
:   Mount a fresh **tmpfs** at *PATH*. *OPTIONS* is a comma-separated
    `mount(8)`-style list (e.g. `size=64M,mode=0700`). Repeatable.

**\--private-devices** (since 4.1.0)
:   Mount a */dev* holding pseudo devices only (*null*, *zero*, *full*,
    *random*, *urandom*, *tty*), no physical device. Mirrors systemd
    **PrivateDevices=**; slinit passes it for **private-devices**.

**\--no-exec-path**=*PATH* (since 4.6.0)
:   Mount *PATH* with **noexec**: its files may not be executed.
    Repeatable. Mirrors systemd **NoExecPaths=**.

**\--exec-path**=*PATH* (since 4.6.0)
:   Keep *PATH* executable below a **\--no-exec-path**. Repeatable.
    Mirrors systemd **ExecPaths=**.

**\--network-namespace-path**=*PATH* (since 4.6.0)
:   Join the network namespace *PATH* names (*/proc/PID/ns/net*, or a
    bind mount of one such as `ip netns add` makes under */run/netns*),
    and remount */sys* so it shows that namespace's interfaces. A path
    that is not a network namespace fails the start. Mirrors systemd
    **NetworkNamespacePath=**.

**\--ipc-namespace-path**=*PATH* (since 4.6.0)
:   Join the IPC namespace *PATH* names and, where it can, mount that
    namespace's POSIX message queues at */dev/mqueue*. Mirrors systemd
    **IPCNamespacePath=**.

**\--network-namespace-join**=*PATH*, **\--ipc-namespace-join**=*PATH* (since 4.6.0)
:   Join the namespace and mount nothing. slinit passes these instead
    of the two above when the command has no mount namespace of its own
    (a `+`-prefixed command, which lifts the sandbox), so no mount
    could stay private to it.

**\--private-mounts** (since 4.15.0)
:   The runner was cloned into a mount namespace of its own: make */*
    a slave (**MS_SLAVE**|**MS_REC**), so nothing mounted in the
    namespace reaches the host's, then shared again inside it, as
    systemd's **PrivateMounts=** does with **MountFlags=** unset. Done
    first, before any other mount. slinit passes it whenever the
    service has a mount namespace (**namespace-mount**, or one implied
    by the sandbox and hardening settings), never without one. Without
    *CAP_SYS_ADMIN* over the namespace the remount is refused; the runner
    then goes on only if */proc/self/mountinfo* shows no mount still
    shared (the kernel makes them slaves for a new user namespace), and
    the namespace stays slave.

**\--private-credentials**=*DIR*|*none* (since 4.23.0)
:   Cover */run/credentials* with an empty read-only tmpfs that holds
    only *DIR*, the service's own directory in it, or with one that
    cannot be entered. Done after **\--private-mounts** and the private
    */proc* and before the sandbox, whose settings apply on top; slinit passes it together with
    **\--private-mounts**. With **\--chroot**, the jail's
    */run/credentials* is covered too when it is the same directory.
    Nothing is done where the directory does not exist, or where a path of
    the sandbox other than an **\--inaccessible-path** lies below it, links
    followed, and is not *DIR* or below it. Refused by the kernel under
    **\--user-namespace**, it is a warning.

**\--user-namespace** (since 4.21.0)
:   Say that slinit cloned the runner into a user namespace made for the
    service; slinit passes it with **namespace-user** and
    **private-users**. It makes nothing.
    An owner the namespace does not map is then nobody's in particular,
    and not, as in a container slinit itself runs in, the host's root: a
    symbolic link of such an owner, or in such an owner's directory, on
    the way to a path of the sandbox fails the start. And before Linux
    5.12 a mount the runner may not reach is left as it is only where
    the mode of the directory in the way keeps the service out too.

**\--loopback-up** (since 4.15.0)
:   The runner was cloned into a network namespace of its own: bring
    its *lo* up (**SIOCSIFFLAGS**), as systemd's **loopback_setup**
    does for **PrivateNetwork=**. A failure is printed and the service
    starts anyway, as under systemd. slinit passes it for
    **namespace-net**, never for a joined namespace.

**\--private-mounts-optional** (since 4.24.0)
:   With **\--private-mounts**: where the namespace's mounts cannot be
    kept off the host, as in a container that allows no mount, print the
    reason, ignore **\--private-sys**, **\--private-mqueue** and
    **\--private-credentials**, and start the service; credentials that
    cannot be hidden are no error either. slinit passes it when only
    **namespace-net** or **namespace-ipc** brought the mount namespace.

**\--private-sys** (since 4.24.0)
:   Replace */sys* with a sysfs of the network namespace the runner was
    cloned into, the mounts below the old one bound into it; one that was
    read-only stays so. Before the other mounts of the sandbox and the
    hardening, and before **\--mount-api-vfs** binds */sys* into a jail.
    Where it cannot be mounted the reason is printed and the service
    starts with the */sys* there is. Needs **\--private-mounts**. slinit
    passes it for **namespace-net**.

**\--private-mqueue** (since 4.24.0)
:   Mount the POSIX message queues of the IPC namespace the runner was
    cloned into at */dev/mqueue*, where that directory exists. A failure
    is printed, as above. Needs **\--private-mounts**. slinit passes it
    for **namespace-ipc**.

**\--private-pids** (since 4.10.0)
:   Mount a */proc* of the PID namespace the runner was cloned into,
    in a mount namespace of its own. slinit passes it for
    **private-pids** when the service has no **chroot**.

**\--chroot**=*DIR* (since 4.0.3)
:   Enter *DIR* with **chroot**(2) after the sandbox and hardening
    setup and before the credential drop, then change to */* inside it.
    slinit leaves the chroot to the runner because a chroot at fork
    would make the kernel look the runner itself up inside the jail.
    Refused together with the filesystem sandbox, the
    **protect-kernel-\***, **protect-control-groups** and
    **protect-hostname** mounts (they would apply to the host, not the
    jail) and with an AppArmor, SELinux or SMACK label.

**\--mount-api-vfs** (since 4.10.0)
:   With **\--chroot**: mount */proc*, */dev*, */sys* and a private
    */run* inside the jail, in a mount namespace of its own. slinit
    passes it for **mount-api-vfs**, and for **private-pids** on a
    chrooted service. Mirrors systemd **MountAPIVFS=**.

**\--chdir**=*DIR* (since 4.0.3)
:   The service's working directory (**working-dir**), entered after
    the credential drop, as the service's user and inside the jail
    with **\--chroot**: a directory that user cannot enter fails the
    start.

### Seccomp

**\--syscall-action**=*ACTION*
:   Default action for non-allowed syscalls. One of **kill**, **log**,
    **trap**, `errno-`*NAME*, or `errno-`*NUMBER*.

**\--syscall-filter**=*ITEM*
:   Add a seccomp filter item: a syscall name, an **@**-prefixed
    group — systemd's, e.g. `@system-service`, `@privileged`,
    `@debug` — or **~**-prefixed drop item as the first entry to
    switch the list from allowlist to denylist. Repeatable. The filter
    is installed after every other step, right before the exec, and an
    allowlist always admits *@default*.

**\--syscall-arch**=*ARCH*
:   Additional accepted architecture for the seccomp filter (e.g.
    `native`, `x86-64`, `x86`, `arm64`, `arm`, `riscv64`). Repeatable.

**\--syscall-log**=*ITEM*
:   Add a syscall (or **@**-group) that is always logged via
    **SECCOMP_RET_LOG**, regardless of the allow/deny decision.
    Repeatable.

**\--io-uring-filter**=*ASSIGNMENT* (since 3.18.0)
:   One **io-uring-filter** assignment: io_uring operation names, with
    a leading **~** to deny them instead of allowing them. Repeatable.
    Registered before the **system-call-filter**, which may refuse the
    **io_uring_register**(2) call that registering needs.

### Restrict/Protect hardening cluster

Each flag below is a bool. Actives are combined into a deny-mode
seccomp filter plus a small set of mount operations applied before
**execve**.

**\--protect-kernel-tunables**
:   Block writes to `/proc/sys`, `/sys` and the other kernel knobs in
    `/proc`, hide `/proc/kallsyms` and `/proc/kcore`, and block the
    `iopl`/`ioperm`/`swapon` syscalls. Mirrors systemd
    **ProtectKernelTunables=**.

**\--protect-kernel-modules**
:   Block **init_module**(2) / **finit_module**(2) /
    **delete_module**(2), hide `/usr/lib/modules` and drop
    *CAP_SYS_MODULE* from the bounding set. Mirrors
    **ProtectKernelModules=**.

**\--protect-kernel-logs**
:   Block **syslog**(2), hide `/dev/kmsg` and `/proc/kmsg`, and drop
    *CAP_SYSLOG* from the bounding set. Mirrors **ProtectKernelLogs=**.

**\--protect-clock**
:   Block **clock_settime**(2) / **adjtime**(3) /
    **settimeofday**(2) / **adjtimex**(2) and drop *CAP_SYS_TIME* and
    *CAP_WAKE_ALARM* from the bounding set. Mirrors **ProtectClock=**
    but for its read-only RTC devices.

**\--protect-control-groups**
:   Remount `/sys/fs/cgroup` read-only. Mirrors
    **ProtectControlGroups=**.

**\--pressure-path**=*FILE* (since 4.7.0)
:   A PSI file of the service's cgroup that **\--protect-control-groups**
    leaves writable, so the service can write its trigger into it.
    Repeatable. slinit passes the files **memory-pressure-export**,
    **cpu-pressure-export** and **io-pressure-export** hand to the
    service.

**\--protect-hostname**
:   Block **sethostname**(2) / **setdomainname**(2) and remount
    `/proc/sys/kernel/hostname` and `/proc/sys/kernel/domainname`
    read-only. Mirrors
    **ProtectHostname=**.

**\--lock-personality**
:   Kill on **personality**(2) unless it queries (0xffffffff) or sets
    the current personality. Mirrors **LockPersonality=**.

**\--restrict-realtime**
:   Block **sched_setscheduler**(2) with *SCHED_FIFO*/*RR*/*DEADLINE*
    + blanket-deny **sched_setattr**(2). Mirrors **RestrictRealtime=**.

**\--restrict-namespaces**
:   Block **unshare**(2)/**setns**(2)/**clone**(2) with any *CLONE_NEW\**
    flag + blanket-deny **clone3**(2). Mirrors **RestrictNamespaces=**.

**\--restrict-namespaces-allow**=*MASK* (since 4.15.0)
:   With **\--restrict-namespaces**: the *CLONE_NEW\** flags of the
    namespace types still allowed, as a decimal number. Without it,
    or 0, no type is allowed.

**\--restrict-suidsgid**
:   Block **chmod**(2)/**fchmod**(2)/**fchmodat**(2) with *S_ISUID* or
    *S_ISGID* in the mode. Mirrors **RestrictSUIDSGID=**.

**\--restrict-file-systems**
:   Blanket-deny the mount syscall family
    (**mount**(2)/**umount2**(2)/**fsopen**(2)/**fsconfig**(2)/
    **fsmount**(2)/**fspick**(2)/**move_mount**(2)/**open_tree**(2)).
    Systemd's fstype allow-list variant requires BPF-LSM.

**\--restrict-address-families-enable** + **\--restrict-address-family**=*AF*
:   Allow-list for **socket**(2)/**socketpair**(2). Repeat
    **\--restrict-address-family** to add more; empty list denies
    every socket call. AF names case-insensitive with or without
    *AF_* prefix, or numeric.

**\--memory-deny-write-execute**
:   **prctl**(2) *PR_SET_MDWE* with *PR_MDWE_REFUSE_EXEC_GAIN*.
    Kernel 6.3+; fail-close on older kernels. On x86-64 also a seccomp
    filter that refuses **shmat**(2) with *SHM_EXEC*.

### LSM domain transitions

**\--apparmor**=*profile*
:   AppArmor profile to transition into on the upcoming exec (writes
    `exec profile` to `/proc/self/attr/exec`). The kernel binds the
    transition to the task that performs the exec, which is why this
    must happen in the child, not in the parent. Fails closed if
    `/sys/kernel/security/apparmor` is absent.

**\--selinux-context**=*context*
:   SELinux security context to transition into (writes to
    `/proc/self/attr/exec`). Fails closed on missing `/sys/fs/selinux`.

**\--smack-label**=*label*
:   SMACK label applied to the calling task (writes to
    `/proc/self/attr/current`, immediate not exec-transition, but
    survives execve). Fails closed on missing `/sys/fs/smackfs`.

### TTY setup

**slinit-runner** has no TTY options. The **tty-path**, **tty-columns**,
**tty-rows**, **tty-vhangup**, **tty-vt-disallocate** and **tty-reset**
service directives are applied by **slinit**(8) itself while it
prepares the child, before the runner (or the service command) is
executed; see **slinit-service**(5).

### Other process attributes

**\--coredump-filter**=*mask*
:   Write to `/proc/self/coredump_filter` (inherited across
    fork+exec).

**\--timer-slack-nsec**=*N*
:   **prctl**(2) *PR_SET_TIMERSLACK*.

**\--memory-ksm**
:   **prctl**(2) *PR_SET_MEMORY_MERGE*. Kernel 6.4+.

**\--ignore-sigpipe** / **\--no-ignore-sigpipe**
:   Install *SIG_IGN* for SIGPIPE (systemd default) / restore
    inherited SIG_DFL.

**\--personality**=*x86-64*|*x86*|*arm*|*arm64*|*linux32*
:   **personality**(2) domain. Bare numeric also accepted.

**\--memory-thp**=*never*|*madvise*|*always*
:   Transparent Huge Page policy (systemd *MemoryTHP=*). Only *never*
    has a per-process effect (**PR_SET_THP_DISABLE**); *madvise* and
    *always* leave the system default in place.

**\--keyring-mode**=*private*|*shared* (since 4.1.0)
:   Give the service a new session keyring (*private*), or a new one
    linked to the service user's keyring (*shared*). Applied after the
    credential drop, so the keyring belongs to the service's user.
    Mirrors systemd **KeyringMode=**.

**\--listen-pid** (since 4.0.3)
:   Export *LISTEN_PID*=*its own PID* before **execve**, and
    *LISTEN_PIDFDID* where the kernel has pidfs. Only the runner knows
    the PID the service will run as, so slinit passes this for a
    socket-activated service instead of setting the variable itself;
    **sd_listen_fds**(3) ignores *LISTEN_FDS* without it.

**\--rlimit-late**=*RESOURCE*:*SOFT*:*HARD* (since 4.0.3)
:   Numeric resource and limits to set with **setrlimit**(2) as the
    very last step, after the seccomp filters are compiled: the Go
    runtime cannot reserve address space under a low limit. slinit
    passes **rlimit-as**, **rlimit-data**, **rlimit-nproc** and, since
    4.21.0, **rlimit-stack** this way: the kernel undoes a stack limit set
    on a process from outside during its **execve**.
    A hard limit that has to be raised is raised before the switch to
    the service's user; where that is refused, the nearest limit the
    kernel allows is set, with a warning (since 4.21.0). Repeatable.

**\--sched-keep-on-fork** (since 4.24.0)
:   Take **SCHED_FLAG_RESET_ON_FORK** off the scheduling policy slinit has
    set on the runner. slinit passes it for **sched-policy** = *deadline*
    with **sched-reset-on-fork** = *no*: the kernel lets a process without
    the flag start no thread, and the runner needs some of its own first.

**\--rlimit-nofile**=*SOFT*:*HARD* (since 4.21.0)
:   The limit of open files the service gets. slinit sets it on the
    runner from outside as well, but the Go runtime changes the soft
    limit for itself at startup and puts the old one back at
    **execve**, unless the process itself sets one. A limit the kernel
    refuses is a warning.

### Credentials & capabilities

The runner stays root through the setup phase because mount and
seccomp operations require **CAP_SYS_ADMIN**, then drops to the
requested UID/GID just before exec. Ambient caps are restored after
the UID change via **PR_SET_KEEPCAPS** + per-cap
**PR_CAP_AMBIENT_RAISE**, because the kernel clears the ambient set
on UID change otherwise.

**\--run-as-uid**=*UID*
:   Drop to *UID* just before **execve**. **-1** disables the drop.

**\--run-as-gid**=*GID*
:   Drop to *GID* just before **execve**. **-1** disables the drop.

**\--supp-gid**=*GID*
:   Supplementary group to install before the UID/GID drop.
    Repeatable. Requires **\--run-as-uid** / **\--run-as-gid**.

**\--ambient-cap**=*NUM*
:   Capability number to raise in the ambient set after the run-as
    drop (see **capabilities**(7)). Repeatable.

**\--bounding-cap**=*NUM*
:   Capability number to retain in **CapBnd**; every other capability
    is dropped via **PR_CAPBSET_DROP**. Repeatable. When any
    **\--bounding-cap** is passed the runner switches to positive-list
    mode — only the listed caps survive.

**\--bounding-set-empty**
:   Drop every capability from **CapBnd** (*capability-bounding-set =
    none*). Without it and without **\--bounding-cap** the bounding set
    is left alone; with **\--bounding-cap** as well the runner refuses
    to start the service. (since 4.15.0)

A capability dropped from **CapBnd**, by these options or by a
**\--protect-\*** one, leaves the inheritable and ambient sets too
(since 4.22.0).

### Prctl

**\--no-new-privs**
:   Set **PR_SET_NO_NEW_PRIVS** before **execve**. Once set, the
    kernel refuses to grant new privileges via setuid, capabilities,
    or file-capabilities for the process and every subsequent
    execve. Mirrors dinit's *options=no-new-privs*.

**\--securebits**=*MASK*
:   **PR_SET_SECUREBITS** bitmask applied before **execve**. **-1**
    (the default) leaves the securebits untouched.

### Exec

**\--argv0**=*NAME*
:   Present *NAME* as *argv[0]* to the executed command instead of
    the first word of *COMMAND*.

## EXIT STATUS

**slinit-runner** does not normally return: on success it is replaced
by the target program. Failures of the helper itself produce:

**2**
:   Bad command line, unknown mode/action, **execve**(2) of *COMMAND*
    failed, or a required syscall
    (**set_mempolicy**, **mlockall**, **mount**, **seccomp**,
    **prctl**, **setresuid**, …) failed. Typical causes: missing
    **CAP_SYS_ADMIN** / **CAP_IPC_LOCK** / **CAP_SYS_NICE**, invalid
    mount target, unknown seccomp group, invalid AppArmor profile.

If **execve**(2) fails after the syscalls succeeded the locked
memory and mount state are released when the helper exits.

## SEE ALSO

**slinit**(8), **slinit-service**(5),
**capabilities**(7), **seccomp**(2), **prctl**(2),
**mount**(2), **mlockall**(2), **set_mempolicy**(2), **numa**(7)

## AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
