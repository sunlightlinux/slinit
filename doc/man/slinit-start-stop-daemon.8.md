% SLINIT-START-STOP-DAEMON 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-start-stop-daemon - start or stop system daemons (OpenRC-compatible)

# SYNOPSIS

**slinit-start-stop-daemon** [*OPTIONS*] {**--start** | **--stop** | **--status** | **--signal** *SIG*} [**--** *ARGS*...]

# DESCRIPTION

**slinit-start-stop-daemon** is a drop-in replacement for the OpenRC and
Debian **start-stop-daemon**(8) utility. It exists so that ported
**/etc/init.d** scripts — which typically hard-code
`start-stop-daemon --start --exec …` and `start-stop-daemon --stop
--pidfile …` — keep working under **slinit**(8) without rewrite.

The tool is standalone. It performs no coordination with the running
**slinit** daemon; it only forks the requested process (for **--start**)
or signals matching processes (for **--stop** and **--status**). For
production services, define a real slinit service description under
**/etc/slinit.d** instead — that gives you supervision, dependencies,
restart, and hardening.

# MODES

**-S**, **--start**
:   Fork the requested binary. Refuses to start if a matching process
    is already running (see **PROCESS MATCHING** below). Without
    **--background** the tool waits for the child and exits with the
    child's exit status.

**-K**, **--stop**
:   Send a signal to every matching process, optionally following an
    escalation schedule, which runs for all of them at the same time
    (since 4.24.0; before, for one after the other).

**--status**
:   Query whether a matching process is running. Prints matched PIDs
    on stdout (unless **--quiet**) and exits **0** if any were found;
    see **EXIT STATUS** for the other outcomes.

**--signal** *SIG* without a mode (since 4.22.0)
:   As in OpenRC, for a reload: send *SIG* to every matching process and
    return at once, with **0**, or **1** if no process matched. The
    pidfile is left. With **--retry** the schedule is run.

# PROCESS MATCHING

At least one of **--exec**, **--pidfile**, or **--name** must be given.
When multiple are provided, a process must satisfy **all** of them.

A process of another PID namespace, such as a container's seen from its
host, matches only if the **--pidfile** names it, as in OpenRC (since
4.24.0; before, one that runs the same path or name was taken for the
daemon).

**-x**, **--exec** *PATH*
:   Match processes whose **/proc/PID/exe** is the same file as *PATH*
    (device and inode, as Debian compares them), so any spelling of
    the path matches (and another file of that path, in a container or a
    chroot, does not): on a merged-/usr system **/usr/sbin/foo** finds
    a daemon the kernel reports as **/usr/bin/foo**. A process still
    running a *PATH* since replaced or removed (the link then reads
    "*PATH* (deleted)") is matched by the path string instead. When
    *PATH* is itself a symlink (a busybox applet such as
    **/usr/sbin/crond** -> **/bin/busybox**) only its directory is
    resolved and the name compared, as OpenRC does: the link's target
    is the multi-call binary every applet runs.

    The process that a **--pidfile** names also matches if it is an
    interpreter whose script argument is *PATH*, if it runs the
    multi-call binary with the applet's name as its argv[0], or, where
    **/proc/PID/exe** may not be read (a daemon run as another user,
    without **CAP_SYS_PTRACE**, as root in a container), if its argv[0]
    is *PATH*, or the file of the same name that *PATH* is a link to,
    or, when the daemon wrote a title there, the title begins
    with *PATH* or the kernel task name is that of *PATH* (since
    4.24.0). Without a **--pidfile** only the executable
    counts, as any user's process can choose its arguments; for a script
    give **--interpreted**. Processes that may be the daemon by those
    signs, but whose executable may not be read, are left out, and a
    warning names the first ten; the exit status does not change.

    Also names the binary to spawn on **--start**. A name without a
    directory is looked for in **PATH**, for matching too (since
    4.24.0).

**-p**, **--pidfile** *PATH*
:   Read PID from *PATH*. When set on **--start**, combine with
    **--make-pidfile** to write it after fork. Empty/malformed files
    are treated as "not running".

    Whoever can write the pidfile chooses what gets signalled, so, as
    in Debian's start-stop-daemon, a world-writable pidfile is refused,
    and when **--pidfile** is the only match criterion so is one owned
    by a user other than root or the caller, or writable by another
    group, or one reached through a symbolic link that another user
    owns or that is in a directory another user can write (since
    4.22.0). Add **--exec**, **--name** or **--user** to match a
    daemon-owned pidfile. A pidfile naming PID 1, this process or its
    parent never matches; nor do those processes in a **/proc** scan.

**-n**, **--name** *NAME*
:   Match against **/proc/PID/comm** (the kernel task name, truncated
    to 15 bytes). A longer *NAME* is matched on its first 15 bytes,
    the part the kernel keeps, with a warning on stderr (as dpkg's
    start-stop-daemon warns); use **--exec** to match exactly. With
    **--interpreted**, the script name is compared whole.

**-u**, **--user** *USER*[:*GROUP*]
:   Match processes owned by *USER* (name or uid). On **--start** this
    also sets the child credentials, *GROUP* included, unless
    **--chuid** is given. The group plays no part in matching.

# START-ONLY OPTIONS

**-a**, **--startas** *PATH*
:   Use *PATH* as the binary to execute, keeping **--exec** as the
    argv[0] presented to the child (Debian convention).

**-c**, **--chuid** *USER*[:*GROUP*]
:   Set the child user (and optionally group). Overrides **--user**
    for credential selection. *USER* may be a name or a numeric uid;
    without *GROUP* the child takes the user's passwd group. As
    OpenRC and Debian do with **initgroups**(3), the child gets the
    supplementary groups of *USER*, plus its group; a uid with no
    passwd entry gets that group alone, never the caller's groups.

**-g**, **--group** *GROUP*
:   Set the child's primary group. Given without a user (no
    **--chuid** or **--user**), only the group changes and the
    supplementary groups are inherited from the caller, as in OpenRC
    and Debian.

**-d**, **--chdir** *DIR*
:   Change to *DIR* before **exec**(2).

**-r**, **--chroot** *DIR*
:   Chroot into *DIR* before **exec**(2). Requires **CAP_SYS_CHROOT**.

**-b**, **--background**
:   Fork the child into a new session (**setsid**(2)) and return
    immediately. The parent reaps the child asynchronously so the
    caller sees no zombie.

**-m**, **--make-pidfile**
:   After the child starts, write its PID to the path from
    **--pidfile**. A no-op without **--pidfile**.

**-N**, **--nicelevel** *N*
:   **setpriority**(2) applied post-fork.

**--nicelevel**, **--oom-score-adj**, **--ionice** and **--scheduler**
are applied by the parent to the child's PID right after the fork, on a
best-effort basis: a failure is reported only with **--verbose** and
does not stop the start.

**--oom-score-adj** *N*
:   Write /proc/*PID*/oom_score_adj. Value range **-1000** to **1000**.

**-k**, **--umask** *OCT*
:   Set the process umask (octal). Default **022** as in OpenRC,
    plus what the caller's umask takes away beyond that: one of **077**
    stays (since 4.24.0; before, that of the caller).

**-0**, **--stdin** *PATH*
:   Redirect stdin from *PATH*.

**-1**, **--stdout** *PATH*
:   Redirect stdout to *PATH* (append mode).

**-2**, **--stderr** *PATH*
:   Redirect stderr to *PATH* (append mode).

**-e**, **--env** *KEY*=*VAL*
:   Append an environment entry. Repeatable.

    The rest of the daemon's environment is the caller's, as OpenRC
    passes it on (since 4.24.0): without **RC_\***, **SSD_\***,
    **EINFO_\*** and **SVCNAME**, and with the **HOME** and **USER** of
    the user given with **--user** or **--chuid**.

**-I**, **--ionice** *CLASS*[:*LEVEL*]
:   Set **ioprio_set**(2). *CLASS* is one of **rt**/**realtime** (1),
    **be**/**best-effort** (2), **idle** (3) or **none** (0, since
    4.24.0). *LEVEL* is 0-7.

**-w**, **--wait** *MS*
:   Sleep *MS* milliseconds after starting the child (readiness fudge).
    With **--background**, exit **4** if the child is gone by then, as
    OpenRC fails (since 4.22.0; before, it was not looked at).
    Also sets the timeout for **--notify readiness=pidfile**.

# HARDENING (RUNNER-WRAPPED)

The following flags require **slinit-runner**(8) on **PATH** or next to
the **slinit-start-stop-daemon** binary. They are applied inside the
child before **exec**(2) — a peer task cannot set them from outside.

**--capabilities** *LIST*
:   Comma- or space-separated list of capabilities to raise in the
    ambient set (and retain in the bounding set). Accepts kernel names
    (**cap_net_bind_service**, **cap_sys_admin**, …) or numeric bits.
    **^cap_net_bind_service**, as OpenRC scripts write it
    (**cap_iab**(3)), raises the capability and leaves the bounding set
    alone (since 4.24.0).

**--secbits** *BITS*
:   **PR_SET_SECUREBITS** bitmask. Names (**keep_caps**,
    **no_setuid_fixup**, **noroot**, …) are parsed via
    **pkg/process.ParseSecurebits**.

**--no-new-privs**
:   Set **PR_SET_NO_NEW_PRIVS**(2) before **exec**(2).

# REAL-TIME SCHEDULING

**--scheduler** *POLICY*
:   Apply **sched_setattr**(2) on the child. *POLICY* is one of
    **other**/**normal** (0), **fifo** (1), **rr** (2), **batch** (3),
    **idle** (5), by name or, since 4.24.0, by number.

**--scheduler-priority** *N*
:   Priority for **fifo** and **rr** policies (1-99, default 1; before
    4.24.0 the policy was not applied without one). Ignored by other
    policies.

# LOGGING & READINESS

**-3**, **--stdout-logger** *CMD*
:   Pipe the child's stdout to *CMD*'s stdin. *CMD* is
    run as in OpenRC: by **/bin/sh -c** when it has quotes or anything
    else that is special to a shell (since 4.24.0; before, it was always
    split at blanks), and its own output is discarded.

**-4**, **--stderr-logger** *CMD*
:   Same for the child's stderr.

**--notify** **readiness=**{**none**|**manual**|**pidfile**|**fd:**N|**stderr**|**signal**[**:**SIG]}
:   Readiness protocol. The timeout is **--wait** milliseconds, or 30
    seconds when not set. Modes that observe the child (fd/stderr/
    signal) additionally require **--background** so the parent can
    survive the exec and watch the readiness channel.

    - **none** — return immediately after fork.
    - **manual** — application-owned readiness; alias of **none**.
    - **pidfile** — block until **--pidfile** appears.
    - **fd:**N — the child inherits fd *N* (3-9) as the write side of
      a pipe; the parent treats the first byte written (or an EOF
      preceded by any data) as ready. Emulates **sd_notify**(3) at
      minimum.
    - **stderr** — the child's stderr is piped to the parent; the
      first non-empty line signals ready. Conflicts with **--stderr**
      and **--stderr-logger**.
    - **signal**[**:**SIG] — the child sends *SIG* (default
      **SIGUSR1**) to its parent (**getppid**(2)) once ready.

**-P**, **--progress**
:   Print a "." to stderr each second while sleeping (during **--wait**,
    **--retry** escalation, or **--notify readiness=pidfile** polls).

**-i**, **--interpreted**
:   When matching by **--name** or **--exec**, follow the interpreter:
    if **/proc/PID/exe** resolves to a shell, python, perl, etc., or to
    the program on the "#!" line of **--exec**, the match target becomes
    the script: the first argument in **/proc/PID/cmdline** that is not
    an option (typical shape for daemons launched as
    `sh /path/to/script`).

# STOP-ONLY OPTIONS

**-s**, **--signal** *SIG*
:   Signal to send. Name (**TERM**, **SIGTERM**) or number. Default
    **SIGTERM**.

**-R**, **--retry** *SPEC*
:   Escalation schedule. Two forms:

    - Integer seconds: **--retry 5** is shorthand for
      **--retry TERM/5/KILL/5**. **0** sends the signal, removes the
      pidfile (not with **--oknodo**) and returns, whether the process ends or not
      (since 4.24.0).
    - Slash-separated: **--retry TERM/30/KILL/5** sends SIGTERM, waits
      up to 30s, then sends SIGKILL and waits up to 5s.

    As in Debian and OpenRC, a signal item may be written with one
    leading dash (**-TERM/5/-KILL/5**); a signal number needs it
    (**-15/5/-9/5**), since a plain number is a timeout. A signal with
    no timeout after it is sent and the schedule moves on; if it is
    the last item the process gets one second to be gone and is then
    reported as refusing to die (exit **4**). A timeout of **0** only
    checks whether the process is gone.

    **forever** repeats the items after it until the process exits:
    **TERM/5/forever/KILL/5** sends SIGKILL every 5s. As the last
    item (**TERM/30/forever**) it repeats the timeout before it, that
    is, waits with no deadline, as OpenRC does (Debian refuses this
    form). **forever** may appear once, and the items it repeats must
    include a non-zero timeout.

    Without **--retry**, as in OpenRC, **--stop** sends **--signal**
    and waits up to 5s for the process to exit, returning **4** if it
    is still there; with **--oknodo** it sends the signal and returns
    at once, which is the form for a reload signal
    (**--stop --oknodo --signal HUP**).

# COMMON OPTIONS

**-t**, **--test**
:   Print what would happen and exit **0** without spawning or
    signalling anything.

**-q**, **--quiet**
:   Suppress non-error output.

**-v**, **--verbose**
:   Print extra diagnostics on stderr.

**-o**, **--oknodo**
:   Return **0** instead of **1** when **--start** finds the process
    already running, and **0** instead of **5** when **--stop** finds
    nothing to stop but the **--pidfile** still exists.

**-h**, **--help**
:   Print a usage summary and exit **0**.

**-V**, **--version**
:   Print the version and exit **0**.

# EXIT STATUS

- **0**: success. **--stop** also returns 0 when nothing matched and
  no **--pidfile** exists (or none was given). **--status**: a matching
  process is running.
- **1**: **--start** found the process already running. **--status**:
  not running, but the **--pidfile** exists. **--signal** without a
  mode: no process matched.
- **2**: syntax / bad usage
- **3**: **--status**: not running and no pidfile.
- **4**: **/proc** could not be scanned, the **--pidfile** was refused
  as insecure, the spawn failed, or **--stop**
  could not signal a process or it did not exit within the last
  **--retry** step.
- **5**: **--stop** found nothing to stop but the **--pidfile** exists
  (stale pidfile). Use **--oknodo** to reduce this to **0**.

Without **--background**, **--start** exits with the child's own status
once it terminates. A failed **--notify** readiness wait has its own
non-zero status.

# INTEROP NOTES

- The **-a**/**--startas** override interacts with hardening flags
  through **slinit-runner --argv0**: the kernel exec's **--startas**'s
  binary while the child sees **--exec** as its **argv[0]**, matching
  Debian's behaviour even under the runner-wrap.

For deeper hardening (seccomp filters, sandbox paths, cgroup limits,
NUMA policy, mlockall, AppArmor) use a native slinit service
description — see **slinit-service**(5).

# EXAMPLES

Start nginx as a system daemon:

```
slinit-start-stop-daemon --start \\
    --pidfile /run/nginx.pid \\
    --make-pidfile --background \\
    --exec /usr/sbin/nginx -- -g "daemon off;"
```

Stop it with a 30-second grace period before SIGKILL:

```
slinit-start-stop-daemon --stop --retry TERM/30/KILL/5 \\
    --pidfile /run/nginx.pid
```

Check whether it's running:

```
slinit-start-stop-daemon --status --pidfile /run/nginx.pid
```

# SEE ALSO

**slinit**(8), **slinit-service**(5), **slinit-nuke**(8),
**start-stop-daemon**(8) (Debian).

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
