% SLINIT-RUNNER(8) slinit | Sunlight Linux
% Ionut Nechita
% 2026-07-20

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
2. Applies each active setup step in a fixed order: memory locking,
   NUMA and THP policy → sandbox mounts → the **system-call-filter**
   seccomp filter → other process attributes (coredump filter, timer
   slack, KSM, SIGPIPE, personality) → the **restrict-\*** /
   **protect-\*** hardening filters → the **--debug** stop →
   capability bounding set → run-as UID/GID drop with ambient caps
   restored → **PR_SET_NO_NEW_PRIVS** → securebits → SMACK label →
   SELinux `exec` context → AppArmor `exec` profile.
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

### AppArmor & debugging

**\--apparmor**=*PROFILE*
:   AppArmor profile to transition into on the upcoming **execve**.
    slinit-runner writes `exec` *PROFILE* to `/proc/self/attr/exec`
    just before exec; the kernel binds the transition to the task
    that performs the exec, which is why this must happen in the
    child, not in the parent. Requires the AppArmor LSM to be active.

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

**\--inaccessible-path**=*PATH*
:   Hide *PATH* behind an empty inaccessible mount. Repeatable.

**\--bind-path**=*SRC*:*DST*
:   Writable bind-mount *SRC* onto *DST*. Repeatable.

**\--bind-ro-path**=*SRC*:*DST*
:   Read-only bind-mount *SRC* onto *DST*. Repeatable.

**\--tmpfs-path**=*PATH*[:*OPTIONS*]
:   Mount a fresh **tmpfs** at *PATH*. *OPTIONS* is a comma-separated
    `mount(8)`-style list (e.g. `size=64M,mode=0700`). Repeatable.

**\--user-namespace** (since 4.0.7)
:   Say that slinit cloned the runner into a user namespace made for the
    service; slinit passes it with **namespace-user**. It makes nothing.
    An owner the namespace does not map is then nobody's in particular,
    and not, as in a container slinit itself runs in, the host's root: a
    symbolic link of such an owner, or in such an owner's directory, on
    the way to a path of the sandbox fails the start. And before Linux
    5.12 a mount the runner may not reach is left as it is only where
    the mode of the directory in the way keeps the service out too.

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
    `native`, `x86-64`, `x86`, `arm64`, `arm`). Repeatable.

**\--syscall-log**=*ITEM*
:   Add a syscall (or **@**-group) that is always logged via
    **SECCOMP_RET_LOG**, regardless of the allow/deny decision.
    Repeatable.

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
    `exec profile` to `/proc/self/attr/exec`). Fails closed if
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

A capability dropped from **CapBnd**, by this option or by a
**\--protect-\*** one, leaves the inheritable and ambient sets too.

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
