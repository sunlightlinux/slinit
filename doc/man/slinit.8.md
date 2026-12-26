% SLINIT 8 "2026-07-20" "slinit" "Sunlight Linux"

## NAME

slinit - supervise processes and manage services (Go init system)

## SYNOPSIS

**slinit** [*OPTION*]... [*service-name*]...

## DESCRIPTION

**slinit** is a process supervisor and service manager that can also act as
the system **init** process (PID 1) on Linux. It implements the dinit base
model in Go, with additional features layered in from **runit**,
**s6-linux-init**, **OpenRC**, **upstart**, **finit**, **launchd**,
**immortal**, **sysvinit**, and **systemd**
(relevant service-manager subset — including a **journalctl**
accepting all 28 short and 70 of 72 long options of systemd v262's,
a **slinit-journald** binary log format with FSS
sealing, **slinit-logind**(8) for session and seat management, and
**slinit-timedated**(8), **slinit-hostnamed**(8) and
**slinit-localed**(8) for the settings GNOME's panels change;
systemd's unit object model on D-Bus and the ecosystem daemons
networkd/resolved/homed remain intentionally out of scope). The
service-description format is dinit's. The control protocol keeps
dinit's command and reply numbers but frames packets its own way, so
the two daemons' clients are not interchangeable as such; **slinitctl**
detects a dinit daemon when it connects and speaks dinit's own wire
format to it (since 3.17.0).

Migration is scripted rather than manual: **slinit-runit-convert**,
**slinit-openrc-convert**, **slinit-systemd-convert**,
**slinit-sysvinit-convert** and **slinit-immortal-convert** port sv
directories, init.d scripts, .service units, */etc/inittab* and
immortal run.yml files to slinit's key=value format with per-directive
WARN/NOTE for anything that doesn't have a 1:1 mapping. systemd
*.service* units can also be loaded directly, without converting.

slinit can run in these modes:

* **PID 1**: supervises services and is responsible for shutdown,
  reboot, soft-reboot, kernel-cmdline parsing, console set-up and
  orphan reaping. System mode is implied.

* **System service manager**, not PID 1: supervises services
  system-wide, using the system socket and service directories, but
  does not own the machine: a shutdown request stops the services and
  slinit exits. Selected with **-s** / **\--system** or its alias
  **-m** / **\--system-mgr**.

* **User service manager**: supervises a per-user service tree. This
  is the default whenever slinit is not PID 1 and neither **-s** nor
  **-o** is given — whether or not it runs as root.

* **Container mode**: like PID 1, but exits cleanly instead of
  rebooting or halting the machine, suitable as PID 1 inside Docker,
  LXC or Podman. Selected with **-o** / **\--container**.

When not PID 1, a first positional argument of **0** or **6** asks the
running instance to power off or reboot, and **1**–**5** or an
OpenRC runlevel name asks it to start the matching *runlevel-*
service; slinit then exits (SysV **telinit** compatibility).

Run as **halt**, **poweroff** or **reboot** (a symlink to slinit; not
as PID 1), slinit asks the running system instance for that shutdown
and exits. **-p**/**-P** turn it into a power-off, **-r** into a
reboot, and **-h** into a halt (not for **reboot**). **-f**/**\--force**
does not contact the daemon: it writes the utmp/wtmp record, syncs and
makes the system call, with no service stopped and no filesystem
unmounted, as systemd's **reboot -f**; with it, **-n**/**\--no-sync**
skips the sync and **-d**/**\--no-wtmp** the record.
**-w**/**\--wtmp-only** writes the record and exits. **\--no-wall** is
accepted, and other arguments are ignored.

Service descriptions are read from one of several directories (see
**FILES**), and only on demand: a service file is loaded the first time
its service is referenced, and is cached until **slinitctl unload** or
**slinitctl reload** is invoked. See **slinit-service**(5) for the
service-file format.

## OPTIONS

Single-letter options and their long forms are interchangeable, and
long options may be written with one or two leading dashes.

### Mode and instance

**-s**, **\--system**, **-m**, **\--system-mgr**
:   Run as the system service manager, even when not PID 1. Selects
    the system-scope socket path and default service directories.
    System mode is implied when slinit runs as PID 1 or with
    **\--container**.

**-u**, **\--user**
:   Run as a per-user service manager. This is the default when slinit
    is not PID 1 and neither **\--system** nor **\--container** is
    given. The socket goes to *$XDG_RUNTIME_DIR/slinitctl* (or
    *$HOME/.slinitctl*) and the default service directories shift to
    user-scope paths. systemd units come from the user unit
    directories, never the system's, and read as systemd's user
    manager reads them; the *\*-directory* settings are made under the
    user's XDG directories (see *User instances* under **FOREIGN
    SERVICE FORMATS**).

**-o**, **\--container**
:   Container mode, for PID 1 inside Docker, LXC, Podman and similar.
    Skips the PID-1-only setup (Ctrl+Alt+Del handler, */dev/tty0*,
    kernel log takeover) and exits with a status code on stop instead
    of making a reboot system call. SIGINT and SIGTERM become a
    graceful halt.

**-S** *kind*, **\--sys** *kind*
:   Override platform auto-detection. Accepted values match the set
    detected by **pkg/platform**: `docker`, `lxc`, `podman`,
    `systemd-nspawn`, `openvz`, `vserver`, `rkt`, `uml`, `wsl`,
    `xen0`, `xenu`, `kvm`, `qemu`, `vmware`, `microsoft` (Hyper-V),
    `oracle` (VirtualBox), `bochs`, or `none`. Mostly useful for
    testing container-mode / VM-specific behaviour outside a real
    environment.

**-d** *dir*, **\--services-dir** *dir*
:   Directory containing service description files. Comma-separated for
    multiple, or repeated. When given, the built-in defaults listed in
    **FILES** are *not* searched.

**\--conf-dir** *dirs*
:   Override the default conf.d overlay directories: */etc/slinit.conf.d*,
    and for a user instance (since 4.14.0) the user's own,
    *$XDG_CONFIG_HOME/slinit.conf.d* (*~/.config/slinit.conf.d*); before
    4.14.0 a user instance read */etc/slinit.conf.d*, so an overlay
    written for a system service applied to every user's service of that
    name. Comma-separated; the literal `none` disables overlays entirely.

**-p** *path*, **\--socket-path** *path*
:   Path of the control socket used by **slinitctl**(8). Default for
    system mode is */run/slinit.socket*; for user mode,
    *$XDG_RUNTIME_DIR/slinitctl* if set, otherwise *$HOME/.slinitctl*.

**\--pidfile** *path* (since 3.1.6)
:   Write slinit's own PID to *path*, replacing the file atomically so a
    reader polling it never sees a partial write. The file is removed on
    a clean exit.

    There is nothing to learn from this as PID 1, where the answer is 1,
    nor inside a container, where it is 1 in the namespace. It is for
    **\--system-mgr** and **\--user**, where slinit is an ordinary
    process that something else may want to signal without first
    locating the control socket.

    A failure to write is reported and does not stop the boot: the
    services are the job, and refusing to start over a convenience file
    would be the larger harm.

**\--version**
:   Print the slinit version and exit.

**\--help**
:   Print a brief help text and exit.

### Boot

**-t** *service-name*, **\--service** *service-name*
:   Start *service-name* (and its dependencies) at boot. May be
    repeated; positional arguments are accepted too. If no service is
    named, the **boot** service is started.

**-r**, **\--auto-recovery**
:   On apparent boot failure (every service has stopped without a
    shutdown command), start the **recovery** service automatically
    rather than prompting on the console.

**-e** *file*, **\--env-file** *file*
:   Read initial environment from *file* (one *KEY*=*VALUE* per line).
    Lines starting with `#` are comments. The special directives
    `!clear`, `!unset VAR...` and `!import VAR...` are honoured.
    Without this option */etc/slinit/environment* (or
    */etc/dinit/environment*) is read if it exists. A *file* that
    cannot be read is fatal in user mode; a system instance logs the
    error and continues. What it sets wins over a user instance's
    *environment.d* (see **FILES**).

**-F** *fd*, **\--ready-fd** *fd*
:   Once the boot service has started, write the control-socket path,
    followed by a NUL byte, to *fd* and close it (dinit-compatible).
    Lets a parent process wait until slinit is up and accepting
    commands. Default *-1* (disabled); *fd* may not be 0.

**-W** *fd*, **\--wait-fd** *fd*
:   Block until EOF on *fd* before booting. Docker-style entrypoint
    sync: the container runtime holds one end of a pipe open and
    closes it once slinit is safe to proceed (network up, storage
    mounted). Useful in orchestrated container startup where
    slinit must not race the surrounding init.

**\--active-profile** *name*
:   Activate profile *name* at boot (runit *runsvchdir* analogue).
    Services declaring **profile = *name*** (or **profile = ...,
    *name*, ...** — see **slinit-service**(5)) become eligible
    for the boot-service auto-start pass; services tagged with
    other profiles are loaded but not started. Services with no
    profile tag ("global infrastructure") are always eligible
    regardless. The active profile can also be switched at
    runtime via **slinitctl activate-profile**. Empty (default)
    means no filter — every boot service starts as normal.

**\--watch-services-dir**
:   Opt-in: watch every **\--services-dir** with **inotify**(7) and
    auto-load a service when a new file appears (or is renamed in),
    auto-unload it when the file is removed and no other watched
    directory still provides that name. What a burst of events
    amounted to is judged from the directory once it settles, so a
    file replaced in place (an editor's rename-and-write save, or
    `rm` then `cp`) counts as modified, not removed. Modified files are
    logged; slinit's existing *(modified since loaded)* marker still
    surfaces the change via `slinitctl status`. Services are loaded
    but **not** auto-started (matches dinit's explicit-start model);
    the operator can then `slinitctl start <name>`. Unload happens
    only when **slinitctl unload** would be allowed: the service is
    *STOPPED*, no loaded service depends on it other than by ordering
    (**before**/**after**), and no control client holds a handle to
    it — otherwise it is left loaded with a warning. Editor artefacts (dotfiles, `~`, `.swp`,
    `.tmp`, `.new`, `.bak`) and `.d` overlay dirs are ignored. A
    300 ms debounce window collapses rapid multi-event bursts (write
    + close + rename) into a single dispatch per file. Inspired by
    **runsvdir**(8)'s inotify rescan (runit 2.3.1+).

**\--sentinel-dir** *dir*
:   Opt-in: watch *dir* with **inotify**(7) for runit-compatible
    sentinel files that, when armed with **+x**, drive slinit's own
    shutdown surface out-of-band from the control socket. Recognized
    filenames: **stopit** (halt), **reboot**, **poweroff**. A file
    without the executable bit is treated as staged-but-unarmed —
    the operator can prepare it in advance and flip `chmod +x` when
    the trigger should fire (this matches **runit**(8)'s workflow).
    Only a regular file owned by root fires; a symlink or a file
    owned by anyone else is logged and ignored. *dir* is created
    mode 0700 when missing; an existing one must be a real directory
    (not a symlink) owned by root and not writable by group or
    others, or the watcher is disabled with an error.
    Every trigger logs an audit line with the file owner's UID and
    mtime before the file is unlinked, so a compliance regime that
    requires forensic evidence of who requested a system state
    change gets a durable filesystem-anchored record. Pre-existing
    armed files are honoured at boot via an initial scan, so an
    admin who dropped **reboot** while slinit was down still gets
    the reboot when it comes back up. Empty (default) disables the
    watcher — the vast majority of installations don't need this,
    and the socket + signal surface already covers the common cases.
    Intended for database servers, telco control planes, and other
    workloads where the audit trail matters as much as the trigger.

**\--restore-from-snapshot** *path*
:   Replay operator intent from a snapshot file written by a prior
    slinit instance. The snapshot records which services were
    explicitly activated, which were pinned (start or stop), which
    triggered services had been triggered, and the global environment
    set via **slinitctl setenv-global**. After the boot graph is
    activated, slinit re-applies that intent so manual state from the
    previous session is preserved.

    The intended use is **soft-reboot**: when **slinitctl shutdown
    soft-reboot** runs, slinit drops a snapshot at
    */run/slinit/soft-reboot-snapshot.json* and re-execs itself with
    this flag *and* **\--run-mode=keep** appended (the latter so
    that */run*, which holds the snapshot, is left as it is).
    Operators upgrading the slinit binary on a long-running
    system therefore keep their service activations across the
    restart.

    The snapshot file is removed once successfully consumed, so a
    later restart of slinit (e.g. for diagnostics) does not silently
    replay stale intent.

    A missing snapshot file is not an error — it is the normal case on
    a fresh boot. A snapshot whose schema **version** is newer than
    this binary understands is rejected; an older snapshot is read
    as-is (the format is additive).

    The snapshot only records *intent*, not running PIDs: services
    are re-spawned, not re-attached. For zero-downtime per service
    use a HA cluster (see **slinit-resource**(7)) instead.

    It also carries the kernel's boot duration and a count of how many
    soft reboots have happened. A soft reboot leaves the kernel
    running, so the new instance cannot measure that duration for
    itself — */proc/uptime* by then includes however long its
    predecessors ran. Carrying the original figure is what lets
    **slinitctl boot-time** keep reporting a kernel time that means
    something, and say which generation you are looking at.

**\--stored-fds** *fd*
:   Set by slinit itself at a soft reboot (since 4.25.0): the descriptor
    with the list of what the services had in their fd stores and keep
    there (**file-descriptor-store-preserve** in **slinit-service**(5)).
    Not for use by hand; a descriptor that is not such a list is ignored
    with an error.

**\--persist-intent** *dir*
:   Opt-in: persist pin transitions to *dir* so `slinitctl --pin stop
    X` stays effective across a reboot. One file per service is
    written atomically with contents `pinned-started` or
    `pinned-stopped`; `slinitctl unpin` removes the file. At boot the
    daemon replays these intents once the boot services have been
    started: a pinned-stopped service that boot itself pulls in comes
    up with boot and stays up, with the pin recorded. It looks again at
    the end of the boot, for a *dir* on a file system that the boot
    mounts, and applies what is new there (since 4.24.0). A pin or an
    unpin made before that file system is mounted, in rescue mode or
    early in the boot, changes the files under the mount point, which
    are read first at every boot: repeat it once the file system is
    mounted, and delete what is left underneath, which `mount \--bind
    / /mnt` shows below */mnt*. Empty
    (default) disables the feature — every hook site short-circuits
    so runtime cost is zero when unused. Recommended value:
    */var/lib/slinit/intent*. Inspired by s6-supervise's *wantup*/
    *wantdown* files.

**\--banner** *text*
:   Boot banner printed on the console at startup. Default
    *slinit booting...*; empty disables it.

**\--umask** *octal*
:   Initial umask for slinit and, unless they override it, its
    services. Default *0022*.

### PID 1 environment

**\--run-mode** *mode*
:   How */run* is staged at boot: *mount* (mount a fresh tmpfs,
    unless */run* is already a mounted tmpfs),
    *remount* (detach the existing one and mount a fresh, empty
    tmpfs in its place) or *keep* (leave it as-is). Default *mount*.

**\--devtmpfs-path** *path*
:   Mount *devtmpfs* at *path* during PID-1 init. Default */dev*.
    Empty disables the mount, which is useful when the initramfs has
    already populated */dev*.

**\--securebits** *names* (since 3.6.0)
:   Secure bits every service gets on top of its own **securebits**
    (same names, space- or comma-separated, e.g.
    `exec-restrict-file exec-restrict-file-locked`); a service can add
    to them and cannot clear them. systemd's **SecureBits=** in
    *system.conf* (v263). They are applied by **slinit-runner**, so
    every service runs through it; the commands slinit runs itself
    (health checks, hooks, the shutdown hook, the emergency shell) do
    not get them. A pair already locked in what slinit inherited is
    kept as it is, with a notice. At startup slinit runs the runner
    once with the bits: if that fails (no runner, no **CAP_SETPCAP**,
    or a kernel before 6.14 for the *exec-* pair) it logs that every
    service will fail to start, since the bits are applied
    fail-closed.

**\--syslog-socket** *path* (since 3.6.0)
:   In system mode, serve the syslog socket at *path* and put every
    message sent to it in the journal with transport *syslog*, so what
    syslog(3) clients log (sudo, login, su, dhcpcd) is kept on a system
    with no syslog daemon. Default */dev/log*. Empty disables. The
    sender's pid, uid and gid come from the kernel, not from the
    message; each uid may send 1000 (root) or 200 (others) messages
    per 10 seconds, and a note says how many were dropped. A message
    from a non-root sender is cut to 8 KiB. A syslog
    daemon already serving *path* keeps it, and one started later as a
    service takes it over, as they unlink the path before binding.

**\--kcmdline-dest** *path*
:   Snapshot */proc/cmdline* to *path* during PID-1 init for later
    inspection. Default */run/slinit/kcmdline*. Empty disables.

**\--kernel-env-store** *path*
:   Extract the *KEY*=*VALUE* tokens of the kernel command line and
    write them to *path* in env-file format, one per line, so services
    can load them with **env-file**. Empty (the default) disables the
    extraction. Companion to **\--kcmdline-dest**, which snapshots the
    raw line.

### Scheduling and resources

**\--parallel-start-limit** *N*
:   Maximum number of concurrent service starts. *0* (the default)
    means unlimited. Useful on slow storage, where many parallel
    starts thrash the page cache.

**\--parallel-start-slow-threshold** *duration*
:   How long a service must remain *starting* before it is reported
    as slow. Slow services do not count against
    **\--parallel-start-limit**. Default *10s*.

**-b** *path*, **\--cgroup-path** *path*
:   Cgroup used for services that set neither **cgroup** nor
    **slice**. It is not a base for relative paths: a service's
    **cgroup** is taken as written. Linux only.

**-a** *list*, **\--cpu-affinity** *list*
:   CPU affinity for the daemon and for services that do not set their
    own **cpu-affinity**, as a kernel cpuset string such as *0-3* or
    *0,2,4*.

**\--rlimits** *spec*
:   Global resource limits applied to slinit and inherited by every
    service that does not override them: *name*=*soft*[:*hard*],
    comma-separated. See **slinit-service**(5).

### Shutdown

**\--shutdown-grace** *duration*
:   SIGTERM→SIGKILL grace period during shutdown. Accepts Go duration
    syntax (*3s*, *5000ms*, *1m*). Default *3s*.

**\--emergency-timeout** *duration*
:   Maximum time slinit waits for services to drain during shutdown
    before flipping into the force-exit path (SIGKILL to any straggler,
    then hand off to the reboot/halt/kexec syscall). Default *90s*.
    Zero (the flag's zero-value on daemon start) falls through to the
    default; negatives are treated the same. When the timer fires the
    error log line names every still-blocking service in-line
    (**"Services did not stop within Xs, forcing shutdown; still
    blocking: docker (STOPPING, pid 1234), elogind (STOPPING, pid
    5678)"**) so the operator doesn't have to correlate with the
    periodic reporter that was scrolling past. Workloads with a heavy
    stop cascade (docker + dbus + full systemd-style service graph)
    can safely tune this up to **3m** or **5m**.

**\--shutdown-final-sleep** *duration*
:   Settle pause between the final SIGKILL wave and unmounting the
    filesystems, e.g. *500ms*. Gives a slow storage stack time to
    quiesce. Default *0* (disabled).

**\--minimum-uptime-sec** *duration*
:   Anti-boot-loop floor. If shutdown reaches slinit before the
    system has been up *duration* seconds, slinit blocks the
    shutdown until the floor is reached. Prevents tight
    crash-restart loops from making the box unusable for
    recovery. Real-value for telco / appliance workloads. Mirror
    of systemd v261 **MinimumUptimeSec=**.

**\--no-wall**
:   Suppress **wall**(1)-style broadcasts to logged-in users at
    shutdown.

### Logging

**\--log-level** *level*
:   Minimum level for the main log facility. One of *debug*, *info*,
    *notice*, *warn*, *error*. Default *info*. It is also the level
    from which slinit's own messages are entered in the journal, with
    the identifier **slinit** (**slinit-journalctl -t slinit**; since
    4.17.1).

**\--console-level** *level*
:   Minimum level for the console. Defaults to **\--log-level**;
    overriding it keeps a detailed file log alongside a quieter console,
    or the reverse.

**-q**, **\--quiet**
:   Suppress all but error output; equivalent to
    **\--console-level=error**.

**-l** *path*, **\--log-file** *path*
:   Append log messages to *path* instead of the default target (the
    console, or syslog in system mode). If the file cannot be opened,
    a system-mode slinit continues with the default target; a user-mode
    slinit exits with an error. A missing file is created, but never
    through a symlink whose target does not exist: that is refused with
    *ELOOP*, as systemd refuses it, so whoever can plant a symlink in the
    log's directory cannot choose where slinit creates a file. A symlink
    to an existing file is followed.
    As PID 1, slinit lets go of the file once every process has been
    killed, before the shutdown hook and the unmounting, so that the
    file system holding it can be unmounted; the last lines of a
    shutdown go to the console.

**-1**, **\--console-dup**
:   When **\--log-file** is set, also copy every log line to
    */dev/console*. Useful for headless boots that need both a
    persistent log and live console output.

**\--catch-all-log** *path*
:   Path of the catch-all log, which captures the output of services
    that have no log target of their own. Default
    */run/slinit/catch-all.log*. Created the way **\--log-file** is: never
    through a dangling symlink.
    Like **\--log-file**, a catch-all log on a file system other than
    */run*'s is let go of before a shutdown unmounts, and gets no lines
    after that; the console still does.

**-B**, **\--no-catch-all**
:   Disable the catch-all logger.

**\--timestamp-format** *format*
:   Log timestamp format: *wallclock* (default), *iso*, *tai64n*
    (s6-log style) or *none*.

**\--stderr-ring-buffer-size** *bytes*, **\--stderr-ring-buffer-interval** *duration*
:   Opt-in: capture the daemon's own recent log output in an
    N-byte in-memory ring buffer and re-emit its contents on stderr
    every *duration* (default 15m). Inspired by **runsvdir**(8)'s
    optional rolling-buffer second argument. Useful when transient
    warnings would otherwise scroll past unnoticed — the buffer
    guarantees each captured message stays visible until at least
    one dump has emitted it. 0 (default) disables the feature; no
    ring is allocated and the logger stays zero-overhead. Minimum
    accepted size is 16 bytes; values below that are silently
    promoted. The buffer is cleared after each dump so a quiet
    period between ticks produces no output rather than repeating
    the previous dump.

### Observability

**\--metrics-listen** *address*
:   Serve Prometheus metrics at **/metrics** on *address*, which is
    either a TCP *host*:*port* or **unix:**\ */path*. Empty (the
    default) means the endpoint is not started at all.

    What is exposed is what slinit already counts: kernel and userspace
    boot time, whether the boot target is up, services by state, and per
    service whether it is up, whether its last start failed, how long it
    took to start and how many times the supervisor has restarted it.
    The restart counts and the watchdog count are counters that only go
    up; everything else is a gauge read at scrape time. Nothing is
    sampled or stored, so an endpoint nobody scrapes costs nothing.

    A unix socket is the safer choice where the scraper runs on the same
    host: the metrics name every service and say when each last
    restarted, which is not information for the whole network. The
    socket is created 0666, since the scraper is not usually root, and
    replaced if a previous instance left one behind. So **/status**
    gives the services' PIDs only to a peer on a unix socket that is
    root or the manager's own user, as the control socket takes (since
    4.17.0): with */proc* mounted *hidepid=2* a user is not meant to
    see other users' PIDs. A peer over TCP never gets them.

    **/status** (since 3.0.7) serves the same state as JSON, for a
    script or a container with no **slinitctl** in it:

        curl --unix-socket /run/slinit/metrics.sock \
             http://localhost/status | jq

    Use a URL with a host. `http:/status` makes curl read the first
    path segment as the hostname and request **/**, which quietly
    returns the index page instead of what was asked for.

    The document carries the version, whether the boot target is up, the
    per-state tally, and one entry per service: name, state, type, pid
    (for such a peer), restart count, whether the last start failed, and how long it has
    been up. `uptime_seconds` is absent rather than zero for a service
    that is not running, so a reader cannot mistake "not started" for
    "started just now". Services are sorted by name, so a diff between
    two polls is a diff in the state.

    It is a view of the service set at request time, like **/metrics**:
    nothing is sampled, stored or computed that **slinitctl** does not
    already report. The field names are a stable surface under
    STABILITY.md.

    The HTTP is deliberately small — a request line, a status line and a
    body, no keep-alive — so that PID 1 does not have to carry
    **net/http**.

**\--heartbeat-interval** *duration*, **\--heartbeat-restart-window** *duration*
:   Opt-in: emit a single grep-friendly summary line at each
    *interval* with the supervisor's own health signals. Fields:
    **active**, **failed**, **stopped**, **starting**, **stopping**
    service counts; **restarts(N)** count over the sliding
    *restart-window* (default 1m); **watchdog-misses** cumulative
    counter; **rss** in kilobytes read from /proc/self/status.
    0 (default) disables. Useful as a lightweight SLI feed for
    monitoring systems that don't need to open the control socket
    to check whether the supervisor is healthy.

### Hardware watchdog

**\--watchdog-device** *path*
:   Hardware watchdog character device to feed. When empty (the
    default) slinit auto-discovers */dev/watchdog0*, falling back to
    */dev/watchdog* on systems that only expose the legacy alias.
    Only applied when slinit runs as PID 1 or in container mode.
    As a system's PID 1, slinit starts ahead of whatever loads the driver,
    so it keeps looking until 30 seconds after boot is ready, and arms the
    device when it appears. A *path* given here is tried once, so a missing
    one turns the feeder off; a container looks once as well. The device can
    have one owner: give **slinit-watchdogd**(8) a device of its own, or pass
    **\--no-watchdog** (since 3.12.0).

**\--watchdog-timeout** *duration*
:   Kernel-side timeout programmed via *WDIOC_SETTIMEOUT*. The
    kernel rounds to the nearest value its driver supports.
    Default *60s*. Accepts any **time.ParseDuration** form (*30s*,
    *2m*).

**\--watchdog-interval** *duration*
:   How often the feeder pings the device. Defaults to
    *timeout / 3* — three pings per timeout window survive a single
    dropped tick (e.g. brief CPU starvation) before the kernel
    resets the box.

**\--watchdog-pretimeout** *duration*, **\--watchdog-pretimeout-governor** *name*
:   Have the kernel run a governor this long before the watchdog resets
    the machine (since 4.25.0), as systemd's **RuntimeWatchdogPreSec=**
    and **RuntimeWatchdogPreGovernor=** do. With *panic* a machine that
    hangs leaves a crash dump (kdump, pstore) where the reset alone leaves
    nothing; *noop* logs a line. Without a name the kernel's current
    governor is taken. The driver must have pretimeouts and the governor
    be built in or loaded (*pretimeout_panic*, *pretimeout_noop*) when the
    device is armed; if not, slinit says so and the watchdog runs without
    one. It must be shorter than the timeout, and the pings are made
    frequent enough for the time that is left before it. Default: none.
    It is switched off for the shutdown.

**\--reboot-watchdog-timeout** *duration*
:   How long the final part of a reboot, after the services have stopped,
    may take before the watchdog resets the machine: a hang in the last
    kill, an unmount or the sync then does not hold it for ever. Default
    *10m*, systemd's **RebootWatchdogSec=**; *0* disarms the watchdog
    there. A device that cannot count that long is disarmed, with a
    warning: give it a time it has. (An option since 4.25.0.)

**\--kexec-watchdog-timeout** *duration*
:   The same for a kexec (since 4.25.0), systemd's **KExecWatchdogSec=**.
    The device may count on in the new kernel, which must have its driver
    and feed it before the time is over. Default *0*, none.

**\--no-watchdog**
:   Disable the hardware-watchdog feeder even when running as PID 1
    with a watchdog device present. Useful for development VMs and
    test rigs where a stuck slinit must NOT trigger a hardware
    reset.

## SPECIAL SERVICE NAMES

**boot**
:   Started by default if no service is named on the command line.
    Conventionally a *type=internal* service that depends on every
    service the system needs at boot.

**recovery**
:   When **\--auto-recovery** is set or the operator selects it from
    the recovery prompt, slinit starts this service instead of
    declaring a boot failure. Typically launches a single-user shell.

**runlevel-N** / **runlevel-***name*
:   When invoked as `init N` (SysV-style) slinit starts
    *runlevel-N* if it exists. OpenRC-style names (`single`,
    `nonetwork`, `default`, `boot`, `sysinit`) dispatch the same way.
    These are pure aliases — slinit has no native runlevel concept.

## SERVICE ACTIVATION MODEL

slinit maintains a set of running services. Each service is either
*explicitly activated* (started via the boot command line, an
**slinitctl start**, or a SysV-init runlevel switch) or *implicitly
activated* (it is a dependency of an active service).

Hard dependencies must succeed before a dependent will start; if any
hard dependency fails, the dependent will not be started either. Soft
dependencies (waits-for, waits-for.d, depends-ms) influence start
ordering and stop ordering but never block startup. **slinitctl
release** removes explicit activation, stopping the service iff it has
no remaining active dependents. **slinitctl stop** also removes
explicit activation, but additionally fails if other services still
depend on the target.

## FOREIGN SERVICE FORMATS

When a service name has no native description in any service
directory, slinit falls back to formats it understands, in order:
SysV/LSB init scripts under the *init.d* directories, then systemd
*.service* units under */etc/systemd/system.control* and
*/run/systemd/system.control*, where **systemctl set-property** keeps its
drop-ins (since 4.25.0), */etc/systemd/system*,
*/run/systemd/system*, */usr/local/lib/systemd/system* (since 4.25.0),
*/usr/lib/systemd/system* and
*/lib/systemd/system*, searched in that order so an administrator's
override in */etc* beats the packaged unit. That is the system
instance; a user instance searches the user unit directories and no
init.d scripts (*User instances*, below). A unit masked the way
**systemctl mask** does it, a symlink to */dev/null* or an empty file,
ends the search: the name does not load, and a *Wants=* naming it is
left out. A unit that is a symlink to another unit (an alias, as the
dbus-broker package and **systemctl enable** make *dbus.service* →
*dbus-broker.service*) is that unit (since 4.14.0): the name loads the
target under its own name, with the target's drop-ins, and becomes its
alias, so *Requires=dbus.service* and **slinitctl start dbus** reach the
one *dbus-broker* service. Before, the alias loaded a second copy of
the unit under its own name. As in systemd, an **Alias=** in a unit
takes effect where its symlink exists: with two units offering the same
alias (dbus-daemon's *dbus.service* and dbus-broker's), the one the link
names is the one loaded. Two links naming each other are refused as a
loop.

An OpenRC script (`#!/sbin/openrc-run`) runs without OpenRC (since
4.24.0; before, only its own **start** and **stop** were called, and one
that sets **command** and has neither did not start). *rc.conf*,
*rc.conf.d/\*.conf* and the *conf.d* files of the service are read
first, before **depend** too, whose **rc_need** and the like they can
add to (`!name` takes a dependency back). The script has the default
**start**, **stop** and **status**, with **supervisor**=*supervise-daemon*
as well as *start-stop-daemon*; its *_pre* and *_post* functions run
around them; **required_files**, **required_dirs** and **rc_ulimit** are
applied; **netns** and **vrf** name the network the daemon runs in,
which needs the **ip** command; and it can call **yesno**, **ebegin** and its kind,
**checkpath**, the **service_started** family and
**service_set_value**. **slinit-start-stop-daemon**(8) and
**slinit-supervise-daemon**(8) do the work. The service is up when
**start** has ended: slinit does not watch the daemon itself. The
**extra_commands** and other **supervisor**s are not used; a script that
sources files of OpenRC's own needs those files.

Of an init.d script's dependencies, **use**, **want** and
**Should-Start** are left out where there is no such service. A **need**
or **Required-Start** that no service has the name of is met by the
script that provides it, one in an OpenRC runlevel (*/etc/runlevels*)
first. If there is none, it is left out, with a line on the console,
where it is an LSB *$facility*, or a name that OpenRC's own boot scripts
have or provide, such as *net*, *localmount*, *dev*, *udev* or
*logger*: other services bring these about here, under other names. Any
other fails the load. A script whose **keyword** says it is not for this
platform counts as not there. The scripts that are run to find which
provides a name have two seconds together; one that does not end is
stopped, with a line on the console, and does not count.

An instance of a template unit, *foo@bar*, is *foo@bar.service* when a
directory has that file, and else *foo@.service* read with *bar* as its
instance (since 4.22.0): *getty@tty2*, *modprobe@loop*. **%i** is the
instance, **%I** the instance unescaped (*\\x20*, and */* for *-*),
**%f** the path it stands for, **%p** the part before the *@*, and
**%n** and **%N** the whole name; they are expanded in the unit names of
**After=**, **Wants=** and the like too. The drop-ins are the instance's
and the template's, and *foo@bar.socket*, *.timer* and *.path*, or the
template's *foo@.socket* and so on, are read with it. A link from one
template to another makes the instances aliases (*autovt@tty2* is
*getty@tty2*). A mask of either file masks the instance. The name may
hold only what a unit name may: letters, digits and *:-_.\\@*. A slinit
description of the name, or a slinit template *foo*, comes first, as for
any unit. Before, only a file of the instance's own name was looked for,
and the service was not found.

Both fallbacks resolve a name that something already asked for. A
directory is never enumerated, so installing a package that ships
units does not add anything to the boot graph — the unit runs only
once it is named, by the boot service graph, a dependency, or
**slinitctl start**. A native description always wins, so a package
shipping both leaves slinit running the one the administrator wrote.

The unit is read and translated in memory; nothing is written to
disk. Name resolution takes both spellings: *foo* and *foo.service*
find */etc/systemd/system/foo.service*.

A *.mount*, *.automount* or *.swap* unit loads too (since 4.25.0), as a
service with the unit's whole name: **slinitctl start srv-data.mount**.
A mount unit mounts on start, unmounts on stop and remounts on
**slinitctl reload-signal**, with its **What=**, **Where=**, **Type=**,
**Options=**, **SloppyOptions=**, **LazyUnmount=**, **ForceUnmount=**,
**ReadWriteOnly=**, **DirectoryMode=** and **TimeoutSec=**; a swap unit
runs **swapon**(8) and **swapoff**(8) with its **Priority=** and
**Options=**. An automount unit is a daemon, **slinit-mount**(8), that
mounts what the *.mount* unit of its name says at the first access and
unmounts it after **TimeoutIdleSec=**; the service of the *.mount* unit
stays stopped then. One of these that was started as a dependency stays up
when what needed it stops or crashes: only a stop of its own, or the
shutdown, unmounts it (**stop-when-unneeded = never**, see
**slinit-service**(5)). As in systemd the unit's name has to be its path
(**systemd-escape -p \--suffix=mount** */srv/my-data* is
*srv-my\x2ddata.mount*), or the unit is refused, and so is one for */* or
an API filesystem such as */dev/shm*. The mount units in */etc* and
*/run* on the way to
**Where=**, and to a **What=** that is a path, are dependencies, and so are
those on the way to a **RequiresMountsFor=** (**depends-on**) or
**WantsMountsFor=** (**waits-for**) path of any unit. One of a package, in
any other directory, is not: mounted for the first time, it would hide what
is in the directory, so a note names it instead; the service is only
ordered after it (**after**), for when something else starts it. Where something is mounted
already nothing is mounted over it. A device is waited for, 90
seconds. Unless **DefaultDependencies=no** a unit is ordered after the
services *root-rw*, *system-mounts*, *filesystems*, *local-fs* and
*localmount*, and with a network filesystem or **_netdev** it waits for the
first of *network-online*, *network*, *net-online* and *net*, where there
are such. A *.mount* or *.swap* named by **After=** or **Requires=** in a
*.service* is still dropped. No unit is started because a file for it is
there: name it in the boot graph.

A service's own timer, socket and path
units are read with it, below. *.timer*, *.socket*, *.path*
and *.target* on their own are systemd abstractions that map onto different slinit
facilities — **cron=**, path-activation directives, the boot service
graph — and translating them mechanically would produce a service
that starts and does the wrong thing.

A service's timer unit is read with it too (since 4.1.0): *foo.timer*'s
**OnCalendar=** becomes the service's **start-on-calendar**, with
**manual** = *yes*, so that being loaded starts nothing and the
calendar alone runs it (a oneshot finished since the last time is run
again). Every **OnCalendar=** is carried (since 4.15.0: the first as
**start-on-calendar**, the rest added with **+=**, the earliest next time
of all of them counting); **Persistent=** is
**start-on-calendar-persistent**; the timer's **Condition\*=** and
**Assert\*=** become the service's when only the calendar starts it
(*fstrim.timer*'s *ConditionVirtualization=!container*); a service its
**[Install]** has wanted by a target does not get **manual**.
**RandomizedDelaySec=** is **start-on-calendar-randomized-delay**;
**OnBootSec=** and **OnStartupSec=** are **start-on-boot-sec**,
**OnUnitActiveSec=** is **start-on-unit-active-sec**; since 4.15.0
**OnActiveSec=** is **start-on-active-sec** and **OnUnitInactiveSec=**
**start-on-unit-inactive-sec**. A timer on a **Type=oneshot** service
with **RemainAfterExit=yes** is warned about: systemd does not start a
unit that is still active, so the service runs once per activation,
where slinit's scripted service stays started and every timer setting
runs it again at each elapse. The calendar is
armed again when the wall clock is set or the time zone changes (since
4.14.0), as systemd's is. Since 4.14.0 **OnClockChange=** and
**OnTimezoneChange=**, which start the service on those events, are
**start-on-clock-change** and **start-on-timezone-change** (a timer
with only those is carried too); **FixedRandomDelay=** is
**start-on-calendar-fixed-random-delay** and **RandomizedOffsetSec=**
**start-on-calendar-randomized-offset**, both from systemd's own hash
of the machine ID and the timer's name, so a machine keeps the delay
and offset systemd gave it. **AccuracySec=** is read and needs nothing:
systemd may start the service anywhere from the time named to that
much later, to coalesce wake-ups, and slinit starts it at the time
itself, which is in that window. **DeferReactivation=yes** is what
slinit does for every calendar: a time that comes while the job still
runs is not started, and the next is the expression's next; without
it systemd starts the job again as soon as it ends, which slinit does
not. **WakeSystem=yes** is **start-on-calendar-wake** (since 4.25.0), for the
**OnCalendar=** times; without it a time that passed while the machine
slept starts the service when it resumes. Several **OnBootSec=** or
**OnActiveSec=** lines start it once at each (since 4.25.0; before, the
earliest alone counted). **RemainAfterElapse=no** is reported: slinit
has no timer unit to unload once its last time has passed.

A service's path unit is read with it as well (since 4.14.0):
*foo.path*, with its drop-ins (one whose **Unit=** names another
service is not read). **PathExists=**, **PathChanged=**,
**PathModified=** and **DirectoryNotEmpty=** become
**start-on-path-exists**, **start-on-path-changed**,
**start-on-path-modified** and **start-on-directory-not-empty**;
**PathExistsGlob=** becomes **start-on-path-exists-glob** (since 4.25.0;
before, a pattern with a wildcard was reported and left out). **manual**, the path
unit's **Condition\*=** and **Assert\*=**, and a service its
**[Install]** has wanted by a target are handled as for a timer unit
(*lvm-devices-import.path*'s *ConditionPathExists=!...* gates the
service). Both re-arm alike: the path is checked again when the
service stops, so a file still there starts it again, under the same
trigger limit, 200 starts in 2 seconds, which is systemd's default
(another **TriggerLimitIntervalSec=** or **TriggerLimitBurst=** is
**start-on-path-limit**, since 4.25.0). As in systemd, **PathChanged=** and **PathModified=** fire for
a change of the metadata too (**touch**, **chmod**; since 4.23.0).
A **Type=oneshot** service without **RemainAfterExit=yes**
whose paths are all **PathChanged=** or **PathModified=** gets
**start-on-path-rerun** (since 4.23.0; before, it ran for the first
change alone). With a **PathExists=** or **DirectoryNotEmpty=** it runs
once, until it is stopped, and a note says so: set
**start-on-path-rerun** in an overlay if the job removes what starts it.
Every path the unit names is carried, the first of each
kind with **=** and the rest with **+=**, and any one starts the
service (*ca-certificates.path* names four; until 4.14.0 only the first
was kept). Where slinit differs, it says so when the unit loads:
**MakeDirectory=** and **DirectoryMode=** become
**start-on-path-make-directory**, which creates every watched
directory but a **PathExists=** one (since 4.15.0; until then a
*tmpfiles.d* line was needed, and the path was waited for), except
with **DirectoryMode=0000**, which that setting reads as **no**: that
is left out with a warning.
**DirectoryNotEmpty=** counts hidden files, which systemd ignores.

The slice a unit names (**Slice=db-pg.slice**), or the *system.slice*
it is given with a resource setting, is read for its limits, and so are
the slices above (since 4.25.0; before, they limited nothing and nothing
said so): *db.slice* and its drop-ins, or the drop-ins alone
(*system.slice.d/\*.conf*) where there is no such file. **MemoryMin=**,
**MemoryLow=**, **MemoryHigh=**, **MemoryMax=**, **MemorySwapMax=**,
**MemoryZSwapMax=**, **TasksMax=**, **CPUWeight=**, **CPUQuota=**,
**AllowedCPUs=**, **AllowedMemoryNodes=** and the **IO\*=** ones become
**slice-setting** (**slinit-service**(5)); another key of the **[Slice]**
section is reported, and the slice's **Condition\*=** and dependencies
are not looked at. They hold for the services slinit starts in the slice;
one with neither **Slice=** nor a resource setting is not in
*system.slice* here.

A timer, path or socket unit of another name that is for the service
(*nightly.timer* with **Unit=foo.service**, *ctl.socket* with
**Service=foo.service**) is not read, and loading *foo* warns of it
(since 4.21.0). The service's own *foo.timer*, *foo.path* and
*foo.socket* count because they are there: slinit does not look at
whether systemd would have them enabled, and a package may ship one of
another name that is meant to stay off until someone enables it. To have
such a timer or path start the service, link it under the service's name
(**ln -s nightly.timer /etc/systemd/system/foo.timer**), or, when
*foo.timer* exists, add its settings in a *foo.timer.d/\*.conf*. A socket
is named in a **Sockets=** line of the service, in a drop-in for one; as
slinit then reads only the units named, name *foo.socket* too if there is
one. Reload the service afterwards.

A service's socket unit is read with it, though (since 4.1.0):
*foo.socket*, or the units its **Sockets=** names, with their
drop-ins, from the unit's directory or the unit directories. Its
**ListenStream=** and **ListenDatagram=** become **socket-listen**
(a path is a Unix stream socket, a port or *host*:*port* is *tcp:* or
*udp:*, a port alone on every address; since 4.15.0 an abstract
**ListenStream=@**name is *unix:@name*, **ListenDatagram=** of a path or
*@name* is *unixgram:*, **ListenSequentialPacket=** is *unixpacket:*,
**ListenFIFO=** is *fifo:*, **ListenNetlink=** is *netlink:* and
**ListenSpecial=** is *special:*, or *special-rw:* with **Writable=yes**),
**BindIPv6Only=ipv6-only** makes an IPv6 listener *tcp6:* or *udp6:*, and
the IPv4 wildcard address is *tcp4:* or *udp4:* (since 4.22.0),
**SocketMode=**,
**SocketUser=** and **SocketGroup=** become **socket-permissions**,
**socket-uid** and **socket-gid**, **ReusePort=** becomes
**socket-reuseport**, and the unit's name, or its
**FileDescriptorName=**, becomes **socket-fdname** for its listeners,
and **PassCredentials=**, **PassSecurity=**, **PassPacketInfo=**,
**KeepAlive=**, **ReceiveBuffer=**, **SendBuffer=** and **Backlog=**
become **socket-pass-credentials**, **socket-pass-security**,
**socket-pass-packet-info**, **socket-keepalive**,
**socket-receive-buffer**, **socket-send-buffer** and
**socket-backlog**, **DirectoryMode=**, **Priority=** and
**Timestamping=** become **socket-directory-mode**, **socket-priority**
and **socket-timestamping**, the service's **NonBlocking=** becomes
**socket-non-blocking** (since 4.22.0), **FreeBind=**, **Transparent=**,
**Broadcast=**, **NoDelay=**, **PassPIDFD=**,
**AcceptFileDescriptors=**, **KeepAliveTimeSec=**,
**KeepAliveIntervalSec=**, **KeepAliveProbes=**, **DeferAcceptSec=**,
**IPTOS=**, **IPTTL=**, **Mark=**, **TCPCongestion=** and **PipeSize=**
the setting of their name (**socket-free-bind** and so on; since 4.25.0), **BindToDevice=** becomes
**socket-bind-to-device** (since 4.25.0: the service does not start without
the interface), and **Symlinks=** becomes **socket-symlinks**, each
for its own unit's Unix socket or FIFO (since 4.14.0; since 4.24.0 also where the
service has several), so a daemon written to be handed its sockets
(**LISTEN_FDS**) is started with them. An **ExecStartPost=systemctl
\--user set-environment** *NAME*=*VALUE* (how *dbus.socket* publishes
*DBUS_SESSION_BUS_ADDRESS*) becomes **socket-set-environment**, made
in the manager's environment when the sockets open (since 4.14.0);
the other **ExecStartPost=** commands of a socket unit, its **ExecStopPost=** and an
**ExecStartPre=** with a *-* become **socket-post-start-command**,
**socket-post-stop-command** and **socket-pre-start-command** (since 4.24.0; see
**slinit-systemd-convert**(8)). It starts with the service
rather than on the first connection; **socket-activation** =
*on-demand* in an override gives the lazy start. Listeners slinit
cannot open (message queues, USB FunctionFS) are left out with a
warning. Without **SocketMode=** a Unix socket gets systemd's
default, *0666*, not **socket-permissions**' *0600*. When a service has
several socket units, each one's **SocketMode=**, **SocketUser=**,
**SocketGroup=** and **DirectoryMode=** are for its own listeners (since
4.24.0; before, the first unit's were for all of them). slinit also
creates the directory of a Unix socket, as systemd does.

A socket with **Accept=yes** is for a template, *foo@.service*, of
which systemd starts an instance per connection. When there is no
*foo.service*, the name *foo* loads that pair: the template's command
with **socket-accept** = *yes*, run once per connection, and the socket's
**MaxConnections=** and **MaxConnectionsPerSource=** as
**socket-max-connections** and **socket-max-connections-per-source**
(since 4.14.0) (*cups-lpd*,
*polkit-agent-helper*, *xvnc* are such pairs). A template whose socket
has no listener slinit can open is not loaded. As systemd does, each
instance gets its connection as descriptor 3 (*LISTEN_FDS=1*,
**socket-accept-fds** = *listen-fds*), or, where one of its standard
streams is **socket**, on its standard streams only, with no
*LISTEN_FDS* (before, it was on the standard streams in both cases,
with a warning for a template without a **socket** stream).

A unit's **Wants=** becomes **waits-for:**, and **After=** and
**Before=** become **after:** and **before:**, which order two services
when both start and start neither (since 4.1.0; through 4.0 **After=**
became **waits-for:** too, so it also started the other service, and
**Before=** was dropped). systemd ignores any of these for a unit that
is not installed, where slinit fails the load on any missing
dependency, so a directly loaded unit leaves out each one that names no
service, init.d script or unit, and logs a note saying so.
**Requires=** and **BindsTo=** on a missing unit still fail, as they do
under systemd.

An ordering edge can close a loop with dependencies, which real units
contain (wickedd has **Wants=wickedd-nanny**, wickedd-nanny
**After=wickedd**): every service on such a loop would wait for the
next, and none would start. Once a load or reload has installed its
services, slinit looks for such loops and drops one ordering edge a
systemd unit declared on each, with a warning naming the loop, as
systemd drops an ordering job on a cycle. A loop on which no systemd
unit declared an ordering edge (a slinit description's **before:** or
**after:**, or dependencies alone) refuses the load instead, as dinit
refuses it, and what the load brought in for it is unloaded again.
A **Wants=** on such a loop that its unit does not order, as wickedd's, is
taken as **wants:**, which waits for nothing, and no ordering is dropped.
Since 4.24.0 that holds for a longer loop as well (rpc-statd, with
rpc-statd-notify and nfs-server); it was refused, depending on which of
its units was loaded first.

Links in *NAME.service.wants/*, *.requires/* and *.upholds/*, which are
dependencies to systemd too, are not read; since 4.22.0 a warning names
each one that the unit file does not ask for as well.

The sockets of a *.socket* unit are opened for a service that becomes
**type** = *process*, not for a **Type=oneshot** or *forking* one, which
is a warning (since 4.22.0).

The unit's drop-ins are applied on top of it, found in the same
directories as systemd finds them: *NAME*.service.d/\*.conf, the
dash-prefix directories (*foo-.service.d* for *foo-bar.service*), the
template's for an instance, the same for each other name of the unit (a
symlink to it in one of these directories, so *dbus.service.d* is read for
*dbus-broker.service*; since 4.23.0), and the top-level *service.d*. Of
files of one name the first found in that order is read, for the unit's
own names in the higher-priority directory first,
a symlink to */dev/null* masks it, and the files apply in the order of
their names, so an override written by **systemctl edit** takes effect
(since 4.1.0).

Directives with no slinit equivalent are reported to the log at
warning level rather than dropped silently, naming the unit and the
directive. Use **slinit-systemd-convert**(8) to see the same notes on
a terminal, and to produce an editable slinit file when a unit needs
hand-finishing. Both paths share one translation, so a unit runs the
same whether loaded directly or converted first.

### User instances

A user instance (**slinit -u**) reads user units, as **systemd \--user**
does (since 4.14.0). Until then it searched the system unit directories,
so a name resolved to */usr/lib/systemd/system* and a system service ran
under the user's name, while the user units packages ship (pipewire,
wireplumber, gpg-agent, dbus-broker, xdg-desktop-portal ...) were never
found. The search path is systemd's **User Unit Search Path**, highest
priority first, each directory only if it exists:
*$XDG_CONFIG_HOME/systemd/user* (*~/.config/systemd/user*),
*$XDG_CONFIG_DIRS/systemd/user* (*/etc/xdg/systemd/user*),
*/etc/systemd/user*, *$XDG_RUNTIME_DIR/systemd/user*,
*/run/systemd/user*, *$XDG_DATA_HOME/systemd/user*
(*~/.local/share/systemd/user*), *$XDG_DATA_DIRS/systemd/user*
(*/usr/local/share*, */usr/share*), */usr/local/lib/systemd/user* and
*/usr/lib/systemd/user*. Drop-ins and a service's socket, timer and
path units come from the same directories. A user instance has no
init.d fallback: an init.d script is a system service.

The unit is translated as the user manager translates it:

- **%t**, **%S**, **%C**, **%L**, **%E** are *$XDG_RUNTIME_DIR*,
  *$XDG_STATE_HOME* (*~/.local/state*), *$XDG_CACHE_HOME* (*~/.cache*),
  *$XDG_STATE_HOME/log* and *$XDG_CONFIG_HOME* (*~/.config*), and
  **%h**, **%s**, **%u**, **%U**, **%g**, **%G**, **%D** the user's home,
  shell, name, UID, group, GID and *$XDG_DATA_HOME*. An XDG variable
  counts only when it is an absolute path. Without *$XDG_RUNTIME_DIR*
  **%t** is left as written, with a warning.
- **runtime-directory**, **state-directory**, **cache-directory**,
  **logs-directory** and **configuration-directory**, of a unit's
  **RuntimeDirectory=** and the like as of a native description, are
  made under those same roots; one whose root the instance does not
  have (*runtime-directory* without *$XDG_RUNTIME_DIR*) refuses the
  load.
- **User=** and **Group=** naming the instance's own user and primary
  group are left out with a note; another user or group refuses the
  unit, which systemd's user manager could not start either.
  **DynamicUser=yes** refuses it, as systemd does.
- A unit without **WorkingDirectory=** runs in the home directory,
  when it exists; **WorkingDirectory=~** is the home directory.
- **WantedBy=default.target** is the user instance's boot service, as
  **WantedBy=multi-user.target** is the system's:
  **slinitctl \--user enable** *NAME* adds it there.
- **Slice=** (and a native **slice**) is made under the instance's own
  cgroup, as **systemd \--user** makes *session.slice* and *app.slice*
  under *user@UID.service* (since 4.14.0; before, a user instance tried
  */sys/fs/cgroup/session.slice*, was refused, and warned at every
  start). That needs the cgroup delegated to the user: its directory,
  *cgroup.procs* and *cgroup.subtree_control* owned by the instance's
  user, as the system's **user-manager** service for
  **slinit-logind**(8) with **delegate** = ... leaves them, or
  **systemd-run \--user \--scope -p Delegate=yes**. Being able to write
  the cgroup is not enough: root's instance, and one started inside
  another manager's *init.scope*, get no slices. The instance then
  moves itself into an *init.scope* child, which cgroup v2 requires of a
  cgroup whose children get controllers, and hands the controllers it
  was given down to its slices. Without a delegated cgroup it says so
  once at start, slices are ignored, and its services run in its own
  cgroup, none of them with one of its own.

## RUNNING AS SYSTEM MANAGER / PID 1

When started as PID 1, slinit performs early init before opening the
control socket: console set-up, kernel-cmdline parsing,
*/proc*/*/sys*/*/run* / *devtmpfs* mounting, signal handling (see
**SIGNALS**), subreaper / orphan reaping, control-alt-delete handling, and a
boot-time clock guard (a compile-time floor plus a persistent
timestamp file at */var/lib/slinit/clock*) to avoid running with a
silently-reset RTC.

A shutdown stops the services in dependency order, dependents before
what they depend on. A service with **options = stops-last**
(**slinit-service**(5)) — the log daemon — is held, with what it
depends on, until every other service has stopped (since 3.22.0). If
the services have not all stopped within **\--emergency-timeout**, the
rest are killed. slinit then syncs the file systems, for as long as the
sync makes progress (since 4.22.0), and sends every remaining process SIGTERM
and SIGCONT, for one that is stopped. Those that have a terminal get a
SIGHUP too, which an interactive shell leaves on: once no process that
handles SIGTERM is left on a terminal, so that a program started from the
shell can save its work, or after half of **\--shutdown-grace**. One that
handles SIGTERM and not SIGHUP gets none (both since 4.23.0; systemd sends
the SIGHUP to all, at once). Where what holds the terminal ends on the
SIGTERM, as a terminal multiplexer does, its programs are hung up with it.
Then,
after **\--shutdown-grace**, SIGKILL, except a process of root's whose
*argv[0]* starts with **@**, the mark of a daemon the root file system
depends on (since 4.22.0; see https://systemd.io/ROOT_STORAGE_DAEMONS);
writes the part of the journal
logged after **slinit-journald**(8) stopped into a *shutdown-\*.journal*
file beside its own (since 3.22.0); runs the shutdown hook (waited for until it
exits; a process it leaves running in the background is not waited
for), unmounts,
syncs and makes the reboot, power-off, halt or kexec system call.

The unmounting goes round for as long as it gets somewhere (since 4.22.0):
a file system that holds the image of a loop device is unmounted once the
device is detached. Swap is disabled after the first round. What is still
in use at the end is remounted read-only and detached. As PID 1 of a
container or of any other PID namespace, even without **-o**, slinit leaves
mounts and swap alone (since 4.22.0).

In container mode (**-o**) the same supervision logic runs but
shutdown is replaced with a clean process exit, leaving teardown to
the container runtime. slinit then also exits when nothing is active any
more (see **EXIT STATUS**), but not while a **slinitctl restart** is
between its stop and its start (since 4.0.5).

In a container whose cgroup slinit may write (**podman run
\--systemd=always**, **docker run \--security-opt writable-cgroups=true**),
its PID 1 moves itself, and what else runs in that cgroup, into the
*init.scope* child at start, as systemd does, hands the controllers down
(*cpu* when a service first needs it), and makes **slice** cgroups beside it,
with their limits (since 4.24.0; before, a service with a limit in a slice
did not start there). It is the container's own cgroup also where the host's
whole */sys/fs/cgroup* is visible (no cgroup namespace), and when a service
of the container mounts the cgroup file system. Services without a cgroup
setting run in *init.scope*, and so does what **docker exec** starts.

The same is done where slinit runs as root in such a container without being
PID 1 (since 4.24.0): with **docker run \--init**, or started by a script or
by hand. It then moves every process of the container's top cgroup into
*init.scope*: PID 1, the shell or script that started slinit, and whatever
else runs there, not only its own services. A user instance
(**\--user**) moves nothing, nor does slinit where PID 1 is in another
cgroup than itself.

Processes that cannot be moved, of another PID namespace, are counted in the
log: while they are there limits may not apply. Where the cgroup is
read-only, the default of Docker and Podman, nothing is moved, and a service
with a limit starts with a warning that it runs without it. Where no slice
can be made, as in a *threaded* cgroup, slinit says so once and ignores slice
settings.

A container that runs as a non-root user (**docker run \--user**,
Kubernetes *runAsNonRoot*) usually cannot write under */run*: slinit
then logs that it could not create its control socket, its catch-all
log and */dev/log*, and runs the services without them. Give the
control socket a writable path with **-p** (for example
*/tmp/slinit.socket*) and pass the same path to **slinitctl -p**.

**Task limits.** slinit waits for its children without an OS thread
per child, so its thread count does not grow with the number of
services, output loggers or on-demand sockets (since 4.0.4). The Go
runtime ends the whole process when the kernel refuses it a thread — a
kernel panic for PID 1 — so slinit creates the threads it will need
later at start-up and keeps them idle: GOMAXPROCS + 16, but no more
than

* a quarter of the tasks its pids cgroup still allows (*pids.max*
  minus *pids.current*, the tightest level from its own cgroup up to
  the root, on cgroup v2 or through the v1 *pids* controller), and
* when **RLIMIT_NPROC** applies, an eighth of that limit or a quarter
  of what it leaves the user, whichever is less (every task of the user
  counts against it; it does not apply to root of the initial user
  namespace, and does to root in a rootless container).

When a limit that could be read cuts the reserve, GOMAXPROCS is lowered
by as much as the reserve lost, and at most to half the reserve, so the
runtime never wants more threads at once than it holds. When no pids
cgroup can be read and slinit is not PID 1 of a machine — a container
whose cgroup is not visible; a process started with the *container*
environment variable, or beside */.dockerenv* or */run/.containerenv*,
counts as a container even without **-o** — it reserves at most 8
threads (fewer if **RLIMIT_NPROC** says so) and leaves GOMAXPROCS as it
is unless that limit cut the reserve. The reserve is made after **\--wait-fd**
returns, in the cgroup the container manager has put slinit in. A container started with a small **\--pids-limit**
therefore still boots; give it room for the services as well as for
slinit's few threads.

**Datagram queue length.** As PID 1 of a machine (not in a container)
slinit raises *net.unix.max_dgram_qlen* to 5540, systemd's value, when
it is lower, before it creates */dev/log* and before any service runs
(since 4.16.0). A Unix datagram socket takes the limit when it is
created, and with the kernel's default of 10 every sender to a busy
*/dev/log* or notify socket waits; a *sysctl.conf* line comes too late
for sockets that already exist. A value already that high is left
alone. A lower value set later with **sysctl**(8) applies to the
sockets created after it.

**A panic in slinit.** As PID 1, a panic in slinit's own code, on
whichever goroutine, ends in
the crash path, not in an exit (which the kernel answers with
"Attempted to kill init!" and nothing synced): the message and the
stack of the goroutine that panicked go to */dev/console*, the crash
shell is offered when **slinit.crash-shell** is on the kernel command
line, every process is killed, the file systems are synced for as long
as the sync makes progress, and the machine reboots. The path cannot
be held up: its console writes do not block (the line that says what
happened is written first and has a second, as each later line has;
the stack has three, and on a console too slow for it is cut short),
each step has fifteen seconds before the reboot is forced, and the
hardware watchdog is fed only for as long as that time has not run
out, so a hang resets the machine; only the crash shell, once it has
started, is waited for. In a container
the message and the stack go to standard error and slinit exits with
status 111, the catch-all logger having been stopped first so that the
message is not lost in it. Before this applied to the main goroutine
only; a panic on any other one ended the process at once. What the Go
runtime calls a fatal error is not a panic and cannot be caught: two
goroutines writing one map at once, memory exhausted, a stack grown
past its limit, a deadlock of all goroutines. Those still end the
process at once, and for PID 1 that is the kernel panic. A crash while
a **poweroff** or **halt** is under way ends in that, not in a reboot. The exception is the code
that answers one client on the read-only socket or the metrics
endpoint, which anyone who can connect may talk to and which change
nothing: a panic there, in that code itself, closes that client's
connection, is logged as an error with its stack (the first three a
minute; the rest are counted, and all of them are in the
**slinit_recovered_panics_total** metric) and slinit carries on. One
that happens beneath it, inside the service manager, is a crash like
any other, and so is one in a command on the control socket. An slinit
that is not PID 1 dies of a panic with the Go runtime's own report, as
any program does.

**Machine ID and hostname.** Every journal event carries the machine
ID from */etc/machine-id*. An empty file, or one holding
`uninitialized`, is treated as no ID at all, as systemd does, and one
that is not 32 hexadecimal digits is reported; in both cases a
transient ID is used for the boot and slinit starts normally (since
4.0.4; before, such a file stopped slinit at its first service event,
which as PID 1 was a kernel panic and in a container an exit at
start). As PID 1, slinit sets the kernel hostname from the first line
of */etc/hostname* that is neither empty nor a comment, cleaned as
systemd's **hostname_cleanup** does (a trailing dot is dropped, so
`host.example.com.` becomes `host.example.com`); a name still invalid
after that is not set (since 4.0.4). If the kernel already has the
file's line verbatim (a container runtime sets it), it is left alone.
slinit's own events carry the hostname as it was then, and from the start
of the boot service on as it is at that moment (since 4.24.0);
**slinit-journald** follows every change (since 4.24.0).

## LOGGING

slinit logs to two facilities: the *console* (standard output, which
may be a real console or a redirected file) and the *main log* (the
syslog facility by default, or a file if **\--log-file** is given).
Log levels, lowest to highest: **debug**, **info**, **notice**,
**warn**, **error**. **none** silences a facility entirely.

Service-state messages (started, stopped, failed) are notice-level for
success, error/warn for failure (warn for transitive failures caused
by a dependency). With **-q** they are suppressed; with
**\--console-level** you can re-enable just one severity.

## KERNEL COMMAND LINE

When running as PID 1 on Linux, kernel-cmdline tokens not consumed by
the kernel are passed to slinit as argv. To avoid surprising
interactions with bootloader options like `auto`, slinit only treats
"naked" tokens as service names when they are recognised (**single**
maps to a *runlevel-single* service, if defined). As in dinit, every
token beginning with `-` is an option wherever it appears: a naked
token does not end option parsing, so `splash -t rescue` honours
**-t**. After **-m** (**\--system-mgr**) or **-o** (**\--container**)
the line is taken to be written for slinit, and every naked token
*after* it is a service name; tokens before it are still filtered.
**-s** (**\--system**) only selects system mode, which PID 1 is in
anyway: it is not sysvinit's single-user switch (use **single**) and
never makes naked tokens service names. A `--` that reaches slinit is
an unknown option. An option slinit does not know
(sysvinit's `-z`, `-h`), one of its own left without its value
(sysvinit's `-b`, `-a`), a value that does not parse, or an empty
token is reported and ignored, and the rest of the line is still
read; dinit refuses these, but PID 1 must boot. An empty value
(`--devtmpfs-path=`, `--banner ""`) is a value: it switches the option
off, as anywhere else. Tokens of the form *KEY*=*VALUE*
that are not slinit options are exported into the service environment
instead of being processed as arguments.

To force a specific service name regardless, prefix it with **-t**
(or **\--service**) — that form is always honoured.

Recognised **slinit.**-prefixed selectors:

* **slinit.rescue** / **slinit.emergency** — rescue / emergency mode
  target selection (also honours bare **rescue** / **emergency** /
  **single** / **s** / **1** for sysvinit compat).
* **slinit.debug-shell** — arm a persistent sulogin on a secondary VT.
* **slinit.confirm-spawn** — prompt before each service is brought up.
  A prompt left unanswered for 30 seconds starts the service.
* **slinit.crash-shell** — on a panic of PID 1, on any goroutine, drop
  to sulogin on the console before the emergency reboot.
* **slinit.passwordless-shell** (since 4.22.0) — where **sulogin**(8) is
  missing, let the shells slinit opens itself be a root shell that asks
  for no password: rescue and emergency mode, the debug and crash shells,
  the shell of the boot menus and the one after a failed switch-root.
  Without it there is no such shell then, and slinit says why; rescue and
  emergency mode reboot. For an image without accounts, or a console
  only its owner can reach.
* **slinit.debug** — verbose console logging: debug level, with the
  compact boot console replaced by the full timestamped log stream.
* **slinit.quiet**, or the bare token **splash** — a quiet boot: no
  boot banner and no **[OK]** / **[FAIL]** boot console, so slinit's
  output does not overwrite a splash screen. Messages still reach the
  journal.
* **slinit.log-level=**\<level\> — systemd.log_level parity.
* **slinit.cond=**\<name\>[,\<name\>...] — set one or more boot
  conditions matched by **condition-boot-cond=** in service files
  (see **slinit-service**(5)). Multiple **slinit.cond=** tokens are
  merged; **finit.cond=** is honoured as a parity shim.
* **slinit.reboot-watchdog** — arm the hardware WDT at shutdown
  (finit-parity for embedded boards whose SoC reboot(2) is
  unreliable).
* **systemd.condition_first_boot=**\<bool\> — whether this boot is a
  first boot, for **condition-first-boot** (**slinit-service**(5)),
  whatever */etc/machine-id* says (since 4.25.0).
* **slinit.reboot-delay=**\<N\> — sleep N seconds between the
  shutdown-hook and the reboot syscall. Clamped to [0, 60].
* **slinit.panic-after=**\<N\> — panic PID 1 after N seconds, for
  testing **slinit.crash-shell**. Only honoured by builds made with the
  *paniconce* build tag (the demo image); ignored otherwise.

### System credentials

Since 4.25.0 slinit as the machine's PID 1 takes the credentials the
machine was started with, from the places systemd does, so a host image
configured for one works with the other:

* **systemd.set_credential=**\<name\>:\<value\> and
  **systemd.set_credential_binary=**\<name\>:\<base64\> on the kernel
  command line, which every user can read: not a place for a secret;
* SMBIOS OEM strings (type 11) *io.systemd.credential:NAME=VALUE* and
  *io.systemd.credential.binary:NAME=BASE64*, as QEMU's
  *-smbios type=11,value=...* passes;
* QEMU's *-fw_cfg name=opt/io.systemd.credentials/NAME,...*, when the
  *qemu_fw_cfg* driver is there before slinit starts: built in, or loaded
  by the initramfs. slinit loads no module for it.

When two have the same name, fw_cfg goes before SMBIOS, and both before
the command line. **systemd.import_credentials_filter=** takes globs,
separated by commas; from fw_cfg and SMBIOS only what matches one is then
taken. **systemd.import_credentials=no** takes none at all, the command
line's included. In a confidential VM, where the host is not trusted, nothing is
taken from either. All of them together may have 1 MiB, counted in pages.

They are kept in */run/credentials/@system*, a read-only tmpfs only root
can read, through a soft reboot too. Services get them with
**load-credential**, **import-credential** and **condition-credential**
(see **slinit-service**(5)). A slinit that was given a
*$CREDENTIALS_DIRECTORY*, as a container manager does, has those instead.

## SIGNALS

| Signal | PID 1 | Container mode | Otherwise |
|---|---|---|---|
| *SIGTERM*, *SIGINT* | reboot | halt (exit) | stop services and exit |
| *SIGQUIT*, *SIGUSR2* | power off | power off (exit) | stop services and exit |
| *SIGRTMIN+3* / *+4* / *+5* / *+6* | halt / power off / reboot / kexec | the same, ending in exit | stop services and exit |
| *SIGUSR1* | re-open the control socket | the same | the same |
| *SIGPWR* | run the power hook (since 2.6.1); see **POWER EVENTS** | the same | the same |
| *SIGHUP* | logged, otherwise ignored | the same | the same |
| *SIGCHLD* | reap orphaned children | — | — |

*SIGINT* is also what the kernel sends PID 1 for Ctrl+Alt+Del. A
signal-driven shutdown can be refused by */etc/slinit/shutdown.allow*
(see **FILES**). *SIGPWR* never shuts anything down on its own.

A shutdown signal received while a shutdown is already in progress
escalates instead: the second cuts the remaining emergency timeout to a
quarter and logs the services still blocking; the third kills every
remaining process and forces the exit.

## POWER EVENTS

UPS daemons — **nut**, **apcupsd** and the like — tell init that mains
power has gone by sending *SIGPWR* to PID 1 and leaving a single
character in */run/powerstatus*:

* **F** — mains lost, the UPS is carrying the load
* **O** — mains restored
* **L** — mains lost and the battery is nearly out

*/var/run/powerstatus* and */etc/powerstatus* are accepted as fallbacks,
in that order. sysvinit's own manual documents */etc/powerstatus*, but
its code has preferred */var/run* since 2010; slinit reads the newest
spelling first. Anything that is not **F**, **O** or **L** — including a
missing or unreadable file — is treated as **F**, which is sysvinit's
documented behaviour and the safe direction to be wrong in.

The file is **removed** once read. The status is an event, not a state:
the daemon writes it and then signals, so a file left in place would
make the next *SIGPWR* replay a power failure that had already been
handled.

slinit then runs the first executable it finds of

*/etc/slinit/power-hook*, */lib/slinit/power-hook*

with one argument — *failing*, *ok* or *low* — and does nothing else.
**No automatic shutdown, not even on a low battery.** What a machine
should do when its UPS is draining is a policy decision: finish the
transaction in flight, flush a cache, power off, or ignore it because
another host owns that decision. An init system that picks one silently
will be wrong on some machine in the most expensive way available. One
line inside the hook settles it:

    #!/bin/sh
    # /etc/slinit/power-hook
    case "$1" in
        low)     slinitctl --system poweroff ;;
        failing) logger -t ups "on battery" ;;
        ok)      logger -t ups "mains restored" ;;
    esac

The hook runs beside the event loop, so a slow hook delays nothing
else, including a shutdown it asks for. Hooks never run two at a time:
a *SIGPWR* that arrives while the hook runs makes it run once more
afterwards, reading the status file then, and any further ones before
that run starts are folded into it.

A hook that is absent, not executable, or exits non-zero is logged and
otherwise ignored — by the time it runs the power event has already
happened and there is nothing left to abort. A *SIGPWR* that arrives
while a shutdown is already under way is ignored without consuming the
status file.

Note that sysvinit's manual calls *SIGPWR* and */etc/powerstatus*
discouraged, pointing at its own control channel instead. slinit accepts
the signal because that is what UPS daemons actually send; its own
recommended path is the control socket, which a daemon can reach with
**slinitctl**(8) directly and which carries more than three letters of
information.

## ENVIRONMENT

The following environment variables are exported into the start
environment of every service spawned by slinit:

* **SLINIT_SERVICENAME** — the service's name as known to slinit
* **SLINIT_SERVICEDSCDIR** — the directory the service file was
  loaded from (set only when not synthesised)

The boot environment may be set up via **\--env-file**, *!*-prefixed
directives in that file, or *KEY*=*VALUE* tokens on the kernel
command line.

slinit itself reads two variables, both affecting only what it prints
on the console:

* **EINFO_COLOR**=*no* — suppress colour everywhere slinit colours its
  output, the boot-failure prompts included (since 2.5.0).
* **TERM**=*dumb* — same effect. An *unset* TERM does **not** disable
  colour on the rescue prompts: the kernel hands PID 1 no environment,
  so TERM is normally unset at exactly the moment those prompts are on
  screen, and */dev/console* understands ANSI regardless of whether
  anyone named it.

## FILES

*/etc/slinit.d*, */run/slinit.d*, */usr/local/lib/slinit.d*, */lib/slinit.d*
:   Default service description directories for system mode. Searched
    in this order; the first match wins.

*$XDG_CONFIG_HOME/slinit.d*, *~/.config/slinit.d*, *$XDG_RUNTIME_DIR/slinit.d*, */etc/slinit.d/user*, */usr/lib/slinit.d/user*, */usr/local/lib/slinit.d/user*
:   Default service description directories for user mode. The
    runtime one (only when *XDG_RUNTIME_DIR* is set) is where
    **slinitctl --user run** writes transient services.

*/etc/systemd/system.control*, */run/systemd/system.control*, */etc/systemd/system*, */run/systemd/system*, */usr/local/lib/systemd/system*, */usr/lib/systemd/system*, */lib/systemd/system*
:   systemd units the system instance loads directly, in this order.

*~/.config/systemd/user.control*, *$XDG_RUNTIME_DIR/systemd/user.control*, *~/.config/systemd/user*, */etc/systemd/user*, *$XDG_RUNTIME_DIR/systemd/user*, */run/systemd/user*, *~/.local/share/systemd/user*, */usr/local/lib/systemd/user*, */usr/lib/systemd/user*
:   systemd units a user instance loads directly (since 4.14.0; the
    full order, with the *$XDG_CONFIG_DIRS* and *$XDG_DATA_DIRS* ones,
    is under *User instances*).

*/etc/slinit.conf.d*
:   Default conf.d overlay directory. Files dropped here override
    matching settings on top of any service description.

*/etc/slinit/environment*, */etc/dinit/environment*
:   Environment file read at start-up when **\--env-file** is not
    given, in any mode; the first that exists is used, and a missing
    file is not an error.

*~/.config/environment.d/\*.conf*, */etc/environment.d/\*.conf*, */run/environment.d/\*.conf*, */usr/local/lib/environment.d/\*.conf*, */usr/lib/environment.d/\*.conf*
:   Variables for every service of a user instance (since 4.23.0), as
    **systemd \--user** reads them (environment.d(5)); a system instance
    does not. *$XDG_CONFIG_HOME* takes the place of *~/.config* when it
    is an absolute path. The files are read in the order of their names,
    whatever their directory; a file hides those of its name in the
    directories after its own, also when it is empty or a link to
    */dev/null*. The syntax is that of systemd's *EnvironmentFile=*, and
    a value may refer to variables set before it, or in slinit's own
    environment: `$NAME`, `${NAME}`, `${NAME:-default}` (*NAME* is unset
    or empty) and `${NAME:+other}` (it is neither); `$$` is a dollar
    sign. *NAME=* with nothing after it changes nothing. A file of more
    than 64 KiB is left out, and so is a value that expands to more than
    128 KiB, with a warning. They are read once, at the start of the
    instance.

*/etc/slinit/shutdown-hook*, */lib/slinit/shutdown-hook*, */etc/dinit/shutdown-hook*, */lib/dinit/shutdown-hook*
:   Run during shutdown, first executable path wins, with one argument:
    **reboot**, **halt**, **poweroff**, **soft** or **kexec**.

*/etc/slinit/power-hook*, */lib/slinit/power-hook*
:   Run when a UPS daemon signals a mains power change (since 2.6.1),
    first executable path wins. Invoked as

        power-hook failing|ok|low

    See **POWER EVENTS**. slinit takes no action of its own on a power
    event; this script is where the policy lives.

*/run/powerstatus*, */var/run/powerstatus*, */etc/powerstatus*
:   Where a UPS daemon leaves the reason for *SIGPWR*, read in that
    order and **removed** once read. One byte: **F**, **O** or **L**.

*/run/systemd/reboot-param*
:   An argument for the next reboot (since 4.6.0), as systemd keeps it:
    **slinit-logind**(8)'s *SetRebootParameter* writes it, and PID 1
    reads it as a reboot starts and passes it to the kernel with
    *LINUX_REBOOT_CMD_RESTART2*, unless the **reboot-argument** of the
    service action that caused the reboot set one. The file is removed
    once read, so it applies to one reboot.

*/etc/elogind/system-sleep/*, */etc/systemd/system-sleep/*, */usr/libexec/elogind/system-sleep/*, */usr/lib/elogind/system-sleep/*, */usr/lib/systemd/system-sleep/*
:   Scripts packages install for systemd's and elogind's sleep (since
    4.6.0): each executable is run as `script pre|post OPERATION`, after
    the sleep hook below on the way down and before it on the way up, all
    at once as systemd runs them, the whole pass bounded like the hook (a
    hung script is killed then, and does not hold up the others); their
    output is logged in name order. A name in */etc*
    overrides the same name under */usr/libexec* or */usr/lib*; an empty file or a link to
    */dev/null* there masks it. Hidden files and backup leftovers
    (*~*, *.rpmsave*, *.dpkg-old*, ...) are skipped, and a script not owned
    by root or writable by group or others, or in such a directory, is
    refused and logged. Without this a package's suspend script
    (power management, a driver workaround) stopped running when elogind
    was removed. Like the sleep hook below, they get
    *SYSTEMD_SLEEP_ACTION* set to the operation, as systemd sets it.

*/etc/elogind/system-shutdown/*, */etc/systemd/system-shutdown/*, */usr/libexec/elogind/system-shutdown/*, */usr/lib/elogind/system-shutdown/*, */usr/lib/systemd/system-shutdown/*
:   Scripts run as `script halt|poweroff|reboot|kexec` at the point
    systemd-shutdown runs them (since 4.6.0): the filesystems unmounted
    or read-only and synced, right before the reboot syscall. Not for a
    soft-reboot. Same precedence and masking as system-sleep.

*/etc/slinit/sleep-hook*, */lib/slinit/sleep-hook*
:   Run either side of a suspend or hibernate (since 2.5.1), first
    executable path wins. Invoked as

        sleep-hook pre|post suspend|hibernate|hybrid-sleep freeze|standby|mem|disk|hybrid

    The first two arguments are systemd's vocabulary, so a script
    copied from */usr/lib/systemd/system-sleep/* reads what it
    expects; the third is the raw kernel state for anything that
    needs to tell suspend-to-idle from S3, or *hybrid* for a hybrid
    sleep (since 4.6.0: hibernation with */sys/power/disk* set to
    *suspend*, which the hook runs inside of). A suspend-then-hibernate
    is a suspend and, if the RTC alarm ends it, a hibernate, each with
    its own pair of calls, so a script never sees *suspend-then-hibernate*
    as its operation, as it would under systemd.

    The *post* call is the first thing to run after the machine
    wakes, and runs even when the kernel write failed, so a *pre*
    hook that stopped something always gets its counterpart.

    Programs named with **slinitctl suspend \--using** (elogind's
    **SuspendByUsing**= and **HibernateByUsing**=, passed on by
    **slinit-logind**) run between the *pre* and *post* calls, in place
    of the kernel write (since 4.14.0); see **slinitctl**(8).

    A hook that exits non-zero is logged and otherwise ignored,
    matching systemd. Aborting the sleep would be worse on the
    hardware this is for: a laptop whose lid is shut and which then
    stays awake because a script failed cooks itself in a bag.

    This is the only place the kernel sleep write happens, which is
    what lets the hook bracket it — **slinit-logind**(8) routes its
    D-Bus *Suspend* through **slinitctl suspend** rather than
    writing sysfs itself, so a lid close and a CLI suspend get the
    same hooks. A single file rather than a directory of scripts,
    matching *shutdown-hook*; a hook that needs to fan out can
    source a directory itself.

*/etc/network/interfaces*
:   Debian/BusyBox network integration. When slinit runs as PID 1
    and this file exists AND **ifup**(8) is on PATH, slinit
    fork+execs `ifup -a` at end-of-boot (after the **system-up**
    hook point) and `ifdown -a --force` (or `-a -f` on BusyBox) at
    shutdown (before service teardown). Silent no-op when either
    prerequisite is missing — hosts using **networkd** /
    **dhcpcd** / **NetworkManager** / manual service files aren't
    affected. finit-parity. Loopback is brought up unconditionally
    via *SIOCSIFFLAGS* at very early boot so daemons that bind
    to *127.0.0.1* don't need to wait for network config.

*/etc/rc.local*, */etc/rc.local.d/\**
:   Legacy SysV/Debian/Alpine/Slackware compat: if executable, run
    once at end-of-boot right after the **system-up** hook point.
    Zero config — matches finit's contract. */etc/rc.local.d/\**
    drop-ins fire first (name-sorted, matches Debian rc-local.
    service convention), then the monolithic */etc/rc.local*.
    Per-script 5-minute timeout, non-fatal failures logged, output
    on the console. A process the script starts in the background
    (a daemon) is not waited for and is left running; its output
    is still logged. `SLINIT_HOOK_POINT=rc-local` in the env so a
    shared script can branch on the invocation path. A script, or
    the *rc.local.d* directory, that is not owned by root or is
    writable by group or others is skipped with a warning (a
    symlinked *rc.local.d* is refused; */etc/rc.local* may be a
    symlink, and its target is checked).

*/etc/slinit/hooks.d/&lt;point&gt;/\**
:   Operator-supplied scripts run at defined lifecycle points.
    Executable regular files only; ordered lexically by filename
    (`10-x` before `20-y`); one at a time; 30 s per-script timeout;
    non-zero exit is logged but doesn't abort. A process a script
    leaves in the background is not waited for. `SLINIT_HOOK_POINT`
    is set in the child environment. The point directory and each
    script must be owned by root and not writable by group or
    others, as sudo and cron require; anything else (a symlinked
    directory included) is skipped with a warning. Recognised points:
    **system-up** (fires when the boot service reaches STARTED),
    **system-down** (fires at the top of shutdown, before teardown),
    **switch-root** (fires at the top of switch-root, before
    initramfs teardown). finit-parity for its hook-script plugin.

*/etc/slinit/shutdown.allow*, */etc/shutdown.allow*
:   When present and slinit is PID 1 (not in container mode), a
    signal-driven shutdown — Ctrl+Alt+Del, *SIGTERM*, *SIGINT*, the
    real-time signals — goes ahead only if a user listed in the file
    (one name per line, **#** comments) is logged in according to
    utmp. An empty or unreadable file denies them all. Shutdowns
    requested through **slinitctl** are not affected.

*/run/slinit.socket*
:   Default control socket for system mode.

*/run/slinit-ro.socket*
:   Read-only socket of the system manager (since 4.12.0), beside the
    control socket under the same name with *-ro* (*path*.ro when
    **-p** gives a path not ending in *.socket*). Any local user may
    connect; it answers only the boot-time report (**slinitctl
    boot-time**) and, since 4.14.0, the service list (**slinitctl
    \--system list**, the **status** overview, **is-system-running**)
    and a loaded service's state and description (**status** *service*,
    through a find that never loads): names, states, types and how each
    service last stopped, with PIDs left out. No command line, environment, log or file is given there.
    It closes on anything else. At
    most 16 connections at once, 4 of them a user's (by the uid the
    kernel reports for the peer: a user with a range of subordinate
    uids can connect as several), each closed after 5 seconds or 8
    requests; the list is encoded at most every 250 ms, whoever asks. A user
    instance does not open one.

*/var/lib/slinit/clock*
:   Persistent timestamp updated periodically and at shutdown; used
    on the next boot as a clock floor when the RTC has reset.

*/run/slinit/catch-all.log*
:   Default catch-all log: stdout/stderr from services that did not
    redirect their own output.

*/run/slinit/kcmdline*
:   Snapshot of */proc/cmdline* taken during PID-1 init.

*/run/slinit/soft-reboot-snapshot.json*
:   Operator-intent snapshot written just before a soft reboot and
    consumed by the re-execed slinit via **\--restore-from-snapshot**.
    Lives on tmpfs so it does not survive a real reboot.

*/run/slinit-stall.stack*
:   Written when the scheduling lock has been held by one owner for
    longer than 30 seconds (since 2.7.1). Every state transition takes
    that lock, so a transition that cannot finish stops every service
    from starting or stopping and blocks the control connections that
    need it — a system that is up, idle and answers nothing. The file
    holds every goroutine's stack at that moment, and its path is named
    on stderr.

    The file is written before the stderr notice on purpose: the state
    machine logs while holding this lock, so if what is stuck is the
    console write then the notice is lost too and the file is the only
    thing left to read after a reboot.

    Its presence is not proof of a bug — an unusually long legitimate
    hold reports the same way, and the log says when the lock came free
    again or changed hands. A system-instance facility only (PID 1 or
    **\--container**); one line at boot says it is armed.

*/dev/watchdog0*, */dev/watchdog*
:   Hardware-watchdog character devices fed by slinit when running as
    PID 1 (see **\--watchdog-device**, **\--no-watchdog**). The kernel
    timer is disarmed via the magic-close byte (`V`) before any
    orderly shutdown so the reboot path is never truncated by a
    watchdog reset.

## EXIT STATUS

When run as a non-PID-1 service manager, slinit exits 0 on a clean
shutdown. As PID 1 it normally does not exit; on error before init it
exits with a non-zero status.

In container mode the exit status is the workload's:

* after a requested shutdown, the exit status of the boot service(s):
  their exit code if one exited non-zero, 128 + the signal number if
  one was killed by a signal, otherwise 0;
* when the boot service terminated on its own and nothing else was
  left, that same code — so a batch job that succeeds exits 0;
* when every service stopped because an operator asked
  (**slinitctl stop**), 0;
* when the services stopped without anyone asking and nothing ran to
  completion, 1 (boot failure).

The code is also written to */run/slinit/container-results/exitcode*
(and the shutdown type to *.../haltcode*) for whatever supervises the
container.

## SEE ALSO

Control and configuration:
**slinitctl**(8), **slinit-service**(5), **slinit-check**(8),
**slinit-monitor**(8), **slinit-supports**(8), **slinit-resource**(7).

Shutdown and login:
**slinit-shutdown**(8), **slinit-logind**(8),
**slinit-logouthookd**(8), **slinit-getty**(8),
**slinit-watchdogd**(8), **slinit-nuke**(8),
**slinit-killall5**(8), **slinit-fstab-decode**(8).

Journal:
**slinit-journalctl**(8), **slinit-journald**(8),
**slinit-journal-migrate**(8).

Containers:
**slinit-nspawn**(8), **slinit-machinectl**(8).

System setup:
**slinit-runner**(8), **slinit-cgtop**(8), **slinit-tmpfiles**(8),
**slinit-sysusers**(8), **slinit-checkpath**(8), **slinit-mount**(8),
**slinit-init-maker**(8), **slinit-seedrng**(8),
**slinit-binfmt**(8), **slinit-sysctl**(8), **slinit-inetd**(8),
**slinit-hostnamectl**(1), **slinit-timedatectl**(1),
**slinit-localectl**(1), **slinit-loginctl**(1), **slinit-hostnamed**(8),
**slinit-timedated**(8), **slinit-localed**(8),
**slinit-coredump**(8), **slinit-coredumpctl**(1), **slinit-inhibit**(1),
**slinit-detect-virt**(1), **slinit-cat**(1), **slinit-escape**(1), **slinit-delta**(1),
**slinit-ac-power**(1).

Compatibility with other init systems:
**slinit-start-stop-daemon**(8), **slinit-supervise-daemon**(8),
**slinit-fstabinfo**(8), **slinit-mountinfo**(8),
**slinit-einfo**(8), **slinit-shell-var**(1),
**slinit-svc-value**(1), **rc-service**(8), **rc-update**(8),
**rc-status**(8).

Migration from another init system:
**slinit-runit-convert**(8), **slinit-openrc-convert**(8),
**slinit-systemd-convert**(8), **slinit-sysvinit-convert**(8),
**slinit-immortal-convert**(8).

## AUTHORS

slinit is a Go reimplementation of dinit (originally written by Davin
McCall), with features ported from runit, s6-linux-init, OpenRC,
upstart, finit, launchd, immortal, sysvinit, and the service-manager
subset of systemd. Maintained by the sunlight-os project.
