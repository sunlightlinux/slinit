% SLINIT-SERVICE 5 "2026-07-20" "slinit" "Sunlight Linux"

# NAME

slinit-service - slinit service description file format

## SYNOPSIS

*/etc/slinit.d/*\*service-name*\*

## DESCRIPTION

Each file describes a single service. The filename is the service name.
Settings are written one per line as *KEY*=*VALUE* (or, for
dependencies, *KEY*:*VALUE* — see **DEPENDENCIES**). Lines beginning
with `#` are comments. Blank lines are ignored. Trailing whitespace is
stripped.

The format is backwards-compatible with **dinit** service files: every
dinit setting that has a meaningful counterpart in slinit is accepted
under the same name. slinit additionally accepts settings ported from
the service-manager subset of systemd, runit, s6-linux-init, OpenRC,
upstart, finit, launchd and immortal, as well as slinit-specific
extensions.

### Operators

**=**
:   Assign. The right-hand side replaces any previous value.

**+=**
:   Append. For list-valued settings (commands, dependencies, log
    processors, ...) appends to the existing list rather than replacing
    it. Only list-valued settings accept it (commands, hooks,
    **normal-exit**, **supplementary-groups**, **pass-environment**,
    **inherit-environment**,
    ...); **+=** on any other setting is a parse error.

**:**
:   The conventional form for the dependency keys (**depends-on**,
    **depends-ms**, **waits-for**, **prepared-by**, their **.d** forms,
    **before**, **after**): write `depends-on: network` and repeat the
    line for more targets.

**=** and **:** are interchangeable on every setting, as in dinit, whose
**dinit-service**(5) says there is no functional difference between
them: `waits-for = net` reads as `waits-for: net`, and `type: process`
as `type = process` (since 3.21.0; before, the other one was a parse
error). **+=** is accepted only by the settings
listed above; on any other it is a parse error ("invalid operator,
expected ...").

### Durations

Duration values are not parsed uniformly. **start-timeout**,
**stop-timeout**, **start-delay**, **hook-timeout**, **restart-delay**,
**restart-limit-interval**, **timeout-sec**, **timeout-abort-sec** and
**restart-max-delay** take plain decimal seconds (*10*, *0.5*) and reject
a unit. **ready-check-interval**, **runtime-max-sec** and the
**\*-pressure-threshold** settings require a unit (*500ms*, *30s*).
**job-timeout-sec**, **job-running-timeout-sec**, **restart-delay-step**,
**restart-delay-cap** and **restart-randomized-delay** accept either.

### Includes

**@include** *path*
:   Inline another file at this point. Relative paths are resolved
    against the directory of the file containing the directive. Up
    to 10 levels of nesting are allowed, and at most 256 includes in
    all for one description.

**@include-opt** *path*
:   Like **@include**, but missing files are silently ignored rather
    than producing an error.

### Variable substitution

Command, hook, path and service-name values undergo
environment-variable substitution at load time; descriptive text
(**description**, **author**), **run-as**, **supplementary-groups**,
numbers, durations and booleans are stored as written. *$VAR*,
*${VAR}*, *${VAR:-default}*, *${VAR-default}*, *${VAR:+alternate}* and
*${VAR+alternate}* are recognised, and in command settings *$/VAR*
expands with word splitting. Unset variables expand to the empty
string. Use *$$* for a literal dollar. The pseudo-variable *$1*
expands to the service argument (e.g. `getty@tty1` → `$1` = `tty1`),
or to nothing when there is none. **@include** paths expand plain
*$VAR* only.

**@meta** *text* lines are ignored metadata, except
`@meta enable-via` *service*, which names the default source service
for **slinitctl enable**/**disable**. Any other `@` directive is a
parse error.

### conf.d overlays

Files dropped into */etc/slinit.conf.d/*\*service-name*\*` are loaded
*after* the main service file using the same parser, so they may
override scalars or append (`+=`) to lists. Overlays do not need to
exist, and nothing stops one from changing the service type. For a
template instance *name*@*arg*, both *name*@*arg* and *name* are tried.
The overlay directories are set with **slinit**(8) **\--conf-dir**
(*none* disables them).

### .override files

A file named *\*service-name*\*.override* sitting in the **same
directory** as the service file is an upstart-style drop-in: it lets
an operator tweak a distribution-packaged service without editing the
shipped file (so package upgrades don't conflict). It is parsed with
the full grammar *after* both the main file and any conf.d overlays,
so it has the final say on scalar conflicts; `+=` still appends. The
override file is optional, but if present a parse error in it is
fatal. For templates the override sits next to the resolved base file
(e.g. *worker.override* for `worker@foo`) and applies to every
instance, with *$1* substitution still in effect.

## SERVICE TYPES (`type=`)

**process**
:   A long-running supervised process. slinit forks/execs **command**
    and tracks the resulting PID directly.

**bgprocess**
:   A daemon that backgrounds itself. slinit runs **command**, waits
    for it to exit, and then reads **pid-file** to find the daemon.

**scripted**
:   A service that has a one-shot start command (and optionally a
    one-shot **stop-command**); considered started once the start
    command exits successfully.

**internal**
:   A pseudo-service with no associated process; used for grouping
    dependencies (e.g. **boot**) or as a flag.

**triggered**
:   Like **internal**, but stays in *waiting* until **slinitctl
    trigger** fires it. Useful as a manual gate.

### Bundle (aggregate) services

**bundle-of**=*svc1*, *svc2*, ... (also accepts `:`; repeat the line to add members)
:   Marks the current service as an s6-rc-style bundle: it has no
    process, but starting it starts every named member, and stopping
    it stops them. Implies **type**=*internal* (an explicit different
    **type** is an error) — bundles are pure
    aggregation, not supervision. Members are looked up by name and
    joined as hard dependencies (**depends-on**) at load time.

    Member names may not begin with `.` (parser rejects it). Bundles
    may be nested. Reload of a
    bundle re-reads the member list; adds and removes propagate.
    Convenient for boot-time groupings like `system.target` or
    `all-network`.

        # bundle "network" bringing up wired + wireless + resolver
        type       = internal
        bundle-of  = wired, wireless, resolver

## HOW TO READ THIS PAGE

A directive introduced after slinit 2.4.2 carries a marker naming the
release it appeared in:

    **shiny-new-thing**=*yes*|*no*
    :   (since 2.5.0) Does the shiny new thing.

No marker means the directive predates that convention and is
available in every 2.x release (except **no-boot-marker**, 2.2.9+).
Service files are forward-compatible
only — a file using a directive introduced in 2.5.0 fails to load on
2.4.2, with a load error rather than a silent skip — so the marker is
what tells you the oldest slinit your configuration will run on. See
**STABILITY.md** for the full compatibility contract.

## CORE SETTINGS

**description**=*text*
:   Human-readable description.

**author**=*text*, **version**=*text*, **usage**=*text*
:   Optional informational metadata mirroring upstart's *author*,
    *version* and *usage* stanzas. Surfaced by **slinitctl status**
    when set; otherwise ignored. They do not affect service behavior.

**command**=*program* [*args*...]
:   Program to execute (for **process**, **scripted**, **bgprocess**).
    Quoting and escaping follow shell-like rules: single or double
    quotes group words, and a backslash takes the next character
    literally, inside quotes as outside. An empty pair of quotes is an
    empty argument (since 4.0.3, as in dinit; before, it was dropped).

**command-argv0**=*string*
:   Override the argv[0] presented to the exec'd binary. The kernel
    still exec's **command**[0] — only the name the child sees changes.
    Mirrors runit's *chpst -b* and Debian's *start-stop-daemon --startas*.
    Useful when the target inspects its own argv[0] (e.g. a shell that
    becomes a login shell when argv[0] starts with "-") or when a
    supervisor wants a distinct process name in *ps* output. Applies only
    to the main **command**; not to **stop-command**, hooks, or
    ready-check commands. **process** and **bgprocess** only.

**script** ... **end script**
:   Upstart-style inline shell sugar. A bare `script` line on its own
    opens a block; every following line is taken **verbatim** (leading
    whitespace preserved) until a bare `end script` line. The block is
    wrapped as `/bin/sh -c` *body* and becomes **command**, so it is
    mutually exclusive with **command** (specifying both is an error).
    The body undergoes the same load-time `$VAR`/`$1` substitution as
    **command**; use `$$` for a literal `$` (so a runtime shell
    variable must be written `$$VAR`). A missing `end script` is a
    fatal parse error.

**stop-command**=[**+**]*program* [*args*...]
:   Program run to stop the service. For **scripted** it is the stop
    script; for **process** and **bgprocess** it is run instead of
    sending **term-signal** (the stop timeout still applies). It runs
    with the service's **run-as** user and its sandbox and hardening
    settings; with the **+** prefix (since 4.0.3; see **The + prefix** below)
    it runs as root without them. For **process** it gets
    **SERVICE_RESULT** in its environment, as systemd's *ExecStop=*
    does: see **finish-command**; the main process is still running
    then, so not **EXIT_CODE** or **EXIT_STATUS**.

**reload-command**=[**+**]*program* [*args*...] (since 4.1.0)
:   What **slinitctl reload-signal** runs to have the running service
    re-read its own configuration, for a daemon that offers a command
    for it rather than a signal (*nft -f ...*, *avahi-daemon -r*,
    *apachectl graceful*). It runs as **stop-command** does, with the
    service's **run-as**, sandbox, environment and credentials, or as
    root without them with **+**, and *MAINPID* set to the main
    process. **slinitctl reload-signal** waits for it, bounded by
    **start-timeout** as systemd bounds **ExecReload=** by
    **TimeoutStartSec=** (**hook-timeout** without one), and fails when
    it exits non-zero; what it left running in its process group is
    killed when it ends. A stop or restart of the service ends a command
    still running (since 4.22.0), and the reload fails. A **reload-signal** set as well is sent after a
    command that succeeded. **type** = *process* and *bgprocess* (the
    daemon's pid is *MAINPID*), and *scripted* while it is started, with
    no *MAINPID*, as systemd leaves it unset for a oneshot (*nftables*,
    *apparmor*: the reload applies the rules again), bounded by its
    **start-timeout**, *0* (a converted oneshot's) meaning no bound, as
    systemd's; not when a condition skipped it. A service with
    **exit-type** = *cgroup* whose main process has ended is reloaded
    too, with no *MAINPID* (since 4.22.0). On another type it is a load
    error.
    systemd's **ExecReload=** with a command; its *kill -HUP $MAINPID*
    form is **reload-signal**.

**reload-post-command**=[**+**]*program* [*args*...] (since 4.8.0)
:   Runs once a reload has succeeded, systemd's **ExecReloadPost=**:
    after the **reload-command** and the **reload-signal**, whichever
    the service has; with **reload-notify**, once the service's
    *READY=1* has ended the reload. It runs as **reload-command** does
    (the same context, *MAINPID*, bound and types; **+** for root), and
    with **reload-notify** off **slinitctl reload-signal** waits for it
    and fails when it exits non-zero, as systemd fails the reload. With
    **reload-notify** nobody waits by then, and a failure is logged. A
    reload that failed runs none, and neither does a service with no
    **reload-command** or **reload-signal**, which has no reload to
    follow (**slinit-check** warns). A **reload-notify** service that
    reports the reload while its **reload-command** still runs gets no
    **reload-signal** after it, as in systemd, and the command waits
    for the **reload-command** to have succeeded. Only a reload asked
    of slinit runs it: unlike systemd, one the service starts by itself
    (a *RELOADING=1* nobody asked for) does not. For a cache to flush
    or a dependent daemon to tell once the new configuration is live.

**finish-command**=[**+**]*program* [*args*...]
:   Runit-style: a program executed *after* **command** exits, before
    a possible restart. It runs as the service's **run-as** user, or as
    root with the **+** prefix (since 4.0.3).

    For **type** = *scripted* and *bgprocess* (since 4.21.0; they never
    ran it before, and 4.15.0 to 4.20.0 warned about it) it runs once the
    service has ended: after the **stop-command**, or after a start that
    failed, timed out or was cancelled; for a *bgprocess* also when the
    daemon dies, before it is started again. The service is *STOPPING*
    meanwhile. A *scripted* service stays started when its **command**
    has ended, so a start that succeeds does not run it; the stop does,
    in a service without a **command** too.
    For any type, a start that launched nothing (a condition skipped it,
    the program could not be executed) is not followed by it.

    The exit is acted on — the service restarted, stopped or failed —
    only once it has finished, as systemd does with *ExecStopPost=*. It
    runs outside slinit's scheduling lock (since 4.0.3; before, every
    other service's starts and stops waited for it), and a stop that
    arrives while it runs waits for it too.

    It gets the variables systemd gives *ExecStopPost=*, after the
    service's own environment, which they override:
    **SERVICE_RESULT** is *success*, *exit-code*, *signal* or
    *core-dump* by how the process ended (a clean exit is exit code 0,
    a status **success-exit-status** lists, or **SIGHUP**, **SIGINT**,
    **SIGTERM** or **SIGPIPE**, systemd's clean signals for a daemon),
    read through **failure-conditions**: with *none* (what the converter
    writes for *ExecStart=-*) every end is *success*, as systemd's "-"
    makes it, and with *process-stops* none is. Or it is slinit's own
    verdict on the run, which comes first:

    *timeout*
    :   a start, stop or stop-command timeout, or **runtime-max-sec**, as
        in systemd; and **job-timeout-sec**, where systemd fails the job and
        leaves the service's result alone, but slinit fails the run.

    *watchdog*, *oom-kill*
    :   the watchdog, the **managed-oom** monitor, as in systemd.

    *exit-code*, *signal*, *core-dump*
    :   for a *scripted* service also when its **stop-command** failed
        after a start that did not, as systemd has it for **ExecStop=**;
        and by its **command** no signal is a clean end, as for a
        *oneshot*. A *bgprocess* daemon is not slinit's child: how it
        ended is not known, **EXIT_CODE** and **EXIT_STATUS** are unset,
        and the result is *success* unless slinit says otherwise.

    *health-check*
    :   a **healthcheck-command** that failed **healthcheck-max-failures**
        times in a row. It has no systemd counterpart.

    The verdict belongs to one run: a smooth recovery or an on-demand
    launch starts the next one without it. **EXIT_CODE**
    is *exited*, *killed* or *dumped*, and **EXIT_STATUS** the exit code
    or the signal's name without *SIG* (*TERM*, *RTMIN+2*); both are
    left unset for a process whose status slinit could not collect.

**pre-start-command**=[**+**]*program* [*args*...]
:   systemd-style *ExecStartPre=*: a program executed before the main
    **command** is forked; the fork waits for it. A non-zero exit fails
    the start. Runs after sandbox / required-paths checks but before
    fork+exec, so a failed pre-hook never leaves a half-started
    process behind. **+=** appends arguments. Process services only.

    The service is *STARTING* while it runs. A stop that arrives then
    kills it (its process group) and the start ends there, the service
    going *STOPPED* once the hook is gone.

    Like systemd's, it runs with the service's credentials: the
    **run-as** user and group and the **supplementary-groups**, the
    **working-dir** and the service environment (since 4.0.3; until
    4.0.3 it ran as root). A hook that needs root, such as one creating
    or chowning a directory under */run*, takes the **+** prefix, as
    systemd's *ExecStartPre=+* does:

        run-as = foo
        pre-start-command = +/bin/mkdir -p /run/foo

    The service's sandbox and hardening settings do not apply to it,
    with or without **+**.

**post-start-command**=[**+**]*program* [*args*...]
:   systemd-style *ExecStartPost=*: a program executed asynchronously
    right after the main process is forked — before readiness is
    confirmed, when a readiness protocol is configured. With
    **start-delay**, it runs once the delayed fork has happened. A
    non-zero exit is logged but does not fail the service. Useful for "service is up, notify
    something" hooks. **+=** appends arguments. Process services only.
    It runs with the service's credentials, or as root with the **+**
    prefix, as **pre-start-command** does (since 4.0.3; until 4.0.3 it
    ran as root).

    A run still going when the service is stopped, or when the next
    start launches its own, is ended then (its process group killed);
    otherwise **hook-timeout** bounds it. Before, a run outlived the
    stop of its service, and a quick stop and start had two overlapping.

**ready-check-command**=*program* [*args*...]
:   A program polled until it exits 0; the service is considered
    started only when the check passes.

    **hook-timeout** does not apply to it. One attempt may run for up to
    30 seconds (never past **start-timeout**), so a check that
    legitimately takes a while, such as `pg_isready -t 10`, still
    passes, and an attempt that hangs is killed and the check polled
    again. A check under way is also killed (its process group) when
    the wait for readiness ends — the start timing out, the process
    exiting, the service being stopped. Before, a check that hung was
    never polled again and outlived the service, one more with each
    restart.

**ready-check-interval**=*duration*
:   How often to retry **ready-check-command**, with a unit (*500ms*,
    *2s*); a bare number is rejected. Default *1s*. The check also runs
    once immediately, before the first interval elapses, so a service
    that is already ready does not wait for a tick.

**pre-stop-hook**=[**+**]*program* [*args*...]
:   Hook run before the stop signal is delivered (or the stop-command
    run), with the service's process ID as its last argument. It runs
    as the service's **run-as** user, or as root with the **+** prefix
    (since 4.0.3). The service is *STOPPING* while it runs. A start
    asked for meanwhile waits for the stop to finish and then starts
    the service again. If the process exits on its own while the hook
    runs, the exit is handled when the hook has finished, and no stop
    signal is sent.

**working-dir**=*path*
:   Working directory for the service. Without it the service starts in
    the directory slinit itself runs in: */* under PID 1 on a booted
    system, a container's *WORKDIR* when slinit is the container's
    PID 1. With a filesystem sandbox or a **protect-\*** setting that
    mounts, that directory is entered again by its path once the mounts
    are made, so it is the directory the sandbox shows there, and */*
    when the path no longer leads anywhere.

**run-as**=*user*[:*group*]
:   Drop privileges to *user* (and optionally *group*) before exec.
    Only the primary UID and primary GID are set — supplementary
    groups from `/etc/group` are NOT loaded automatically. Use
    **supplementary-groups**= to opt in explicitly, matching the
    principle of least surprise across sysvinit / OpenRC / systemd.
    *user* and *group* may be names or numeric ids. If either does not
    resolve when the service is loaded, a note goes to stderr and it is
    looked up again when the service starts — so a user that
    **slinit-sysusers**(8) creates earlier in the same boot works. If it
    still does not resolve then, the start fails; the service never
    falls back to slinit's own credentials (root, under PID 1).
    A number is taken as it is and need not have an entry, but for a
    numeric *user* without a *group*, whose primary group is looked up
    (since 4.23.0; before, every part had to have one).

    A **reload** of a running service leaves its process as it is. If
    *user* does not exist by then, or was changed to one that does not
    resolve, no new process is launched without a start: not by smooth
    recovery, and **cron-command**, the health check with its
    **unhealthy-command** and **log-processor** are skipped, with an
    error in the log. If the user
    database does not answer, or with an error, and **run-as** is as it
    was, smooth recovery goes on with the ids the service has. The next
    start looks them up in any case (since 4.23.0).

    The look-up at the start waits 30 seconds at most for a user
    database on a server (LDAP, sssd) that does not answer. The service
    is STARTING meanwhile, others go on, and a stop ends the wait (since
    4.23.0). The same goes for the names in **condition-user** and
    **condition-group**; one without an answer does not hold, negated or
    not.

    A running service that is reloaded takes a changed **run-as** at
    once: for a process launched again by **smooth-recovery** or for an
    on-demand client, and for its **stop-command**, **finish-command**,
    **reload-command** and other commands, as systemd's do after a
    *daemon-reload*. One that does not resolve at the reload launches no
    process (the run ends as failed when it would; a start looks the user
    up again), and the commands of the run still up keep the user they
    had.

    With a non-root *user*, the service's environment gets *HOME*,
    *USER*, *LOGNAME* and *SHELL* from that user's `/etc/passwd` entry
    (since 4.2.0), as systemd sets them for *User=*; see "Default
    variables" under ENVIRONMENT.

    In a template, *$1* (or *${1}*) is the instance's argument (since
    4.8.0), as systemd's *User=%i*: the template *user-manager* with
    **run-as** = *$1* runs *user-manager@1000* as uid 1000, which is how a
    system provides the per-user service managers **slinit-logind**(8)
    starts. Nothing else is expanded there (*$$* stays as written), and
    an argument that is empty, which would leave the instance running as
    slinit itself, or holds a *:*, which would choose the group, is
    refused. dinit reads **run-as** literally.

**supplementary-groups**=*grp1* [*grp2*...]
:   Space-separated list of group names (or numeric GIDs) installed
    as the child's supplementary group set before the **run-as** drop.
    Accepts `+=` to accumulate across lines. Unresolvable names are
    logged and skipped; a number is taken as it is, which allows
    namespace-managed GIDs with no `/etc/group` entry. Groups on a
    server that does not answer are looked up again at the start, as
    **run-as** is, which fails without an answer (since 4.23.0). Without **run-as** a service of
    root's, and its hooks, get these groups as well, as in systemd (since
    4.22.0; before, the setting did nothing then). A user's own slinit,
    which may not set groups, and a service with **namespace-user**
    and no **run-as** still ignore it.

    Example: a postgres service needing `ssl-cert` for
    `/etc/ssl/private` reads:

        run-as = postgres:postgres
        supplementary-groups = ssl-cert

**file-descriptor-store-max**=*N*
:   Enable the systemd-style file-descriptor store. At BringUp slinit
    creates a `$NOTIFY_SOCKET` (Unix datagram) at
    `/run/slinit/notify/`*service*`.sock` owned by the run-as user.
    The child can `sd_notify` packets like:

        FDSTORE=1
        FDNAME=upstream

    with one or more fds attached via SCM_RIGHTS; slinit keeps up to
    *N* of them. On the next BringUp the stored fds are prepended to
    `LISTEN_FDS` (with their FDNAMEs in `LISTEN_FDNAMES`), so a
    restart re-attaches the previous run's listening sockets without
    dropping connections.

    The service can also drop stored fds: `FDSTOREREMOVE=1` with
    `FDNAME=`*name* removes those named *name*, and
    `FDSTOREWIPE=`*glob* removes those whose names match a shell glob
    as **fnmatch**(3) does with no flags (`*` removes all of them,
    including names with a dot or a slash). **FDSTOREWIPE=** wins over
    the other two in the same message; an empty pattern, or one with a
    `:` or a non-printable character, is ignored. Fds attached to a
    removal are closed, not stored.

    An fd that is already in the store is not stored again. A reload
    that changes *N* applies at once; what the store holds beyond a
    lower *N* is closed, the newest first (both since 4.22.0).

    A full store takes a new fd in place of one whose other end is gone
    (a closed connection, a pipe nobody reads) unless that was stored
    with `FDPOLL=0`, and else refuses it (since 4.25.0).

    The store is emptied into the process that starts: one that wants an
    fd kept for the run after its own stores it again. systemd keeps it in
    the store as well.

    The store lives in slinit's memory and goes with it, but for a soft
    reboot with **file-descriptor-store-preserve**. `0` (default) disables the
    feature; an unconfigured service has no `$NOTIFY_SOCKET`.

**file-descriptor-store-preserve**=*yes*|*no*|*on-success*
:   Controls whether the fd store survives a service *Stop*.

    - *no* (default) — clear on Stop. A restart still preserves the
      store (the store is scoped to the service, not the transition).
    - *yes* — keep across Stop as well. `slinitctl start` after a
      manual stop re-attaches the same listeners.
    - *on-success* — keep only when the service stopped cleanly
      (exit code 0 or signalled by an administrative stop). A crash
      wipes the store so the next start reopens fresh sockets.

    With *yes* and *on-success* the store is also kept over a soft reboot
    (since 4.25.0): the listening sockets stay open while slinit and the
    services are replaced, and a client that connects meanwhile waits
    instead of being refused. The slinit that comes up must be 4.25.0 or
    later too: for an older one the store is closed, with a warning in the
    log, and the service opens its sockets again.

    Only meaningful when **file-descriptor-store-max** is greater
    than 0. Mirrors systemd's **FileDescriptorStorePreserve=**.

**dynamic-user**=*yes*|*no*
:   When *yes*, slinit allocates a transient UID/GID from a pool
    (default range 61184..65519, matching systemd) at every
    **BringUp** and releases it in **Stopped**. The UID exists only
    in slinit's memory — there is no */etc/passwd* entry. Per-service
    isolation features (**runtime-directory** chown, **credentials**
    file ownership) all see the same transient identity.

    The pool is per-daemon and does not survive a slinit restart —
    dynamic-user is an isolation feature, not a stable identity.
    Conflicts with **run-as**: at runtime the dynamic UID wins.

    A service gets the UID it held last in this pool when that UID is
    free, else the one its name hashes to, else the smallest free one,
    so the same service usually runs under the same UID.

    The service's **runtime-directory**, **state-directory**,
    **cache-directory** and **logs-directory** belong to whichever UID
    it runs as. At stop, before the UID goes back to the pool, each
    becomes *root*'s with mode 0700 (the service's GID kept, as a
    marker; a directory that was no longer the UID's becomes
    *root*:*root* with mode 1700 instead), so the next service the
    pool gives that UID to cannot enter it; root can. When one cannot be closed (another running
    service names it too, or the change fails) the UID is not given
    back: it stays reserved for the service, which gets it again at its
    next start, and is released at a later stop or at unload once every
    directory closes. The directories closed are the ones the UID was
    given, even after a reload changed the service's list; one a reload
    left to the service with dynamic-user turned off is not closed, and
    keeps the UID reserved. An unloaded **dynamic-user** service whose
    directory still cannot be closed keeps its UID reserved until the
    directory can be: when the service that runs on it stops or is
    unloaded, or at the next start of a dynamic-user service, slinit
    closes it and gives the UID back, once no process is left in the
    service's cgroup either (since 4.19.0; before, until slinit
    restarted).

    A process that outlives the service still runs under its UID: one
    that left the service's process group, or that **kill-mode** =
    *process* spared. While the service's own cgroup (**cgroup** or
    **slice** set) holds any process at the stop, the UID is likewise
    not given back; it stays reserved for the service and returns to
    the pool by itself once that cgroup is empty, also after the
    service was unloaded. A cgroup that cannot be read (anything but
    its being gone) keeps the UID held, and is logged once. When the
    pool is exhausted the error counts the UIDs held this way and names
    some of their services, and likewise those kept for a directory
    (since 4.19.0). **kill-all-on-stop** or **kill-mode** =
    *control-group* ends such processes with the service. While a UID
    is held this way the directories it was given, closed at the stop,
    are still its service's (since 4.19.0): another **dynamic-user**
    service naming one is refused at start, and a start without
    **dynamic-user** leaves what is in it; since that start opens the
    directory, the UID is from then on kept for the directory, until
    the service's next stop or unload closes it, and no longer
    returns by itself; when the service has been unloaded, slinit
    closes the directory and gives the UID back once the cgroup is
    empty and no service that is not stopped names the directory.

    At start, when a directory is owned by another UID (the service now
    runs under a different one), it is first closed (*root*:*root*,
    mode 1700: the sticky bit tells a directory slinit closed from one
    an administrator made root's and 0700), then what in it is the service's (owned by the UID that
    owned the directory before this start, by a UID of the pool, or
    already by the new UID) is re-owned to the new UID, and the
    directory gets its mode and owner last. When that earlier owner is
    not a pool UID (a **run-as** service turned dynamic), it is recorded
    on the directory (extended attribute
    *trusted.slinit.reown-prev*) for the duration, so a re-own that is
    interrupted resumes with it; on a file system that refuses the
    attribute, the directory keeps that owner, instead of being closed,
    until the re-own ends. Files of any other user (root's, a login user's) are left as
    they are. Symbolic links are re-owned as links, never followed;
    setuid/setgid bits and POSIX ACLs are dropped, as systemd does.
    A mount point inside the directory is not crossed (since 4.19.0;
    before, what was mounted there was re-owned as well, and a
    read-only mount failed the start): what is mounted there, the
    mount point included, keeps its owners, and one line gives their
    number. Mount the volume as the directory itself to have it
    re-owned. A mount is known by its mount id (Linux 5.8). Without
    one (an older kernel, or a seccomp filter around slinit that
    denies **statx**(2)) a directory whose device differs from the
    tree's is taken for a mount point and nothing else is; a file is
    never left for its device, which on overlayfs is its layer's and
    not its directory's. That fallback has limits: a bind mount of a
    directory of the same file system is crossed and what is in it
    re-owned, a bind mount over a single file is re-owned like any
    file, and a btrfs subvolume inside the directory is left like a
    mount point. A file with
    more than one hard link is re-owned only when all its links are
    inside the directory (since 4.19.0): one that has a name
    elsewhere may be another service's file linked in, keeps its
    owner, and one warning gives the number of such files
    (**slinit-check**(8) warns where *fs.protected_hardlinks* is 0).
    A link counts only in a directory that is *root*'s or the new
    owner's and that neither group nor other can write, where a
    process still running under the earlier UID cannot move it while
    the re-own goes on; a file with a link in a subdirectory of mode
    0775 or 1777 is therefore left even when all its links are
    inside. A directory that is the new UID's already counts only
    when nothing runs under that UID: when the UID came back to the
    service with processes left in its cgroup, only *root*'s
    directories count. For a take-over by a **run-as** account (below)
    slinit cannot tell whether the account has a process inside the
    directory: where *fs.protected_hardlinks* is 0, or the account
    could read and write the file, a running process of that account
    holding a hard link to a pool UID's file outside the directory
    can still have the file given to the account, by moving the link
    between directories it owns while the take-over runs. At most
    65,536 such files are remembered at a time;
    beyond that, further files with more than one link are left too,
    and the warning counts the links to them.
    Any entry that cannot be re-owned,
    or a tree more than 512 levels deep, fails the start, and the
    directory stays closed, so the next start walks it again; a tree
    that deep fails every start until the part the error names is
    removed by hand. Changing
    only the directory's group does not cause a re-own. (since 4.15.0)
    Each directory in the tree is given its new owner before it is
    read, so a process still running as the earlier UID adds nothing
    the re-own does not see, except in a subdirectory whose mode
    already let group or other write (modes are kept): files it
    creates there keep its UID.

    A start without **dynamic-user** (the same service after the
    option was turned off, or another service naming the directory)
    takes over a directory a dynamic-user service left, of any of the
    five kinds, **configuration-directory** included: one owned by a
    UID of the pool, one closed at a stop (*root*'s, group in the
    pool's range, no access for group and other), or one closed for a
    re-own that did not end (*root*:*root*, mode 1700). The directory
    is closed first, then every entry in it that a UID of the pool
    owns is given to the service's user and group (**run-as**; *root*
    without it) and loses setuid/setgid and its POSIX ACLs, and group
    and other write too when the new owner is *root* (and the sticky
    bit of a directory that would then be *root*:*root* with mode
    1700, which is how a closed directory looks); entries of any
    other owner are left as they are, links are not followed, mount
    points are not crossed, a file with a hard link outside the
    directory is left, and each
    directory is taken before it is read. The directory gets its
    configured mode and the service's owner last (also for a *root*
    service, whose directory is otherwise left with the owner it has),
    and one line is logged. Entries that are the service's own already
    are not touched, modes and ACLs included (a **run-as** account
    whose UID lies in the pool's range; **slinit-check**(8) warns
    about such an account). A take-over that cannot be completed fails
    the start and leaves the directory closed, and the next start goes
    on from there (a tree more than 512 levels deep fails that one
    too, and every start until it is removed by hand): one without **dynamic-user** completes the
    take-over; one with it re-owns the tree, with the entries the
    take-over had already given to the **run-as** user, whose UID is
    kept on the directory for the length of the take-over (extended
    attribute *trusted.slinit.reown-prev*). On a file system that
    refuses the attribute such a dynamic-user start leaves those
    entries the **run-as** user's. A directory owned by a pool UID that another service
    names as well is not taken over while that service is not stopped,
    or is stopped with its UID still reserved for it: its files are
    that service's, and only the directory itself is given its mode
    and owner, as before. The same holds for a closed directory whose
    UID is still kept for the service it was closed for (a directory
    that could not be closed beside it, or processes left in its
    cgroup). A directory that shows none of those three
    signs is never looked into: for it a start does what it always
    did. What a take-over gave to a **run-as** user a later
    **dynamic-user** start on the same directory re-owns again; what
    it gave to *root* stays root's (a re-own never takes root's
    files), so a dynamic-user service does not get back the files of
    a directory that a root service took over. (since 4.19.0)

    One case needs a hand. A take-over for *root* removes the sticky
    bit of a subdirectory with mode 1700 before it changes its owner,
    so that it never looks closed; a process still running under the
    pool UID can set the bit again in between. If slinit is killed, or
    the machine loses power, at that moment, before the mode is read
    again, that one subdirectory stays *root*:*root* with mode 1700
    and what is in it a pool UID's. Nothing is disclosed (nobody but
    *root* enters it), but every later re-own or take-over leaves it
    as a closed directory, naming it in the log, and the data in it is
    out of the service's reach. To recover, with the service stopped and no
    process of the earlier UID left: give the subdirectory and what
    is in it to the owner of the service directory
    (`chown -hR OWNER:GROUP DIR`) and clear the bit (`chmod -t DIR`),
    or remove it.

    A directory inside the tree that another service names as its own
    (**state-directory** = *app/data* under this service's *app*) is
    not entered while that service is not stopped (or is stopped with
    its UID still reserved for that directory): it and everything
    in it keep their owners, whichever UID that is, and the rest of
    the tree is re-owned around it. It is recognized by its device and
    inode as that service's start opened it, not by its path, so
    moving it inside the tree does not bring it into the re-own.
    A closed directory inside the tree (a stopped dynamic-user
    service's own, *root*'s with a group in the pool's range and no
    access for group and other; or one closed for a re-own that did
    not end, *root*:*root* mode 1700) is not entered either, by a
    re-own or by a take-over: it stays closed, with everything in it,
    until the start of the service that names it, which takes it over
    whole. Nobody but root reaches what is in it meanwhile, whichever
    service holds the UID it was closed for by then. The start logs
    one line for each such directory (the first 8, then their count),
    and one line with the number of other services' directories it
    left. The same holds at stop: a directory is not closed while
    another service that is not stopped names it or one inside it, or
    while processes left in the cgroup of a stopped **dynamic-user**
    service, whose UID is held for them, have that service's
    directory there (since 4.19.0).

    A re-own and a take-over run in slinit itself, before the
    service's process exists: they last as long as the tree is large,
    **start-timeout** does not bound them, and slinit starts and
    stops no other service meanwhile. They also run, with the same
    outcome on failure, when a stop-command or reload-command of the
    service is started, since those prepare the directories as the
    start does: a directory that came to show one of the signs while
    the service ran is taken over then. Measured on xfs with a warm
    cache, a walk takes 43 to 48 ms for every 10,000 entries, and a
    start of another service requested during the walk of a
    100,000-entry tree waited 825 ms. A walk happens only when the
    directory is not the starting UID's already. The POSIX ACLs of the
    directory itself are dropped along with those of the entries
    taken. While a directory is being walked it is closed, so a
    running service whose own directory lies inside it has no path
    into that directory for the duration (what it has open keeps
    working), and afterwards reaches it only as far as the outer
    directory's configured mode lets other users through. A service
    whose own script gives its directory back to an ID in the pool's
    range gets a take-over at every start. A **dynamic-user** re-own
    that leaves entries owned by *root* in the tree logs one warning
    with their number: the service cannot change those (a service
    running as root used the directory in between). What slinit
    knows of other services' directories is in its memory, like the
    pool: after it restarts or re-executes (a soft-reboot) the list
    is empty until those services start again.

    One directory named by two services. Two **dynamic-user**
    services cannot both own a directory: when the directory is owned
    by another UID and a second service names it too and is not
    stopped (or is stopped with its UID still reserved for it), the
    start fails with an error naming the directory, and nothing in it
    changes. A refused start leaves nothing behind: the directory
    keeps its owner and mode, the stop that follows does not close
    it, the UID goes back to the pool, and none stays reserved for a
    service that did not run (one kept since an earlier run stays
    kept). A stop-command or reload-command of a running service is
    not refused in that case; it runs with the directory left as it
    is, and one line is logged. A directory that is already the
    starting service's UID's, or that its own stop closed, is no
    conflict. A service without **dynamic-user** that names the
    directory of a running dynamic-user service starts: the files in
    the directory stay the dynamic service's, and the directory itself
    is given the configured mode and, with **run-as**, that user as
    its owner (a root service leaves the owner). The dynamic service
    goes on through what it has open and through whatever the mode
    lets other users do; once the directory is the **run-as** user's
    every start of the dynamic service is refused while the other one
    is not stopped, a restart included: an application with
    **dynamic-user** that shares its **logs-directory** with a
    **run-as** log shipper and is restarted, or crashes and is
    restarted by **restart**, while the shipper runs stays down until
    the shipper is stopped. Give each service a directory of its own,
    or run both under one **run-as** user instead of
    **dynamic-user**. (since 4.19.0)

    The **configuration-directory** is the administrator's and the
    service owns nothing in it. One that exists is left exactly as it
    is found, owner, group and mode (**configuration-directory-mode**
    is not applied to it), by the start and by the stop; one that is
    missing is created for *root*:*root* with
    **configuration-directory-mode** less group and other write. The
    service reads it as any other user does: with a mode that lacks
    o+rx a directory slinit creates is not readable by it, which
    slinit warns about at load and **slinit-check**(8) reports; give
    the mode o+rx, or prepare the directory yourself. It cannot write
    there; **state-directory** is for what it writes. An existing
    directory that other can write, or whose ACL lets a pool UID
    write, is the administrator's arrangement and is left so: files a
    service creates there stay as they are.

    Versions 4.15.0 to 4.17.0 gave the directory to the dynamic UID. A
    directory still owned by a UID of the pool is taken back at the
    next start, with **dynamic-user**, of a service naming it: it and
    every entry in it that a pool UID owns become *root*:*root* and
    lose setuid/setgid, group and other write and POSIX ACLs (links
    are not followed, entries of other owners are not touched), the
    directory keeps its mode less group and other write, and one line
    is logged. The directory is made root's and closed first, and
    each directory in it is taken before it is read, so a process
    still running as the old UID adds nothing meanwhile. A restore
    that cannot be completed fails the start, and the next start
    resumes it: until then the directory stays closed, *root*:*root*
    0700 and marked with the extended attribute
    *trusted.slinit.config-restore*, or, on a file system that refuses
    the attribute, *root*:*root* with mode 1000; in that second case
    it ends with **configuration-directory-mode**, less group and
    other write, not with the mode it had. A tree more than 512
    levels deep fails every start until the part the error names is
    removed by hand. After repairing such a directory by hand remove
    the mark (`setfattr -x trusted.slinit.config-restore` *dir*, or
    chmod it), else the next dynamic start takes it to root again. A
    directory given on purpose to an account whose UID lies in the
    pool's range is taken for such a leftover.

    Not covered: a legacy configuration directory is restored only
    by a start of a service that names it (to *root* with
    **dynamic-user**, to the service's own user without). One whose
    service was removed or is never started
    stays a pool UID's (**slinit-check**(8) warns about it, and about
    a directory still marked by a restore that did not finish; that
    mark is acted on by a **dynamic-user** start only), and one
    that was chowned back to root by hand is not looked into: check
    the tree yourself, `find /etc/`*name*` -uid +61183 -uid -65520`
    lists what the pool's UIDs own. During a restore a process of the
    old UID keeps writing through descriptors it already holds, and
    can create files in a subdirectory of another owner that other
    can write. A service with no cgroup of its own (neither
    **cgroup** nor **slice**) cannot be asked what it left running, so
    a process of it that left the process group keeps a UID the pool
    may give to another service. After a power
    loss or an unclean shutdown the
    directories were never closed, and until their service starts again
    another dynamic service may be given the UID that owns them
    (systemd's */var/lib/private* covers this case; slinit does not);
    the preference for a service's last UID is kept in memory and is
    lost when slinit restarts or re-executes, and when the service is
    unloaded with no UID kept reserved for it. A start without
    **dynamic-user** goes by what the directory itself shows, so it
    takes over nothing in these cases: a directory closed by 4.15.0 to
    4.17.0 that was not the stopping UID's, or for a re-own that did
    not end (*root*:*root* 0700, no mark; a **dynamic-user** start
    does walk these); one that someone chowned or chmodded by hand after the
    dynamic service left it; one whose owning account or group was
    given, by the administrator, an ID in the pool's range and is the
    service's own; and one shared by a dynamic-user service and a
    service without it, which the other one's start already made its
    own while the dynamic one ran (files the dynamic service wrote
    there stay its UID's, that UID stays reserved while slinit runs,
    and after a restart of slinit it is handed out again): do not
    share a directory between the two kinds. For such a tree,
    `find` *dir* `-uid +61183 -uid -65520` lists what the pool's UIDs
    own. A re-own leaves a
    running service's directory inside the tree alone as a whole:
    files an earlier UID of the outer service left in that directory
    stay that UID's until the inner service's own start re-owns its
    directory, or a re-own of the outer tree finds the inner service
    stopped and its directory not closed; and a service whose start has not
    reached its directories yet (it is still waiting for a dependency)
    is not known by them: a re-own made meanwhile walks its directory
    unless that is closed, and its own start takes the directory back
    (what the other service's user owns in it by then only when that
    user is not root). A closed directory inside a tree that no
    service names any more stays closed for good: open or remove it
    by hand. Do not give one service a directory
    inside another's unless they are meant to share it.

    Use for short-lived workers, sandboxed scripts, and anything
    that needs a non-zero UID but doesn't merit a permanent account.

**chroot**=*path*
:   `chroot()` into *path* before exec. **type**=*process* only; any
    other type refuses to load with it rather than run outside the jail.
    It cannot be combined with the filesystem sandbox (**private-tmp**, **private-devices**,
    **protect-system**, **protect-home**, the **\*-paths** options,
    **protect-proc**, **proc-subset**, **temporary-filesystem**) or with
    **protect-kernel-tunables**, **-modules**, **-logs**,
    **protect-control-groups** and **protect-hostname**: those apply to the host's paths, not the
    jail's, and the service refuses to load. With a sandbox option set,
    the jail is entered by slinit-runner, after its own setup.
    Only **command** runs in the jail: **stop-command**,
    **reload-command** and **reload-post-command** run with the service's
    other confinement on the host's file system, where systemd runs them
    in the **RootDirectory=** too. Since 4.23.0 a warning at load names
    them; the **+** prefix, which lifts the confinement as well, silences
    it.

**mount-api-vfs**=*yes*|*no* (since 4.10.0)
:   With **chroot**, mount the API file systems in the jail before the
    service enters it: a procfs of its own on */proc*, the host's */dev*
    and */sys* bound in, and an empty tmpfs on */run* (size 20%, as
    systemd's), all in a mount namespace of the service's own, so the
    host sees none of them: systemd's **MountAPIVFS=**. The mount points
    are created when missing; one that is a symbolic link is refused, so
    a user who can write the jail cannot make a mount land on a host
    directory. Without **chroot** it does nothing (**slinit-check**
    warns). Defaults to *no*; the unit converter turns it on for a unit
    with **RootDirectory=**, as systemd does.

**new-session**=*yes*|*no*
:   Place the service in a new POSIX session (`setsid`).

**lock-file**=*path*
:   Acquire an exclusive flock on *path* before exec; fail if held.
    Useful for "only one instance ever" semantics. **type**=*process*
    only; on any other type it is ignored, with a warning at load.
    (since 4.15.0) The file is opened as **logfile** is: never through a
    symbolic link a user other than root (or a user instance's own
    user) could have planted on *path*.

**umask**=*octal*
:   Initial umask for the service. Defaults to slinit's umask.

**term-signal**=*signal*
:   Signal sent on stop. Defaults to *TERM*. Aliases: **termsignal**
    (dinit), **stopsig** (OpenRC).

**send-sighup**=*yes*|*no* (since 4.1.0)
:   Send *SIGHUP* right after the stop signal, to the same processes
    (the main process, its process group unless **signal-process-only**
    or **kill-mode** = *process* or *mixed*, and the cgroup with
    **kill-mode** = *control-group*), so a shell or
    another process that only ends on a hangup goes at once rather than
    at **stop-timeout**. Not when the stop signal is *SIGHUP* itself,
    nor for the escalation's *SIGKILL*, nor when a **control-command**
    replaces the stop signal. **type** = *process* and *bgprocess*.
    Default *no*. systemd's **SendSIGHUP=**.

**reload-signal**=*signal*
:   Signal sent to the running process when the operator runs
    **slinitctl reload-signal** *service*. The intended use is the
    "tell the daemon to re-read its own config" idiom (e.g. nginx,
    sshd, syslog). No default — when unset, **slinitctl
    reload-signal** rejects the request with an explanatory error.

    For a service using readiness notification, slinit checks at
    readiness time whether the process has actually arranged for this
    signal, reading **SigCgt**, **SigBlk** and **SigIgn** from
    */proc/PID/status*, and logs a warning if it has not: a signal left
    at its default action **terminates** the service instead of
    reloading it, and one that is ignored makes the reload a silent
    no-op. The service still starts either way — the warning names the
    signal and the pid. systemd refuses to start such a service
    (*Type=notify-reload*, v262); slinit warns, because refusing would
    stop services that run fine today from starting at all.
    (since 3.2.2)

    Distinct from **slinitctl reload** *service*, which re-reads
    the slinit-side service description from disk (the slinit
    operator's view of the service) without touching the running
    process. The two operations address different layers; both can
    legitimately appear in the same operator workflow.

    Inspired by upstart's **reload signal** stanza.

**reload-notify**=*yes*|*no*
:   The service reports its reload done, as systemd's
    **Type=notify-reload** does (since 4.6.0), and a *Type=notify-reload*
    unit maps onto it: after **reload-signal** it sends `RELOADING=1`
    with `MONOTONIC_USEC=` (no older than the signal; **slinit-notify
    --reloading** adds it), then `READY=1`, and **slinitctl
    reload-signal** waits for that, for at most 90 seconds or what
    **-w** says, failing if it does not come. **--no-wait** does not
    wait. **slinitctl show** reports where the last reload is as
    *ReloadState=* (*signalled*, *reloading*, *done*). A process that
    ends cleanly on the way ends the reload where **remain-after-exit**
    keeps the service started. Requires
    *ready-notification = sd-notify*, and a **reload-signal** or
    **reload-command** to ask for the reload (**slinit-check** warns
    without one). Default *no*.

### The + prefix (privileged commands)

The command settings that stand for a systemd *Exec\*=* line take
systemd's **+** prefix, "run with full privileges" (since 4.0.3):
**pre-start-command** (*ExecStartPre=*), **post-start-command**
(*ExecStartPost=*), **stop-command** (*ExecStop=*),
**finish-command** (*ExecStopPost=*), **pre-stop-hook**,
**control-command-**\* and **exec-condition** (*ExecCondition=*).
The **+** goes directly before the program, `+/bin/mkdir`; a **+**
followed by a space, or alone, is an error. Such a command runs as
root, without the service's **run-as** user, group and
**supplementary-groups**, whatever **run-as** says; it keeps the
working directory and environment. A **stop-command**, the only one
of these started inside the service's sandbox, also goes without
the sandbox, the capability, securebits and no-new-privs limits,
the LSM contexts, the namespaces, the kernel-protection and
**restrict-**\* hardening, the personality and the seccomp filters;
its cgroup and resource settings stay, as in systemd.

**=** sets the command and whether it has **+**; **+=** appends
arguments and keeps it, so a **+** there is an ordinary argument
(a **+=** to a command not yet set starts it, **+** included).
systemd's other prefixes (**-**, **@**, **:**, **!**, **|**) are not
slinit syntax; **slinit-systemd-convert**(8) translates them. The
other commands (**command**, **ready-check-command**,
**cron-command**, **healthcheck-command**, **unhealthy-command**,
**env-generator**, **log-processor**) take no prefix and run as the
service's **run-as** user.

**What the sandbox covers.** **command**, **stop-command**,
**reload-command** and **reload-post-command** are started through
**slinit-runner**(8), inside the service's sandbox; with the **+**
prefix a **stop-command**, **reload-command** or
**reload-post-command** runs as root outside it, as said above.
With **sandbox-hooks** = *yes* so are **pre-start-command**,
**post-start-command**, **pre-stop-hook**, **control-command-**\* and
**finish-command**. Every
other command of the service (**pre-start-command**,
**post-start-command**, **finish-command**, **pre-stop-hook**,
**control-command-**\*, **exec-condition**, **ready-check-command**,
**cron-command**, **healthcheck-command**, **unhealthy-command**,
**env-generator**, **log-processor**) gets the **run-as** user and
groups, the working directory and the environment, and nothing else:
no mount namespace and none of the filesystem sandbox, no
**no-new-privs**, no capability bounding set, ambient capabilities or
**securebits**, no seccomp filter, none of the **protect-**\* and
**restrict-**\* hardening, no LSM label, and the host's namespaces.
Under **run-as** = *root* (or none) such a command is root without
limits, whatever the service's own confinement, and under another user
it may still run set-user-ID programs. An **extra-command** or
**extra-started-command** gets not even **run-as**: slinit runs it
itself, with its own credentials (root, under PID 1), working directory
and environment, when asked to over its control socket, which only
root can open (the read-only socket does not take the request).
systemd applies a unit's sandbox to every *Exec\*=* line; a unit
converted from systemd gets **sandbox-hooks** = *yes* for it, which
leaves its **exec-condition** less confined here than there. **slinitctl analyze security** scores the main command's
confinement only.

## ENVIRONMENT

**environment**=*KEY*=*VALUE* [*KEY*=*VALUE*...] (since 4.1.0)
:   Set variables in the service's environment, in the file itself. The
    words are quoted as a command's arguments are (*"MSG=two words"*),
    and nothing in them is expanded. **+=** adds, **=** replaces what
    earlier lines set. An **env-file** sets after them, so its value of
    a variable wins, as systemd's **EnvironmentFile=** overrides
    **Environment=**; **slinitctl setenv** wins over both. systemd's
    **Environment=**.

**env-file**=*path*
:   Read additional *KEY*=*VALUE* assignments from *path* before
    exec. Same syntax as **slinit**(8)'s **\--env-file**. **+=** (since
    4.15.0) adds a file after the ones named so far: the files are read in
    order, a later one overriding an earlier, as systemd reads its
    **EnvironmentFile=** lines; **=** replaces the list. A file that cannot
    be read is logged and skipped, and the others still apply; so is one
    larger than 1 MiB (since 4.21.0). Written **-**/*path* (since 4.22.0),
    a file that does not exist is skipped without the log line, as with
    systemd's **EnvironmentFile=-**.

**env-file-format**=*plain*|*systemd* (since 4.21.0)
:   How every **env-file** of the service is written. With *plain*, the
    default, a line is *KEY*=*VALUE* and the value is the rest of it,
    quotes included, with the **!** directives of **\--env-file**. With
    *systemd* the files are read as systemd reads an **EnvironmentFile=**:
    quotes around a value are removed, a backslash quotes the next
    character or joins two lines, a value in quotes may hold newlines, a
    line starting with **;** is a comment too, names that are not valid
    for a variable are left out, and *path* may be a glob pattern.
    Files such as */etc/sysconfig/* and */etc/default/* are usually
    written for this. Services read from systemd units and those
    **slinit-systemd-convert** writes have it. A file larger than 1 MiB
    is not read, in either format, which is logged (since 4.22.0 for
    *systemd*).

**env-dir**=*directory*
:   Read environment from `envdir`-style directory (one variable per
    file; filename is the variable name, contents the value). An
    empty file removes the variable. **process** services only. A
    directory with more than 4096 entries, or 1 MiB of names and values,
    is not read, and a value longer than 128 KiB is left out; both are
    logged (since 4.21.0).

**env-generator**=*path*
:   Executable that emits *KEY*=*VALUE* lines on stdout at start
    time. Merged after **env-file** and **env-dir** so it wins
    conflicts. A failing generator is logged and its output ignored;
    the start proceeds. **process** services only.

    The generator runs as the service's **run-as** user (it ran as root
    before), so that user must be able to execute it. It is bounded like
    the other hooks: past **hook-timeout** its process group is
    killed and the start goes on without its output, and output larger
    than 64 KiB counts as a failure. It runs outside slinit's scheduling
    lock (since 4.0.3), with the service in *STARTING*; before, it ran
    inside it, and a generator that hung held up every other service's
    start and stop for as long as it hung. For a service with an
    **exec-condition** the environment is computed before the
    conditions are checked, also outside the lock.

    It runs once per start (before **pre-start-command** when there is
    one, otherwise just before the fork). The environment computed then
    is the one the main process, the hooks and every
    **ready-check-command** poll of that start receive; before, the
    generator ran again for each hook and each poll. So a variable set
    with **slinitctl setenv** after the start reaches the hooks only at
    the next start, as it does the main process. A service without an
    **env-generator** is not affected: its hooks get the environment as
    it is when each one runs, **slinitctl setenv** included.

**pass-environment**=*NAME*...
:   Allow-list filter applied to the inherited environment, the
    **environment** and **env-file** variables and **slinitctl setenv**
    variables, unlike systemd's, which leaves *Environment=* alone (not to
    **env-dir** / **env-generator** output, which is merged
    afterwards). When set, only listed names are forwarded to the
    child. Empty value = drop
    everything. **SLINIT_SERVICENAME** and **SLINIT_SERVICEDSCDIR**
    are always forwarded regardless (dinit-compat query env vars), and
    so is the inherited **PATH**, as systemd's **PassEnvironment=**
    leaves the manager's PATH alone; **unset-environment** can still
    remove it.
    Repeatable via *+=*. Not what a systemd unit's **PassEnvironment=**
    becomes: see **inherit-environment**.

**inherit-environment**=*NAME*... (since 4.14.0)
:   The names of slinit's own environment variables the service
    inherits: what the kernel, the boot or a login session gave slinit
    itself. Every other one is left out. The service's **environment**,
    **env-file**, **env-dir** and **slinitctl setenv** variables are not
    affected, unlike with **pass-environment**. Set with no names, the
    service inherits none of them. The inherited **PATH** is kept, as with
    **pass-environment**; **unset-environment** can remove it. Names are
    checked when the description is read. Repeatable via *+=*. With both
    **pass-environment** and **inherit-environment** set, an inherited
    variable must be in both lists. A systemd unit's **PassEnvironment=**
    becomes this setting; an empty **PassEnvironment=** resets the list to
    an empty one, which inherits nothing, as in systemd.

**unset-environment**=*NAME*...
:   Explicit unset list; runs after **pass-environment** so a
    broad allow can be paired with a targeted strip.

**exec-search-path**=*path*
:   Override `PATH=` for the child. Replaces an existing PATH=
    entry rather than appending, so operators don't have to chase
    which duplicate wins. A command written without a slash that
    slinit's own *PATH* does not lead to (PID 1 often has none) is
    looked up in the one the service gets, this setting's or another,
    hooks included (since 4.22.0; before, only a service started through
    **slinit-runner** found it).

**standard-input-file**=*path* (since 3.1.6)
:   Read the service's stdin from *path*. The counterpart of **logfile**
    and **stderr-logfile**, which stdin had no file form of until now.

    The file is opened before the exec, so a path that does not exist
    **fails the start**. A service told to read a file that is not there
    should not come up reading an empty descriptor and look healthy.

    Mutually exclusive with **standard-input-text**,
    **standard-input-data** and **consumer-of**, all of which also fill
    fd 0. The combination is a load error rather than a precedence rule:
    a silent winner among three ways to fill one descriptor is how an
    operator ends up debugging the input they did not get.

**standard-input-text**=*string*
:   Baked stdin content for one-shot services (systemd's answer
    to runit's `data/`). **=** replaces any earlier value; *+=* appends
    on a new line.

**standard-input-data**=*base64*
:   Same as **standard-input-text** but the payload is base64-
    encoded so arbitrary bytes (including NULs) can be embedded.
    *+=* concatenates decoded bytes.

**Default variables** (since 4.2.0)
:   A service's process inherits slinit's own environment, which for
    PID 1 is what the kernel and the initramfs left: *HOME=/*, perhaps a
    *PATH*. On top of it slinit sets, as systemd does (systemd.exec(5),
    "Environment variables in spawned processes"):

    * *HOME*, *USER*, *LOGNAME* and *SHELL* from the `/etc/passwd`
      entry of the **run-as** user, when there is one and it is not
      root. Before 4.2.0 such a service saw slinit's *HOME=/*, so a
      daemon that keeps its files under *$HOME* looked in `/`. A user
      who is not in `/etc/passwd` but whom NSS knows (LDAP, sssd) gets
      them without *SHELL* (since 4.23.0; before, none), unless
      **run-as** is numbers only, user and group, which takes no
      look-up. Where several names have one UID, they are those of the
      name in **run-as**, with *SHELL* from its own line in
      `/etc/passwd` or not set (since 4.23.0; before, all were of the
      first line with the UID). A UID nobody has, or a
      **dynamic-user** one, gets none of them, and the start goes ahead.
    * *PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin* when the
      process would otherwise have no *PATH* at all, with or without
      **run-as**. A *PATH* from anywhere, slinit's own included, is left
      as it is.
    * *RUNTIME_DIRECTORY*, *STATE_DIRECTORY*, *CACHE_DIRECTORY*,
      *LOGS_DIRECTORY* and *CONFIGURATION_DIRECTORY*, for the kinds of
      directory the service has (**runtime-directory** and the others):
      the full paths, sorted, with a colon between two (since 4.22.0).

    These defaults rank lowest among the variables slinit sets: slinit's
    global environment (**\--env-file**, **slinitctl setenv-global**),
    **environment**, **env-file**, **env-dir**, **env-generator**,
    **load-options** = *export-passwd-vars* and **slinitctl setenv** all
    win over them; they win only over what is inherited from slinit.
    **pass-environment** does not filter them; **unset-environment**
    removes them like any other variable. They reach every command run
    for the service with its credentials: the main command,
    **pre-start-command**, **stop-command**, **finish-command**,
    **ready-check-command**, the other hooks and checks, and the
    **env-generator** itself.

**setenv** is also exposed at runtime via **slinitctl**(8).

The variables **SLINIT_SERVICENAME** and **SLINIT_SERVICEDSCDIR** are
always set in the service environment (see **slinit**(8)).

## DEPENDENCIES

slinit supports eight dependency kinds. These keys take the **:**
operator only (`depends-on: foo`); `depends-on = foo` is a parse
error. Repeat the line for several targets.

**depends-on**: *service*
:   Hard dependency. *service* must start before this one; if it
    fails, this one fails too.

**depends-ms**: *service*
:   Milestone dependency: *service* must reach *started* once, but
    its later state does not affect this one.

**waits-for**: *service*
:   Soft dependency: *service* is started too, and this one waits for
    it to start (or fail) before starting; its failure does not fail
    this one.

**wants**: *service* (since 4.21.0)
:   *service* is started too, and nothing is said about the order: the
    two start side by side, and neither the failure nor a stop of
    *service* touches this one. systemd's **Wants=** without **After=**.
    With **before**: *service* here, or **after**: *this service* there,
    this one starts first and *service* once it is up, which
    **waits-for** cannot give: it starts *service* first, and with
    **before** on the same service it is a cyclic dependency. *service*
    is released when this one stops, like any dependency, and stops too
    unless something else holds it. A missing *service* is an error, as
    for the other kinds.

    When this one's start fails, for any reason, or is stopped before it
    is done, a *service* that still waited (for this one's **before**,
    say) is started all the same, as systemd does: the two starts are
    separate. Nothing else holding it, it then counts as started by
    hand and stays up until it is stopped itself. Not so when this one
    is stopped because the last service that needed it let go of it, or
    in a shutdown: *service* goes with it then.

**prepared-by**: *service*
:   Hard dependency like **depends-on**, with one extra rule: each
    time this service restarts, *service* is restarted first. Use
    for per-execution prepare / cleanup steps that must run fresh
    every cycle (e.g. provisioning a tmpfs, refreshing credentials,
    rotating a sandbox). Avoid combining with `smooth-recovery=yes`
    — the restart cascade is what gives this dependency its value.

**before**: *service*
:   Ordering only: if both end up starting, this one starts before
    *service*. No forced activation.

**after**: *service*
:   Ordering only: if both start, this one starts after *service*.

**part-of**: *service* (since 4.1.0)
:   Not a dependency: this service neither starts with *service* nor
    waits for it. A stop asked of *service* (by **slinitctl stop**, by
    its own dependencies stopping, at shutdown) stops this service too,
    and so what depends on it; a restart of *service*, asked for or
    automatic, restarts this service if it is running, once *service*
    starts again (after its **restart-delay**). A crash of *service*
    that leaves it stopped leaves this service running, and so does a
    restart with **restart-mode** = *direct*. systemd's **PartOf=**.
    Add **after**: *service* for this one to start once *service* is
    up. *service* need not be loaded; the link is by name, so it holds
    across a reload of either. A loop of **part-of** restarts each
    service once.

**conflicts**: *service* (since 4.1.0)
:   Starting this service stops *service*, and starting *service* stops
    this one: either side may name the other. It orders nothing; the
    stop and the start run side by side, as in systemd. The stop is the
    one **slinitctl stop** makes, so what depends on the stopped service
    stops with it. If both are wanted at once, the one that starts last
    stays up, with each stop logged and its reason: two services that
    cannot run together should not both be dependencies of the boot.
    systemd's **Conflicts=**; by name, like **part-of**.

    Services with no process of their own can stop and start each other
    without a pause, as one with **always-chain** that conflicts with what
    it chains to. After 50 starts in a row the next start of that service
    fails, and the log names it (since 4.24.0; before, slinit did nothing
    else any more).

**on-failure**: *service* (since 4.1.0)
:   Start *service* when this one ends failed with no restart to come:
    its **restart** policy declined, or **restart-limit-count** ran out.
    "Failed" is what **failure-action** reads as failed, so the two
    agree, except that a start failed by a dependency's failure counts
    only with **failure-conditions** = *dependency-fails*, as systemd
    runs no **OnFailure=** for a dependency job. A clean exit, a stop
    that was asked for and the stops of a shutdown start nothing. Each
    service named is started this way at most 5 times in 10 seconds
    (systemd's default start limit), so services that name each other
    and keep failing come to rest; a service naming itself is skipped.
    systemd's **OnFailure=**; a template instance such as *notify@web*
    works, as *notify@%n.service* does in a unit.

    The commands of that run of *service* find in their environment, as
    the **OnFailure=** units of systemd do, which service ended and how
    (since 4.22.0): **MONITOR_UNIT** is its name with *.service*,
    **MONITOR_INVOCATION_ID** the id of the run that ended, and
    **MONITOR_SERVICE_RESULT**, **MONITOR_EXIT_CODE** and
    **MONITOR_EXIT_STATUS** what **SERVICE_RESULT**, **EXIT_CODE** and
    **EXIT_STATUS** are to a **finish-command**; the result is also
    *resources* for a start that failed before it had a process, and
    *dependency* for one a dependency failed. They win over variables of
    the same name set for *service*, stay over its automatic restarts,
    and are not there when it is started in any other way. systemd leaves
    them out when several units name the same handler; slinit knows which
    one started it.

    In the same way a run that a timer started (the **start-on-calendar**,
    **start-on-boot-sec**, **start-on-active-sec**, **start-on-unit-**\*,
    **start-on-clock-change** and **start-on-timezone-change** settings) or
    a watched path (**start-on-path-**\*) finds in its environment what
    started it, as a service started by a timer or path unit of systemd
    does (since 4.23.0): **TRIGGER_UNIT** is the service's name with
    *.timer* or *.path*, whether or not there is a unit file of that name;
    **TRIGGER_TIMER_REALTIME_USEC** and **TRIGGER_TIMER_MONOTONIC_USEC**
    are when the timer elapsed, in microseconds on either clock;
    **TRIGGER_PATH** is the path as the setting names it, or the one that
    matched **start-on-path-exists-glob**. They are there
    under the same conditions as the **MONITOR_** ones.

**on-success**: *service* (since 4.7.0)
:   The other half: start *service* when this one ends without failing,
    systemd's **OnSuccess=** (it fires when a unit enters *inactive*
    rather than *failed*). That is a clean exit, a stop that was asked
    for (the stop half of **slinitctl restart** included, as systemd's
    restart passes through *inactive*), a stop because a dependency
    stopped or failed, and an end **failure-conditions** does not count
    as a failure. Not a failure, an automatic restart (**restart** =
    *always* after an exit 0), the restart a dependency's restart passes
    on (unlike systemd, whose propagated restart goes through
    *inactive*), a start stopped or ended before the
    service was launched (still waiting for its dependencies), or the
    stops of a shutdown. Unlike **chain-to**, which needs the service to
    have ended on its own, a **slinitctl stop** fires it too.
    Shares **on-failure**'s limit of 5 starts in 10 seconds per service
    named, and its **MONITOR_** variables; a service naming itself is
    skipped. Not **restart** =
    *on-success*, which restarts this service.

**upholds**: *service* (since 4.1.0)
:   While this service is started, *service* is started whenever it is
    found stopped: when this one reaches *started*, and each time
    *service* stops, for any reason, a stop asked for included. Not a
    dependency: this service neither waits for *service* nor stops with
    it. At most 5 such starts in 10 seconds, so a service that cannot
    stay up comes to rest; one pinned stopped, one waiting out its own
    **restart-delay**, and anything during a shutdown are left alone,
    and the start is made only if an upholder is still up. An alternative to **restart** on *service* itself, kept by
    the service that needs it. systemd's **Upholds=**; by name, like
    **part-of**.

**propagates-reload-to**: *service* (since 4.7.0)
:   **slinitctl reload-signal** of this service (**systemctl reload**)
    also reloads *service*, with its own **reload-command** and
    **reload-signal**, and from there whatever *service* propagates to;
    systemd's **PropagatesReloadTo=**. Only a *service* that is started
    is reloaded, as systemd's try-reload: a reload never starts one. The
    reload propagates once this service's reload has run, whether it
    succeeded or not, and in the background, one service after another:
    the command answers for this service only. A *service* whose reload
    fails is logged and still passes it on, as systemd queued the whole
    chain up front; one that has neither a reload-command nor a
    reload-signal, or no process, is logged and passes nothing on. Each
    service is reloaded once per command, a cycle included. Unlike
    systemd, a reload-signal of a service that is not running is refused
    and propagates nothing. By name, like **part-of**: a name not loaded
    is skipped.

**reload-propagated-from**: *service* (since 4.7.0)
:   The reverse: a **reload-signal** of *service* reloads this service,
    as if *service* named it in **propagates-reload-to**; systemd's
    **ReloadPropagatedFrom=**.

**propagates-stop-to**: *service* (since 4.7.0)
:   A stop of this service stops *service* too, which need not depend on
    it; systemd's **PropagatesStopTo=**. Two kinds of stop reach it, as
    in systemd. A stop asked of this service itself (**slinitctl stop**,
    the stop half of **slinitctl restart**, an **oom-policy** = *stop*),
    in whatever state it is, already stopped included; *service* then
    passes the stop on to what it names in turn. And this service's own
    end once it had started: its process died, or its watchdog, health
    check or **runtime-max-sec** stopped it; its automatic restart, if
    one follows, does not bring *service* back. Nothing else: a stop or
    restart this service gets from another one (a dependency stopping or
    restarting, **part-of**, a shutdown) or a timer's run of a finished
    job again does not reach *service*, as systemd propagates only from
    the job asked of this unit. Nor an automatic restart with
    **restart-mode** = *direct*, which never leaves *active*. A
    *service* this service depends on comes back with its start, as
    systemd restarts it there. The stop goes on to what depends on
    *service*. Unlike **part-of**, a restart stops *service* rather than
    restarting it, and a crash stops it. One way only: a stop of
    *service* leaves this one running. By name, like **part-of**: a name
    not loaded is skipped, and a loop stops each service once.

**stop-propagated-from**: *service* (since 4.7.0)
:   The reverse: a stop of *service* stops this service, as if *service*
    named it in **propagates-stop-to**; systemd's **StopPropagatedFrom=**.

**chain-to**=*service*
:   Start *service* when this one finishes. Three conditions, all
    required: this service **terminated on its own** rather than being
    stopped, it **exited 0**, and it is **not about to restart**. A
    shutdown in progress cancels it.

    "Stopped" is not enough, and the distinction matters most for
    **scripted** services: a scripted service's start command completing
    makes it STARTED, so it never terminates on its own and never
    satisfies the condition. For those, set the **always-chain** flag —
    `options = always-chain`, not a setting of its own — which drops all
    three conditions and chains whenever the service stops. Same
    semantics as dinit's.

**depends-on.d**: *directory*, **depends-ms.d**: *directory*, **waits-for.d**: *directory*, **prepared-by.d**: *directory*
:   Drop-in directories: every non-hidden, non-directory entry inside
    *directory* is treated as a dependency of the corresponding kind.
    A relative *directory* is resolved against the directory of the
    file that contains the setting — the service file, or the
    **@include**d fragment, conf.d overlay or **.override** file it
    appears in (as dinit does); a missing directory is ignored.

## ACTIVATION

**manual**=*yes*|*no*
:   When *yes*, the service refuses every auto-activation path:
    boot-graph propagation through **waits-for** / **depends-on**,
    transitive activation as another service's dependency, and
    **slinitctl wake**. Only an explicit **slinitctl start** *service*
    activates it. Inspired by upstart's **manual** stanza.

    Implications worth knowing:

    1. A hard dependent (**depends-on**: *manual-service*) cannot
       reach STARTED until the operator first runs
       **slinitctl start** on the manual service. This is the
       intended trade-off — *manual* declares "I am opt-in", and
       the operator owns the order.

    2. A soft dependent (**waits-for**: *manual-service*) will stall
       in STARTING because *waits-for* expects the target to reach
       a terminal state (STARTED or FAILED) and a manual service
       reaches neither without operator action. Don't put manual
       services in **waits-for** chains unless you also plan to
       start them by hand before the dependent.

    3. Once the operator has explicitly started the service, normal
       lifecycle applies — restarts, smooth-recovery, dependents
       acquiring it, **slinitctl stop**, all behave as usual.

    4. Default is *no*. Setting *manual = no* is harmless and the
       same as omitting the stanza.

**refuse-manual-start**=*yes*|*no*
:   When *yes*, **slinitctl start** on this service is refused; only
    activation as a dependency of another service will bring it up.
    Complements **manual**, which forbids *auto*-activation: setting
    both is legal but unusual (the service can only be reached via a
    trigger, milestone, or explicit dependent request).

**refuse-manual-stop**=*yes*|*no*
:   When *yes*, **slinitctl stop** on this service is refused. The
    service still stops when its dependents stop, when a milestone
    dependency releases it, or during shutdown. Useful for critical
    infrastructure services the operator should not stop by hand
    (e.g. `dbus`, `journald`). **slinitctl \--force stop** overrides
    it.

**stop-when-unneeded**=*yes*|*no*|*never*
:   When *yes*, the service stops as soon as no dependent needs it
    anymore. Mirrors systemd's **StopWhenUnneeded=**. Default *no*: a
    service that was started by name stays up until it is stopped or the
    system shuts down; one that only a dependency started stops when the
    last service that holds it stops. With *never* (since 4.25.0) that one
    stays up too, as every unit does in systemd: it goes on as if started
    by name. The services of **.mount**, **.automount** and **.swap** units
    have *never*, so that a filesystem is not unmounted because a service
    on it stopped.
    Combine with soft dependencies to build cache-style services
    that spin up on first demand and evaporate when idle.

## RESTART POLICY

**restart**=*yes*|*no*|*on-failure*|*on-success*
:   Whether the service is restarted automatically on exit.

    *on-success* (since 3.1.6) is the inverse of *on-failure*: the
    service is restarted while it keeps exiting with status 0, and the
    first failure ends the cycle. It is for a job meant to run
    repeatedly whose first failure should stop it being retried, which
    is the opposite assumption from *on-failure* and cannot be written
    with it.

    *on-success* is strict about what counts. Only a real exit with code
    0 restarts: a signal is not a clean exit whatever the signal, since
    a job killed by SIGTERM has not finished its work, and a vanished
    process — a **bgprocess** daemon seen to be gone without a status —
    carries no exit code at all and so ends the cycle rather than
    looping on an unknown. A code or signal **success-exit-status**
    lists counts as exit code 0 here too (since 4.15.0).

    **normal-exit** still shadows every mode, and
    **restart-force-exit-status** still overrides all of them.

    A **scripted** service whose **command** fails has failed to start,
    and a failed start is not tried again: no mode of **restart**, nor
    **restart-delay**, applies to it.

    An automatic restart that fails because slinit or the system is out
    of processes, memory or file descriptors at that moment (*EAGAIN*,
    *ENOMEM*, *ENOBUFS*, *EMFILE*, *ENFILE*) is tried again, with *yes*
    and *on-failure* (since 4.24.0; before, the service stayed down).
    It counts as a restart for **restart-limit-count** and
    **restart-max-consecutive**, and the next one comes after
    **restart-delay** with its steps, at least a second later. With the
    default limit of 3 restarts in 10 seconds that covers a shortage of
    a few seconds; *restart-limit-count = 0* or a longer
    **restart-delay** covers a longer one. Tries that use up the limit
    run **start-limit-action**. A start or restart that was
    asked for, and an automatic restart that fails for any other reason,
    such as a missing program, is not tried again.

**failure-conditions**=*condition*... (since 3.8.0)
:   When a service that had started counts as *failed* rather than
    merely stopped. A space-separated list of:

    *process-fails*
    :   The process ending other than cleanly is a failure. This is the
        default, and the rule each consumer always applied: for
        **restart**=*on-failure* a non-zero exit, a signal other than
        **SIGHUP**, **SIGINT**, **SIGUSR1**, **SIGUSR2** or **SIGTERM**,
        or a vanished **bgprocess** daemon; for **failure-action** and
        **is-failed**, anything but an exit with code 0.

    *process-stops*
    :   Any end of the process is a failure, an exit with code 0
        included. **restart**=*on-failure* then restarts on every exit,
        and **failure-action** fires where **success-action** would have.

    *dependency-fails*
    :   A hard dependency that stops with a failure stops this service
        with the reason *dependency-failed*, which **is-failed** and
        **failure-action** count as a failure. Without it the reason is
        *normal*, as it always was. A dependency's own conditions decide
        whether its stop was a failure, so the reason travels down a
        chain of services that all name it. Since 3.14.0,
        **restart**=*on-failure* restarts the service too, of any type,
        unless the failing dependency has used up its **restart-limit-count**.

    *none*
    :   Nothing; the list is otherwise empty.

    The value replaces the whole set: *dependency-fails* alone means no
    end of the process is a failure. *process-fails* and
    *process-stops* together are refused, since the second already
    contains the first. A failed *start* is a failure under every
    setting.

    Adapted from dinit's **failure-conditions**, from version 0.23.0,
    whose *none*, *process-fails* and *process-stops* mean the same here.
    The difference is that dinit always takes a hard dependency's failure
    for a failure of the dependent, and has no token for it; slinit leaves
    *dependency-fails* off by default, because it never marked a dependent
    failed when a running dependency died and a setup may rely on that.
    Name it to get dinit's behaviour. As in dinit, the stop reasons a
    client sees are unchanged: a process that ended is still *terminated*.

**smooth-recovery**=*yes*|*no*
:   Restart in-place without notifying dependents (useful for
    short crash-restart loops).

**normal-exit**=*STATUS*|*SIGNAL*...
:   Space-separated list of exit codes (decimal, 0–255) and signal
    names (**SIGTERM**, **TERM**, etc.) that count as a normal,
    successful exit. When the process exits with one of these,
    automatic restart is suppressed *even if* **restart**=*yes*.

    Bare numbers are always exit codes — signals must be named to
    avoid the ambiguity where a value (e.g. *15*) is both a valid
    exit code and **SIGTERM**.

    Examples:

        normal-exit = 0 2 SIGTERM    # 0 and 2 are success, so is SIGTERM
        normal-exit = SIGUSR1        # killed via SIGUSR1 → don't respawn

    The **+=** operator extends an existing list:

        normal-exit = 0
        normal-exit += SIGUSR1

    With **restart**=*on-failure* the built-in admin signals
    (**SIGHUP**, **SIGINT**, **SIGUSR1**, **SIGUSR2**, **SIGTERM**)
    plus exit code 0 already suppress respawn; **normal-exit**
    extends that set with arbitrary codes/signals the operator
    declares as success. With **restart**=*yes* there are no
    built-in suppressions, so **normal-exit** is the only way to
    tell slinit "this exit is OK".

    **normal-exit** only keeps the service from being restarted: the
    exit is still a failure for **failure-action**, **on-failure**,
    a scripted start and **slinitctl is-failed**. For an exit that is
    a success everywhere, use **success-exit-status**.

**success-exit-status**=*STATUS*|*SIGNAL*... (since 4.15.0)
:   Exit codes and signals that count as a clean exit, as exit code 0
    does — systemd's *SuccessExitStatus=*. Same grammar as
    **normal-exit**: decimal exit codes 0–255 and named signals, **+=**
    extends the list, an empty value clears it. Exit code 0 is always
    clean.

    A listed exit is clean wherever slinit asks: **restart** =
    *on-failure* does not restart after it, *on-success* does (a listed
    signal included), *yes* restarts as after any exit;
    **failure-action** and **on-failure** do not fire, **success-action**
    and **on-success** do; **chain-to** follows it; **slinitctl
    is-failed** says no (the status shown is still the real one, *exit
    code 143*); **file-descriptor-store-preserve** = *on-success* keeps
    the store. A **scripted** service's **command** that ends with a
    listed status has started, and a **bgprocess** launcher has
    launched its daemon.

    The list judges how the process ended, not why: a run slinit itself
    ended as failed (**watchdog-timeout**, a failed health check,
    **runtime-max-sec**, a start timeout, the managed-oom monitor)
    stays failed whatever the
    process exits with in answer to slinit's signal, exit code 0
    included, as systemd keeps the result it set. A stop-command a
    stop-timeout killed has failed too. Overrunning **stop-timeout**
    does not by itself make a service failed. A run slinit was already
    stopping as failed (one of the above) stays failed. A stop that was
    asked for and overran is not a failure of the service, whether it
    came from **slinitctl stop**, from shutdown, or from a dependency
    that was stopped or that died (the dependent is stopped on its
    account, which is not its own failure): **slinitctl is-failed**
    says no, and **failure-action** and **on-failure** do not fire,
    where systemd marks such a unit failed; only **SERVICE_RESULT** is
    *timeout* for its **finish-command**. A signal sent with **slinitctl
    signal** or **kill** is not slinit's verdict, and the exit it causes
    is judged by the list.

    As in systemd, the list covers the commands that run beside the
    main process as well: **pre-start-command** (a listed status does
    not fail the start), **post-start-command**, **stop-command**,
    **finish-command** and **reload-command**. A command its timeout
    ended has failed whatever signal ended it. Not covered:
    **exec-condition**, whose exit codes have their own meaning
    (1–254 skip the start, 255 fails it), **pre-stop-hook**,
    **control-command-**\*, **ready-check-command** and health checks.
    **smooth-recovery** never asked whether an exit was clean, and
    still does not.

    It is not **normal-exit**, which keeps the service from restarting
    and nothing else; a status may be in both. **restart-force-exit-status**
    still forces a restart after a code it lists. **slinitctl show**
    prints the lists as *SuccessExitCodes=* and *SuccessExitSignals=*,
    beside *NormalExitCodes=*.

        success-exit-status = 143 SIGTERM   # a JVM stopped by TERM

**stop-timeout**=*duration*
:   How long to wait between **term-signal** and SIGKILL. Default *10*
    seconds; *0* waits forever (since 3.20.0; before, an explicit *0*
    was ignored and the default applied).

**start-timeout**=*duration*
:   How long the service may take to reach *started*. Default *60*
    seconds; *0* waits forever (since 3.20.0; before, an explicit *0*
    was ignored and the default applied).

**start-delay**=*duration*
:   (since 3.0.7) Wait this long before each start attempt's fork/exec.
    `type = process` only. **restart-delay** governs the gap before a
    *re*-start; this governs the start itself, including the first one.

    The service waits in *STARTING*, and the wait is a timer: slinit
    holds no lock during it, so other services start and stop normally.
    Prefer it to `pre-start-command = /bin/sleep N`, which spends a
    process and counts against **hook-timeout**. (Before 4.0.3 that
    hook also ran inside the scheduling lock and stalled every other
    service's transitions for the duration.)

    A stop arriving during the wait cancels it; the service never
    launches. Set both this and **restart-delay** and a restart waits
    for each in turn.

**start-when-idle**=*yes*|*no*
:   (since 3.11.0) Hold each start attempt's fork/exec back until no other
    service is busy starting, for at most five seconds, as systemd's
    **Type=idle** does. `type = process` only. It is for a service whose
    output must not be interleaved with the others', a login prompt above
    all. Default *no*. The Ctrl-B menu of the boot is no longer there once
    such a service starts, since both would read the console (since 4.24.0;
    before, once the boot service had started).

    A service waiting for its dependencies does not count as busy, nor does
    another in this same wait. One that stays in *STARTING* by design, such
    as a **triggered** service, holds it back for the whole five seconds.
    The wait is a timer in *STARTING*, as for **start-delay**, and comes
    before it; a stop arriving during it cancels the start.

**sandbox-hooks**=*yes*|*no*
:   With *yes* **pre-start-command**, **post-start-command**,
    **pre-stop-hook**, **control-command-**\* and **finish-command** run
    inside the service's sandbox, as **stop-command** always does
    (since 4.25.0): the filesystem sandbox, the namespaces,
    **no-new-privs**, the capability limits and **securebits**, the
    seccomp filters, the **protect-**\* and **restrict-**\* hardening, the
    LSM contexts and the resource limits and scheduling of the process.
    A command with the **+** prefix still runs outside it. The service's
    directories (**state-directory** and the like) are made before the
    **pre-start-command** then.

    Each command gets namespaces of its own: with **private-tmp** it does
    not see the */tmp* of the service's process. What works on the
    service's cgroup - its limits, **device-policy**, **ip-address-deny**,
    **socket-bind-deny**, **restrict-network-interfaces** - does not
    reach a hook, which runs outside that cgroup, nor is it given the
    service's credentials. Default *no*: such a command has the
    **run-as** user and nothing else of the confinement (see *What the
    sandbox covers*). A unit converted from systemd gets *yes* where it
    has both.

**hook-timeout**=*duration*
:   (since 3.0.5) How long each hook of a `type = process`
    service may run: **pre-start-command**, **post-start-command**,
    **finish-command**, **pre-stop-hook** and **control-command-**\*,
    and the **env-generator**; and the **finish-command** of a *scripted*
    or *bgprocess* one (since 4.21.0). Default five seconds. It does not bound
    **ready-check-command**, whose attempts are bounded by
    **start-timeout** instead.

    Raise it for a hook that legitimately waits on something — a mount
    appearing, a socket starting to accept. At the default, such a hook
    was killed after five seconds, and for **pre-start-command** that
    fails the start outright.

    Mind what the budget buys. The service's own transition waits for
    its hook: a pre-start-command holds it in *STARTING*, a
    pre-stop-hook in *STOPPING*, a finish-command holds back the restart
    or the end of the stop. Set this to the time the hook genuinely
    needs, not to a comfortable margin.

    Other services are not held up (since 4.0.3). Until then these hooks
    ran inside slinit's scheduling lock, so the timeout was also how
    long one service's hook could hold up every other service's starts
    and stops, and every control request that changes state: with a
    pre-start-command that sleeps, an unrelated `slinitctl start` was
    measured waiting 4 seconds for the remainder of the 5-second
    default. A shutdown's final kill ends a hook still running, and
    **slinitctl reload** refuses a service while one of these hooks
    runs, naming it; retry once it has finished.

    A hook that the kill does not end, as it is stuck in the kernel on a
    disk that does not answer, is left behind 5 seconds later and counts as
    failed (since 4.24.0; before, the service waited for it for good).

    A hook killed at the deadline now says so, naming the timeout —
    previously the log read only `signal: killed`, which named the
    mechanism and hid the cause.

    Each hook runs in a process group of its own, and the kill at the
    deadline is SIGKILL to that whole group. Before, only the hook's
    direct child was killed: in `sh -c "sleep 60; :"` the shell died and
    the sleep ran on, reparented to PID 1. A hook that exits by itself
    may still leave a background process behind.

    Because a hook already leads its own process group, util-linux
    `setsid cmd` inside it cannot call setsid(2) in place: it forks,
    runs *cmd* in the child and returns at once, so the hook "finishes"
    while *cmd* is still running, unwatched and outside the timeout. Use
    `setsid -w cmd` (wait for the child), or leave **setsid** out.

**restart-delay**=*duration*
:   The shortest time from one start of the service to an automatic
    restart, as in dinit: a service that ran for longer than this before
    it ended is restarted at once. (systemd's *RestartSec=* counts from
    the end.) Default *0.2* seconds; *0*
    restarts at once (since 3.20.0; before, an explicit *0* was ignored).

    This holds for `type = process`, and for a `type = bgprocess` with
    **smooth-recovery**. A `bgprocess` without it, and a service of
    another type, restarts as soon as it has stopped: this setting and
    the ones that let the delay grow, **restart-delay-step** and
    **restart-steps**, do nothing there, but for a restart that failed
    for want of resources (see **restart**). Such a `bgprocess` whose
    daemon ends within a second of its start is restarted when that
    second is over.

**restart-delay-step**=*duration*
:   If non-zero, delay grows by this step on each consecutive failure.

**restart-delay-cap**=*duration*
:   Upper bound on the restart delay.

**restart-steps**=*N* (since 4.1.0)
:   Grow the delay geometrically instead: from **restart-delay** at the
    first automatic restart to **restart-delay-cap** at restart *N*+1,
    each step the same factor, and **restart-delay-cap** from then on.
    With *restart-delay = 1s*, *restart-delay-cap = 1m* and
    *restart-steps = 5* the delays are 1s, 2.3s, 5.1s, 11.7s, 26.5s,
    then 1m. systemd's **RestartSteps=** with **RestartMaxDelaySec=**,
    computed the same way. Needs **restart-delay** above 0 and
    **restart-delay-cap** above it; refused with
    **restart-delay-step**. As systemd's count, it starts over on an
    explicit start or **slinitctl reset-failed**, not with
    **restart-limit-interval**, which its own delays soon outgrow;
    **stability-sec** has it start over after a long enough run too.
    **restart-randomized-delay** and **restart-max-delay** apply on top.
    0 to 3000; 0 (default) is off.

**restart-limit-interval**=*duration*, **restart-limit-count**=*N*
:   Rate-limit: more than *N* failures inside this window puts the
    service into the *failed* state. Defaults are *10* seconds and *3*
    failures; a count of *0* means no limit. Each one keeps its default
    when only the other is given (since 3.20.0; before, giving only the
    interval set the count to *0*, so restarts were unlimited). A
    service with restart-limit-count *N* thus runs *N*+1 times inside
    the window (from 3.14.0 through 4.0.4 each failure was counted twice,
    so *N* allowed only *N*/2 restarts, rounded up).

**stability-sec**=*duration*|*infinity* (since 4.24.0)
:   A run that has been up this long is stable: when it ends, the
    restarts before it are forgotten, so that **restart-steps**,
    **restart-delay-step** and the count of **restart-max-consecutive**
    start over. With *0* every run that comes up is stable, with
    *infinity* none is. The time is counted from when the service is
    STARTED, or from when the process a **smooth-recovery** launched
    is up. Without it (default) and without **restart-max-consecutive**,
    **restart-steps** never starts over by itself, and
    **restart-delay-step** does with **restart-limit-interval**, which
    has no say in it any more once either is given. A *scripted*,
    *internal* or *triggered* service is stable as soon as it is
    STARTED, whatever is written here. systemd's **StabilitySec=**.

**restart-max-consecutive**=*N*|*infinity* (since 4.24.0)
:   At most *N* automatic restarts in a row, with the service never
    stable in between (see **stability-sec**). At the next one due the
    service is left stopped, as after an exit its **restart** policy
    declines: with the result of its last run, so *failed* if that
    failed, and with **on-failure** and **failure-action** then. *0*
    means no automatic restart at all, not even for
    **restart-force-exit-status**. Default *infinity*: no limit.
    Unlike **restart-limit-count** it does not depend on how far apart
    the restarts are, and it does not run **start-limit-action**; both
    limits hold together. A start that is no automatic restart, whether
    asked for or made for a dependent, starts the count over, and so do
    **slinitctl restart**, **slinitctl reset-failed** and
    `RESTART_RESET=1` from a *process* service. The automatic restart of
    a dependent does not: it fails, as on a dependency that has failed,
    even if the service ended without a failure. If **stability-sec** is
    not given, the service is stable after 5 minutes, or as soon as it
    is up where that says that it works: a *bgprocess* service, and a
    *process* one with a **ready-notification** or a
    **ready-check-command**. systemd's **RestartMaxConsecutive=**.

**start-limit-action**=*none*|*reboot*|*poweroff*|*halt*|*exit*|*soft-reboot*|*kexec*
:   System-level action when the restart limit is exhausted. *none*
    (default) leaves the service *failed* without touching the rest
    of the system; the other values route through the same shutdown
    machinery as **failure-action** (see SYSTEM ACTIONS). Distinct
    from **failure-action** — start-limit-action fires only on
    restart-loop exhaustion, not on the first failure. Mirrors
    systemd's **StartLimitAction=**.

**job-timeout-sec**=*duration*
:   Hard cap on how long a start may take, from the moment it is asked
    for until the service is STARTED, before the start is aborted and
    the service stopped as failed (so **failure-action** runs, unless
    **job-timeout-action** takes its place).
    Distinct from **start-timeout**, which times out only the start
    command; this covers the whole start, the wait for dependencies
    included (dependencies stuck in STARTING, a readiness notification
    never received). A start pinned with **start --pin** is failed too,
    and loses the pin. A stop is bounded by **stop-timeout** only. `0`
    (default) disables. A *scripted* service whose start command has
    begun is stopped only once that command ends (its **start-timeout**
    still applies), unless it has **options** = *start-interruptible*,
    as any stop of it is. systemd's **JobTimeoutSec=**, which cancels
    the job and leaves the unit as it is rather than failing it.

**job-running-timeout-sec**=*duration* (since 4.8.0)
:   The same cap, counted from when the start begins to run, its
    dependencies up, rather than from when it was asked for: systemd's
    **JobRunningTimeoutSec=**. The wait for dependencies is not counted.
    With **job-timeout-sec** set too, whichever deadline comes sooner
    ends the start, as in systemd, where the running timeout only ever
    brings the job's deadline forward. It fails the start the same way,
    with **job-timeout-action** if set. `0` (default) disables.

**job-timeout-action**=*action* (since 4.7.0)
:   systemd's **JobTimeoutAction=**: the system action (the values of
    **failure-action**) taken when **job-timeout-sec** fires, in place
    of the **failure-action** the failed start would take (systemd runs
    no **FailureAction=** for a job timeout either); **on-failure** and
    **restart** still see a failed start. It counts as a failure without
    an exit status of its own: *exit* exits 255 unless another action
    set a status. Not taken for a start the operator has stopped in the
    meantime, nor once a shutdown has begun. Without
    **job-timeout-sec** or **job-running-timeout-sec** it never fires,
    and a stop never does: the timeout bounds only a start.

**job-timeout-reboot-argument**=*string* (since 4.7.0)
:   systemd's **JobTimeoutRebootArgument=**: the argument a *reboot*
    **job-timeout-action** passes to the kernel, as **reboot-argument**
    does for **failure-action**.

**restart-randomized-delay**=*duration*
:   Additive jitter drawn uniformly from *[0, N)* added to the
    effective restart delay. Prevents thundering-herd when many
    services restart simultaneously (dbus crash → 50 dependents
    all wake at the same instant). Mirror of systemd
    **RestartRandomizedDelaySec=**.

**restart-max-delay**=*duration*
:   Final cap on the *(backoff + jitter)* sum. Distinct from
    **restart-delay-cap** which only caps the progressive backoff
    itself; this is the honest total-time ceiling. 0 = no cap.

**runtime-max-sec**=*duration*, **runtime-randomized-extra**=*duration*
:   Force-stop the service after *runtime-max-sec* elapsed since
    start. The run ends as a timeout, a failure, as systemd's
    **RuntimeMaxSec=** ends it: **restart** = *yes* or *on-failure*
    starts the service again (a daily restart of a leaky daemon is
    *runtime-max-sec = 24h* with *restart = yes*), and otherwise it stays
    stopped, failed for **slinitctl is-failed** and **failure-action**
    (since 4.1.0; before, it was stopped as on request, so no restart
    setting brought it back). **runtime-max-sec** requires a unit (*30s*, *5m*);
    **runtime-randomized-extra** takes decimal seconds. **runtime-randomized-extra** adds fleet jitter so a
    thousand identical services don't all hit the runtime cap at
    the same wallclock instant.

**restart-force-exit-status**=*STATUS*|*SIGNAL*...
:   Exit codes and signals that FORCE a restart even when **restart** =
    *no* or **on-failure** would normally suppress it. Complements
    **normal-exit** (which suppresses restart), with the same grammar,
    and wins over it. A signal counts when it ended the process, not when
    the process caught it and exited. Signals are accepted since 4.24.0;
    before, a file with one was refused. Repeatable via *+=*, and an
    empty value clears the list. Equivalent to systemd's
    **RestartForceExitStatus=**.

**restart-mode**=*normal*|*direct*
:   *direct* skips the dependent-restart cascade — dependents keep
    running through the parent's restart cycle. Useful for helper
    services whose consumers can tolerate a brief unavailability
    without being recycled themselves. *normal* (default) preserves
    the historical cascade. It is for automatic restarts:
    **slinitctl restart** restarts the dependents either way (since
    4.22.0), and so does a restart that comes from another service, a
    dependency's or a **part-of** one's (since 4.24.0).

**restart-kill-signal**=*SIGNAL*
:   Signal used when the current stop is part of a restart cycle
    (vs a plain stop). Falls back to **term-signal** when unset. For
    **type** = *process* only; what a **stop-command** leaves running
    gets it too (since 4.23.0).

**kill-mode**=*process*|*control-group*|*mixed*|*none*
:   Which processes get signalled on stop. **type** = *process* only;
    other types are stopped as without it.

    - Not set (the default, slinit's historical behaviour): the stop
      signal goes to the main process and its process group (the main
      process alone with **signal-process-only**), the final kill to
      the group, and what is left of the group is killed when the main
      process exits (not with **signal-process-only**). *slinitctl
      show* reports it as *KillMode=process*.
    - *process*: the main process alone, at the stop signal, any
      *SIGHUP* and *SIGCONT* with it, and the final kill; the rest of
      its group is left running when it exits — systemd's
      *KillMode=process*. Until 4.15.0 it did what the default does.
    - *control-group*: signal every process in the cgroup +
      escalation, as *options=kill-all-on-stop* does; unlike that
      option, the cgroup is not swept when the main process exits by
      itself.
    - *mixed*: primary signal to the main pid alone (since 4.15.0;
      before, to its process group too), final-signal to the whole
      cgroup at escalation. **timeout-stop-failure-mode** = *abort*'s
      *SIGABRT* goes to the main process alone too (since 4.15.0;
      before, to the whole cgroup). What is left of the process group is
      killed when the main process exits, as without **kill-mode**.
    - *none*: skip the primary signal entirely. The service is
      expected to notice the stop request through some other
      channel; the stop-timeout still fires to escalate (systemd's
      *KillMode=none* sends nothing at all, the final kill included).

    With *process* or *mixed* and a cgroup of the service's own
    (**cgroup** or **slice**), a start that finds processes still in it
    logs a warning for each, *left-over process PID (COMM) in control
    group while starting*, five at most and then a count, as systemd
    does (since 4.15.0). Nothing is killed; the start goes on.

**final-kill-signal**=*SIGNAL*
:   Signal used at the final escalation stage (default *SIGKILL*).
    For **type** = *process* and, since 4.23.0, *bgprocess*, as are
    **survive-final-kill-signal**, **timeout-abort-sec**,
    **timeout-start-failure-mode** and **timeout-stop-failure-mode**;
    before, a *bgprocess* got *SIGINT* at the start-timeout and *SIGKILL*
    at the stop-timeout whatever they said.

**survive-final-kill-signal**=*yes*|*no*
:   Opts out of the final SIGKILL escalation entirely. Rare;
    documented for specialised containers where the operator
    manages hard-stop through some other mechanism. After the
    **stop-timeout** the service stays STOPPING, and what depends on it
    waits, until its process ends by itself or someone ends it; at a
    shutdown the final kill does. It holds with
    **timeout-stop-failure-mode** = *kill* too (since 4.23.0).

**watchdog-signal**=*SIGNAL*
:   Signal sent on watchdog miss (default *SIGABRT* — matches
    systemd docs). Routed through the standard stop path so
    escalation still applies.

**timeout-sec**=*duration*
:   Convenience alias — sets **start-timeout** and **stop-timeout**
    simultaneously.

**timeout-abort-sec**=*duration*
:   When non-zero, stop-timeout expiry sends **SIGABRT** first,
    arms another timer of this length, then escalates to
    **final-kill-signal**. Lets a hung child dump a stack trace
    before being killed. 0 preserves the direct-SIGKILL path.

**timeout-start-failure-mode**=*terminate*|*abort*|*kill*
:   Signal picker for start-timeout expiry. *terminate* (default) →
    SIGINT (legacy). *abort* → SIGABRT. *kill* → SIGKILL.

**timeout-stop-failure-mode**=*terminate*|*abort*|*kill*
:   Mirror of the start variant, but for stop-timeout expiry.
    *abort* sends **SIGABRT**, and **final-kill-signal** after
    **timeout-abort-sec** or, without one, after **stop-timeout** once
    more (since 4.23.0; before, at once, which left no time to write a
    core). *kill* sends **final-kill-signal** and ignores
    **timeout-abort-sec**.

**exit-type**=*main*|*cgroup*
:   With *cgroup* the service is not considered stopped when the
    main pid exits — slinit polls *cgroup.events* and only
    transitions to STOPPED when the delegated cgroup drains, however
    long that takes (since 4.22.0; before, for 30 s at most, after which
    the service ended and what was left ran on). A stop waits for it for
    30 s beyond the final kill. Useful when the entry-point fork-exec's a real
    worker and returns immediately. A stop meanwhile sends the stop
    signal to the cgroup, and the final kill after **stop-timeout**
    (since 4.22.0; before, it left the processes running), as does one
    that the main process ends on before the others; not with
    **kill-mode** = *process* or *none*, or **signal-process-only**.
    The **finish-command** runs once the cgroup is empty (since 4.22.0;
    before, when the main process had ended).

**remain-after-exit**=*yes*|*no*
:   With *yes* a **process** or **bgprocess** service stays STARTED once
    its process has ended with a clean exit status (0, or one that
    **success-exit-status** lists), whatever **restart** says, and so do
    its dependents (since 4.25.0). An end that failed is handled as
    without the setting; so is one by a signal that
    **success-exit-status** does not list, where systemd takes *SIGHUP*,
    *SIGINT*, *SIGTERM* and *SIGPIPE* for a clean end. With
    **socket-activation** = *on-demand* the setting does nothing: the
    service listens again after each process, where systemd keeps it up
    and starts no other. The processes the main one left in the service's
    own cgroup go on; without a cgroup of its own, a **process** service's
    process group is killed at the end of the main process as ever. The
    stop runs the **stop-command**, sends the stop signal to what is left
    in the cgroup, and the final kill after **stop-timeout** (not with
    **kill-mode** = *process* or *none*, or **signal-process-only**), and
    then runs the **finish-command**. The **pre-stop-hook** is skipped
    then: it is for a process that is still there. A **reload-command**
    runs with no *$MAINPID*. **runtime-max-sec** counts no further once
    the process has ended.

    A **bgprocess** service may then have neither **pid-file** nor
    **guess-main-pid**: it is started when its launcher has succeeded.
    slinit cannot tell how a daemon ended, so one that ends is restarted
    if **restart** is set, and leaves the service started if not, also
    after a crash. A
    **scripted** service stays started in any case and does not need the
    setting. systemd's **RemainAfterExit=**. Default *no*.

## SYSTEM ACTIONS (appliance basics)

When a service reaches STOPPED, slinit can optionally trigger a
system-level transition depending on whether the stop was a failure
or a clean finish. Operator-issued stops (**slinitctl stop**) never
trigger either action.

**failure-action**=*none*|*reboot*|*poweroff*|*halt*|*exit*|*soft-reboot*|*kexec*
:   Action when the service ends in a failure state: start failed,
    process exited non-zero / on a non-administrative signal, the
    restart limit was exhausted, or a start-time timeout fired.

**success-action**=*none*|*reboot*|*poweroff*|*halt*|*exit*|*soft-reboot*|*kexec*
:   Action when the service finishes cleanly: the process exited 0
    after reaching *started*, and no auto-restart is configured.
    Mostly useful for oneshot scripted services that drive a state
    transition the operator wants the whole system to follow.

*exit* ends slinit: a user-mode slinit, or slinit in container mode
(**-o**), where it is the container's PID 1 and its exit ends the
container (before 4.6.0 container mode refused it as PID 1). As the
system's PID 1 it is refused and logged. The exit status is the one
below, or, without one, the service's: its main process's exit code,
or 255 for one killed by a signal (systemd's default). With no status
to pass on (a command that could not be run), a success leaves slinit's
own (in a container, the boot service's) and a failure gives 255, never
0. When several exit actions fire, the last status stands, as in
systemd.

*soft-reboot* and *kexec* (since 4.15.0) ask for the shutdown
**slinitctl shutdown** *softreboot* and *kexec* ask for, through the
same path as *reboot*: the services are stopped in order, then slinit
starts itself again on the running kernel, or the kernel loaded with
**kexec -l** is booted (a plain reboot when none is loaded, as for the
verb). A user instance (**slinit -u**) cannot do either: there they
are left out with a warning when the service loads, as systemd's user
manager ignores every action but *exit*. These and the other values
are the orderly forms; systemd's
*-force* and *-immediate* variants, which skip stopping the services,
are not values of slinit's, and **slinit-systemd-convert**(8) writes
the orderly one for them, with a note.

**failure-action-exit-status**=*N* (since 4.6.0)
:   systemd's **FailureActionExitStatus=**: the exit status (0..255)
    slinit exits with when **failure-action** is *exit* and fires. In a
    container it is the container's exit code.

**success-action-exit-status**=*N* (since 4.6.0)
:   systemd's **SuccessActionExitStatus=**: the same for
    **success-action**.

**reboot-argument**=*string*
:   Argument handed to the kernel when **failure-action** or
    **success-action** reboots the machine, through **reboot**(2)'s
    LINUX_REBOOT_CMD_RESTART2, as systemd's **RebootArgument=** is; the
    boot loader or firmware may read it (a recovery mode, a slot). A
    kernel that refuses RESTART2 gets a plain reboot (since 4.1.0;
    before, the argument was only logged).

**runtime-max-sec**=*duration*
:   Hard cap on the total time the service may stay in STARTED.
    When the timer fires the service is stopped (**stop-command**
    runs and **stop-timeout** / SIGKILL escalation still apply) and
    the run ends as a timeout, a failure: **restart** decides whether
    it comes back (see above). Useful for
    self-terminating workloads and for mitigating slow leaks
    without an external supervisor. The clock starts when the
    service enters STARTED; restarts reset it.

**load-credential**=*NAME*:*PATH*, **set-credential**=*NAME*:*VALUE*
:   Per-service credentials materialised at
    `/run/credentials/`*service*`/`*NAME* and exposed to the
    service through `$CREDENTIALS_DIRECTORY`. **load-credential**
    copies a file from disk; **set-credential** writes the literal
    value (no escape interpretation — use **load-credential** when
    the literal needs newlines or NULs).

    The directory is a fresh tmpfs (`size=1M`, `mode=0700`,
    `MS_NOSUID|MS_NODEV|MS_NOEXEC`, and `noswap` where the kernel has
    it for tmpfs, Linux 6.4, so the secrets are not written to the swap
    device; on an older kernel, and under a slinit in a user namespace,
    the tmpfs can be swapped out as any other), each file is `mode 0400`
    chowned to the **run-as** user, and the tmpfs is remounted
    read-only before exec. The mount is torn down when the service
    stops.

    A service with a mount namespace (**namespace-mount**, or any
    sandbox setting that implies it) sees its own directory in
    `/run/credentials` and not those of other services, also when it runs
    as the same user or as root; without credentials of its own it sees
    none, and it cannot add any there. One whose **bind-paths** or
    **bind-read-only-paths** (source or destination),
    **temporary-filesystem**, **read-only-paths**, **read-write-paths**,
    **no-exec-paths** or **exec-paths** name a path below
    `/run/credentials`, also through a symbolic link, sees the whole
    directory; naming its own directory does not count, and naming
    `/run/credentials` itself or a directory above it shows only its own.
    One whose **namespace-user** map has no ID 0 sees the whole directory
    as well, with a warning. In a **chroot** the same holds where the
    jail's */run/credentials* is the host's (*/run* bound into the jail);
    the host's directory under another path is not covered.
    (Since 4.23.0; systemd does the same.) A service without a mount
    namespace, and a hook, can read what its user can.

    Multiple credentials may be added with **+=** or by repeating
    the setting; ordering is preserved. Credential names may not
    contain `/` or NUL.

    *Out of scope (v1):* `load-credential-encrypted` (TPM-sealed
    secrets). See **import-credential** below for pulling
    credentials from the system credstore. Plain on-disk and inline
    forms cover the immediate "secrets without env leakage" use case.

    Example:

        load-credential = api-key:/etc/myservice/api.key
        set-credential  = greeting:hello world

**oom-policy**=*continue*|*stop*|*kill*
:   Reaction to a cgroup v2 OOM kill in the service's cgroup.

    *continue* (default) — slinit takes no action; the kernel's
    OOM kill stands as the only response.

    *stop* — slinit asks the service to stop via the normal
    stop path (stop-command, stop-timeout, SIGKILL escalation),
    so the surviving processes do not get left in an inconsistent
    state.

    *kill* — slinit SIGKILLs every process in the cgroup subtree
    using **cgroup.kill** when available (kernel ≥ 5.14) and a
    PID walk as fallback. The run's **SERVICE_RESULT** is then
    *oom-kill* (since 4.22.0; before, *signal*), also when the
    kernel's kill hit the main process itself.

    slinit waits for the kernel to change **<cgroup>/memory.events**
    while the service is STARTED (before 4.24.0 it read the file
    every second), and looks at it ten times a second at the most;
    *continue* is a no-op and waits for nothing. A cgroup without
    the memory controller has no such file, and the policy cannot
    fire: that is logged once as a warning (since 4.24.0), and
    slinit then looks for the file every ten seconds. A memory
    limit, such as **cgroup-memory-max**, turns the controller on in
    a **slice**, or where the cgroup above the service's parent
    hands it down. Requires a cgroup — **cgroup** (alias
    **run-in-cgroup**), **slice**, or the daemon's
    **\--cgroup-path** default; otherwise the policy is parsed and
    stored but cannot fire.

The values map onto the same shutdown machinery used by
**slinitctl shutdown**: *reboot* / *poweroff* / *halt* go through
**InitiateShutdown** with the corresponding type. *exit* terminates
slinit itself when it is running as a user/container supervisor;
in PID 1 mode it is logged and ignored (the kernel would panic on
PID 1 exit).

Example — appliance that reboots when a critical service fails:

    failure-action = reboot

Example — boot-time provisioning oneshot that triggers a reboot to
apply OS-level changes:

    type           = scripted
    command        = /sbin/apply-update
    success-action = reboot

## LOGGING

**no-boot-marker**=*yes*|*no*
:   Suppress this service's `[ OK ] `*name* line on the boot console
    when it reaches *started*. Intended for milestone-style internal
    services whose completion is implied by everything underneath them
    having already reported — printing their marker after a login
    prompt has appeared looks like something went wrong afterwards.
    The main log is unaffected, so the transition is still recorded.

**logfile**=*path*
:   Append the service's stdout/stderr to *path*. Implies
    **log-type=file** when not set explicitly. (since 4.15.0) The file,
    and its rotation, never go through a symbolic link at *path* itself
    nor through one owned by a user other than root (or a user
    instance's own user), or one pointing out of such a user's
    directory, so a service user cannot redirect root's writes, renames
    and removals with a link planted under a directory it can write;
    such a link fails the open as a missing directory would, with an
    error naming it. A directory root owns inside a user's directory (one
    slinit made under a **logs-directory**) is reached as before; one a
    second non-root user owns inside the first's, one reached through
    a user's link, or one on a FUSE filesystem (whose daemon reports any
    owner it likes), is refused. So is a symbolic link root owns inside
    a non-root user's directory (*/var/lib/foo/logs* ->
    */srv/foo-logs* with */var/lib/foo* the service user's): with
    fs.protected_hardlinks off that user can hard-link any root-owned
    link there, so its owner proves nothing. Name the link's target in
    *path*, or make the link in a directory only root can write. In a
    user namespace, a link owned by the overflow uid (65534), such as
    */var/run* -> *../run* on an unmapped root filesystem, is not
    followed into a directory the namespace's root owns; name */run*
    directly. With fs.protected_hardlinks off, a file
    with more than one hard link is refused in a directory a non-root
    user owns or that is group- or other-writable, whoever owns it
    (*root:foo 0770*, a sticky */tmp*), and so is one whose name is
    changed while slinit opens it (since 4.25.0); in one only root can
    write it opens. For that the name is looked up before and after the
    directory is read, and only once in a directory slinit may not read
    (mode 0333, or NFS with root_squash). A log in a directory others can
    write that another process writes to without a pause can so fail the
    start (*the file kept changing while it was opened*). With a log
    rotator the service starts all the same, and lines are lost to the
    file until it can be opened. Set
    fs.protected_hardlinks to 1 to avoid all of this: the kernel then
    refuses such links itself. While it is 0, a symbolic link of root's
    with more than one hard link is refused too in a group- or
    other-writable directory, as that user
    could have linked there from elsewhere.

**stderr-logfile**=*path*
:   (since 3.0.5) Send the service's stderr to *path* instead of
    merging it into **logfile**, so the two streams land in two files.
    Implies **log-type=file** when not set explicitly. `type = process`
    only.

    Rotation follows the **logfile-\*** settings unless the three
    directives below override them.

**stderr-logfile-max-size**=*bytes* (since 3.1.6)
**stderr-logfile-max-files**=*count* (since 3.1.6)
**stderr-logfile-rotate-time**=*duration* (since 3.1.6)
:   Rotation for the stderr file alone. Each mirrors its **logfile-\***
    counterpart and takes precedence over it for that one stream; a
    setting left unset inherits, so changing only the size keeps the
    file count and interval.

    This is for the service that is quiet on stdout and noisy on
    stderr, where one shared policy forces a single compromise:
    **stderr-logfile** alone gave stderr its own *file* but not its own
    *policy*, because the rotator configuration varied only the path.

    All three require **stderr-logfile**. Setting one without it is a
    load error rather than a silently ignored directive.

    Rotation and filtering follow the **logfile-**\* settings: one
    directive buys the separate stream rather than a second set of
    fifteen knobs. What stays on stdout alone is the UDP forwarder
    (**log-forward-udp**), the **output-logger** sink and the
    **alert-file**, so a service with both files does not get its
    remote syslog or its alert lines duplicated.

    Both files carry the bare service name in the journal, so
    `slinit-journalctl -u` still finds every line from either stream.

**log-type**=*none*|*file*|*buffer*|*pipe*|*command*|*journal*
:   *none*: drop output; *file*: append to **logfile**; *buffer*:
    keep an in-memory ring buffer (queryable via **slinitctl
    catlog**); *pipe*: pipe to a service declaring **consumer-of** this one, or
    to **shared-logger** when that is set; *command*: pipe to
    **output-logger** / **error-logger**; *journal* (since 4.1.0): send
    each line to the journal (**slinit-journalctl -u** *name*), through
    the same filters as *file* (**log-include**, **log-level-max**,
    **log-rate-limit-\***, ...), and to **logfile** as well when one is
    set. **type** = *scripted* (the start and the stop command) and
    *bgprocess* (the launcher, and the daemon while it keeps that stdout)
    take *journal* since 4.22.0, with the same filters and the same
    settings for a **logfile**, but without **alert-file**,
    **log-processor** and **log-forward-\***; before, they refused to
    load with it. Other types run no command and still refuse. A systemd
    unit loaded directly whose output has no other destination gets
    *journal*, as systemd's default **StandardOutput=journal** does; a
    **Type=oneshot** or **Type=forking** one since 4.22.0.

**log-select**=*+regex* *-regex* ...
:   s6-log-style selection chain. Each token is `+`*regex* (keep) or
    `-`*regex* (drop); the regex matches anywhere in the line. Tokens
    are evaluated left to right and the **last** matching one
    decides; lines matching no token are kept. `+*` / `-*` match
    everything. Repeated directives append. Mutually exclusive with
    **log-include** / **log-exclude**. A token without a leading
    `+`/`-`, or with nothing after it, is a parse error. Requires a
    configured **logfile**.

        # keep only NOTICE and ERROR lines
        log-select = -* +NOTICE +ERROR

**log-buffer-size**=*N*
:   Size in bytes of the in-memory log buffer. At most 64 MiB
    (67108864); a larger value is a load error.

**logfile-permissions**=*octal*, **logfile-uid**=*N*, **logfile-gid**=*N*
:   File mode and ownership of the log file (created if missing).

**logfile-max-size**=*bytes*, **logfile-max-files**=*N*, **logfile-rotate-time**=*duration*
:   Built-in log rotation. Rotates when the file exceeds *bytes* or
    *duration* has elapsed; keeps the last *N* rotated files.

**logfile-min-files**=*N*
:   svlogd(8) *Nmin*-style ENOSPC recovery floor. When a write to the
    current logfile fails because the filesystem is full, LogRotator
    aggressively deletes the oldest rotated files down to this count
    and retries the write once. Better a shorter log history than a
    lost stream of live events. Must be a positive integer strictly
    less than **logfile-max-files**; the parser enforces that only
    when **logfile-max-files** appears earlier in the file. 0 (default) disables the recovery
    path; the write is simply lost on disk-full.

**log-include**=*regex*, **log-exclude**=*regex*
:   Filter lines that reach the log target. Multiple patterns OR
    together. Like **log-level-max** and **log-processor**, requires
    a configured **logfile**. A pattern that does not compile is refused
    when the service is loaded (since 4.21.0), as one of **log-select**.

**log-rate-limit-interval**=*duration*, **log-rate-limit-burst**=*N*
:   Token-bucket rate limit for the log pipeline. At most *N* lines
    are kept per *duration* window; excess lines are dropped and a
    notice is emitted when the limit first engages, then (since
    4.23.0) at most one "suppressed *N* log lines" per *duration*
    while drops go on, and one for the rest when lines pass again or
    the log closes. Both
    must be > 0 to enable; the bucket refills proportionally as
    time passes. Requires a configured **logfile** (the limiter
    sits on the LogRotator's pipe).

**log-level-max**=*emerg*|*alert*|*crit*|*err*|*warn*|*notice*|*info*|*debug*
:   Drop log lines whose syslog severity is higher than the
    threshold. Lines without a `<N>` priority prefix or a leading
    uppercase *KEYWORD*`:` (`ERROR:`, `WARN:`, ...) are treated as
    *info* (6), so plain text passes any threshold >= info. Accepts
    the kebab-case keyword (`warning`, `error` are also accepted)
    or the numeric 0..7. *off* / *none* / *any* disable the filter.
    A line's level is the one **syslog-level** and
    **syslog-level-prefix** below give it.

**syslog-identifier**=*name* (since 4.1.0)
:   The identifier the journal shows the service's output lines under
    (**slinit-journalctl** prints it where it prints the service
    name), as systemd's **SyslogIdentifier=**. The service name by
    default.

**syslog-facility**=*facility* (since 4.24.0)
:   The syslog facility the service's journal lines carry
    (*SYSLOG_FACILITY=*), which **slinit-journalctl --facility** selects by,
    as systemd's **SyslogFacility=**: *kern*, *user*, *mail*, *daemon*,
    *auth*, *syslog*, *lpr*, *news*, *uucp*, *cron*, *authpriv*, *ftp*,
    *local0* to *local7*, or its number. Without it the lines carry none,
    where systemd's carry *daemon*. A *SYSLOG_FACILITY* in
    **log-extra-fields** goes before it. **log-forward-facility** is the
    one of the lines forwarded over UDP.

**syslog-level**=*level* (since 4.1.0)
:   The level of an output line that names none (no `<N>` prefix, no
    *KEYWORD*`:`), as systemd's **SyslogLevel=**: one of the names or
    0..7 of **log-level-max**. *info* by default.

**syslog-level-prefix**=*yes*|*no* (since 4.1.0)
:   With *yes*, the default, a line starting `<N>` takes level *N*,
    and the prefix is left out of the line's text in the journal, as
    systemd does; the log file keeps the line as written. With *no*,
    the prefix is ordinary text and the line takes **syslog-level**.

**log-extra-fields**=*FIELD*=*value* ... (since 4.1.0)
:   Journal fields added to every output line of the service, as
    systemd's **LogExtraFields=**: space-separated *FIELD*`=`*value*
    words, `+=` adding to the set. A field name is upper-case letters,
    digits and underscores, not starting with an underscore (those are
    the journal's trusted fields).

    These five apply to the lines the journal receives: with
    **log-type** = *journal*, or *file* with any setting that puts
    the output through slinit's log pipeline (they do so themselves).

**log-timestamp**=*tai64n*|*human*|*iso8601*|*off*
:   svlogd(8) `-t`/`-tt`/`-ttt`-style per-line timestamp prefix,
    emitted before the line content when it lands in the log target.
    *tai64n* emits an `@`-prefixed 24-hex-digit token compatible with
    daemontools' *tai64n*; *human* uses `YYYY-MM-DD_HH:MM:SS.µs` UTC;
    *iso8601* uses strict `YYYY-MM-DDTHH:MM:SS.µsZ` UTC.
    *off* / empty disables (default). Useful for services whose logs
    do not carry an intrinsic timestamp. Requires a configured
    **logfile**.

**log-line-prefix**=*string*
:   svlogd(8) `log/config` `p<prefix>`-style static per-line prefix,
    emitted after any **log-timestamp** and before the line content.
    A trailing space is added automatically when the operator omitted
    it. Common uses: hostname / tenant / tier tags for downstream
    log aggregators. Requires a configured **logfile**.

**log-forward-udp**=*host:port*, **log-forward-format**=*rfc3164*|*rfc5424*, **log-forward-facility**=*name*, **log-forward-tag**=*string*
:   svlogd(8) `u`/`U`-style UDP syslog forwarder. Every line that
    survives the filter chain (**log-include**, **log-exclude**,
    **log-level-max**, rate limit, sanitizer, cap) is also emitted
    as a syslog packet aimed at *host:port*. Framing is either
    classic BSD **rfc3164** (default) or the modern structured
    **rfc5424**. The facility field (default *user*) accepts the
    standard names *kern*, *user*, *mail*, *daemon*, *auth*,
    *syslog*, *lpr*, *news*, *uucp*, *cron*, *authpriv*, *ftp*,
    and *local0..local7*. The tag defaults to the service name
    and is what appears in the syslog PROGRAM slot. Severity is
    derived from an inline `<N>` PRI prefix or a leading
    *KEYWORD*`:` on the source line, otherwise *info*. Failures on the
    UDP send do NOT backpressure the local write path — a downed
    collector logs a coalesced warning at most every 30 s and
    silently drops until it recovers. Useful for
    embedded / container deployments that want to ship logs to a
    central rsyslog without pulling in journald or vector.

**alert-file**=*path*, **alert-level**=*emerg*|*alert*|*crit*|*err*|*warn*|*notice*|*info*|*debug*
:   s6-log(1)-style priority alert channel. When **alert-file** is
    set, every line whose syslog priority is <= **alert-level** is
    also written to *path* in addition to the main logfile. Routing
    is independent of **log-level-max** — a line the main sink drops
    can still land in the alert file, letting operators quiet down
    the main log while keeping a compact record of critical events
    for a pager or dashboard. **alert-file** without **alert-level**
    defaults to *warn* (4). **alert-level** without **alert-file** is
    a config error (no sink for the routed lines). Rate limit,
    sanitize, timestamp and prefix decorations still apply — the
    alert file receives the same decorated form as the main sink,
    ensuring the two streams stay comparable. Rotation on the alert
    file is not managed by slinit in the MVP: use external logrotate
    or a symlink into an already-rotated directory. Files are opened
    with `O_NOFOLLOW` and inherit **logfile-permissions** / **logfile-uid**
    / **logfile-gid** from the main sink.

**profile**=*name1,name2,...*
:   Tags this service as belonging to one or more named profiles
    (runit *runsvchdir* analogue). When a profile is active (via
    **slinit \--active-profile** at boot or **slinitctl
    activate-profile** at runtime), only services whose profile
    tags include the active profile — plus every service with no
    profile tag ("global") — become eligible for auto-start. The
    setting accepts either a single comma-separated list or the
    **+=** append form so an overlay file can add tags to a base
    service without overwriting them. See **slinitctl**(8) for the
    activation surface.

**log-read-buffer-size**=*bytes*
:   svlogd(8) `-b`-style tuning knob for LogRotator's pipe reader:
    the number of bytes drawn from the producer pipe per `Read()`
    syscall. Bigger buffers reduce syscall overhead on chatty
    producers (metrics collectors, verbose loggers) at the cost of
    slightly more memory per rotator; smaller values shave memory on
    quiet services. Must be in the [512..1048576] envelope; when
    unset, the built-in 4096-byte chunk is used. It does not by
    itself turn the LogRotator on, so it takes effect only when
    another LogRotator feature (rotation, filtering, decoration,
    forwarding) is configured as well. Rarely worth tuning — this exists for parity
    with **svlogd**(8) and for the tiny-footprint embedded case.
    Requires a configured **logfile**.

**log-max-line-length**=*N*
:   svlogd(8) `-l N`-style hard cap on line length, in bytes. Lines
    whose content exceeds *N* are truncated to the first *N* bytes and
    marked with a `+` immediately before the trailing newline, so the
    operator can tell at a glance that the line was clipped. A
    producer that emits *N* bytes without a newline in sight (the
    common runaway case) triggers the same truncate + marker, then the
    LogRotator silently discards further input until it sees the next
    newline — guarding against unbounded lineBuf growth. Minimum
    accepted value is 16 bytes; leave it unset for no cap. Requires a
    configured **logfile**.

**log-sanitize**=*char*, **log-sanitize-extra**=*bytes*
:   svlogd(8)-style byte scrubbing. When **log-sanitize** is set to a
    single printable ASCII character, each control byte in the log
    stream (values < 0x20 and 0x7F) is replaced with it, except **LF**
    (line boundary) and **TAB** (indentation) which pass through.
    **log-sanitize-extra** flags additional bytes to replace with the
    same character — one entry per byte in the string, e.g.
    `log-sanitize-extra = |;` scrubs `|` and `;` too. Setting only
    **log-sanitize-extra** implies a default replacement of `_`.
    Useful for stripping ANSI colour escapes, NULs, and other
    control-plane noise before lines land in the on-disk log.
    Requires a configured **logfile** (the scrub sits on the
    LogRotator).

**log-processor**=*program* [*args*...]
:   Run *program* on each rotated log file, with the rotated file's
    path appended as the last argument; 60-second timeout. It runs with
    the service's **run-as**, **supplementary-groups**, **working-dir**
    and environment (until 4.0.3 it ran as root).

**output-logger**=*program* [*args*...], **error-logger**=*program* [*args*...]
:   Spawn separate child processes for stdout / stderr. Implies
    **log-type=command**. They run as slinit's own user, whatever
    **run-as** says.

**shared-logger**=*service*
:   Send output to the named logger service (a one-to-many fan-in,
    line-prefixed with `[svc-name]`). Implies **log-type=pipe**.

**shared-logger-lossy**=*bool*, **shared-logger-queue-size**=*N*
:   svlogd(8) `-L`-style drop-on-backpressure — set these on the
    **logger service itself**, not on producers. With
    **shared-logger-lossy=yes**, producer output flows through an
    internal buffered channel; when the channel is full (typically
    because the logger process is slow to drain its stdin), the
    newest lines are dropped rather than blocking the producer.
    The mux periodically emits a synthetic
    `[shared-logger] dropped N lines` heartbeat so the loss is
    visible in the log stream. **shared-logger-queue-size** tunes
    the channel depth (default 1024 lines, at most 1048576) — deeper
    smooths larger bursts at the cost of more memory. First producer to register
    wins the setting: the mux inherits its policy from the logger
    at construction time and does not re-tune on later joiners.

**catch-all** logging is configured at the daemon level, not here:
see **slinit**(8) `\--catch-all-log` and `--no-catch-all`.

## PROCESS MANAGEMENT

**pid-file**=*path*
:   For **bgprocess**: file the daemon will write its PID to.

    Whoever owns the file chooses the process slinit signals, so a PID
    read from a file that is not owned by slinit's own user (root) is
    accepted only when the process is in the service's own cgroup
    (**cgroup** or **slice**), or when its real or saved UID is the
    file's owner, which could signal it anyway. The owner of a directory
    on the way to the file counts as a writer too (it could have put a
    symlink there): with two or more such users other than root, only a
    process in the service's cgroup is accepted. Any other PID fails the
    start, as systemd refuses it for *PIDFile=*. The same applies to
    **follow-pid**.

    The file must be a regular file, and not one on a kernel API
    filesystem (*/proc*, */sys*, tracefs and the like; since 4.16.0),
    as systemd requires: such a file is refused without being read.

**follow-pid**=*path* (since 3.1.3)
:   For **bgprocess**: supervise a process slinit did **not** start,
    whose PID is in *path*. slinit adopts whatever the file names and
    watches it the same way it watches a daemon it launched — polling,
    detecting a zombie, and comparing /proc start time so a recycled PID
    is not mistaken for the original.

    Mutually exclusive with **command** and **pid-file**: following means
    there is nothing for slinit to launch, and no **command** is needed
    or accepted. Only meaningful for **bgprocess**.

    A pid file that is missing, or that names a process which is not
    running, is not an immediate failure: both are indistinguishable from
    one about to be written, so slinit waits up to **start-timeout**
    (default applies when unset) and fails the start only then. This is
    the opposite of a launched **bgprocess**, where the daemon was just
    forked and a dead PID means it died.

    **Stopping** signals the adopted process. Where a launched daemon's
    whole process group is signalled — so a forking daemon's workers stop
    with their master instead of being orphaned — an adopted process's
    group is signalled only when that process **leads** it. slinit did not
    create the group, and if the process is not its leader the group
    belongs to whoever started it, plausibly an interactive shell whose
    job a service stop must not kill. **signal-process-only** = yes
    forces the narrow behaviour in either case.

    Settings that only take effect when slinit execs a process — the
    credential, cgroup, resource-limit and hardening directives, and the
    log directives that need slinit to own the process's stdio — do
    **not** apply to an adopted process, because its credentials and file
    descriptors were fixed by whoever started it. They are accepted
    without effect rather than rejected; `slinit-check` does not flag
    them.

    When the adopted process exits, the configured **restart** policy
    applies as usual. With nothing to launch, a restart means reading the
    pid file again and waiting for a live PID to appear in it.

**ready-notification**=*spec*
:   How the service signals readiness. Supported forms:

    * `pipefd:N` — write a message ending in a newline to fd *N*;
      slinit closes the read end on receipt unless **watchdog-timeout**
      is also set. The newline is the signal: bytes may precede it, and
      may be split across several writes, but the service is not
      considered ready until one arrives. This is the s6 convention —
      s6 itself reads until it sees a newline and warns if the pipe
      closes first. Before 3.3.0 slinit treated *any* byte as readiness,
      so a progress line or a stray diagnostic written to that fd marked
      the service started.
    * `pipevar:VARNAME` — slinit allocates an fd, sets *VARNAME* in
      the service environment, and the child writes to that fd.
    * `sd-notify` (since 4.1.0) — systemd's protocol: slinit gives the
      service a datagram socket in `$NOTIFY_SOCKET`, and the service is
      started when it sends `READY=1` (**sd_notify**(3), as a
      **Type=notify** unit does). `WATCHDOG=1` after it is a keepalive
      for **watchdog-timeout**, and `STATUS=` is logged and shown by
      **slinitctl status** and **show** (*StatusText*, since 4.6.0), as
      are `ERRNO=` and `BUSERROR=` (*StatusErrno*, *StatusBusError*); a `WATCHDOG=1`
      before `READY=1` does not count as ready. `EXTEND_TIMEOUT_USEC=`*N*
      (since 4.6.0) pushes a running **start-timeout** or
      **stop-timeout**, and while the service runs its **runtime-max-sec**
      and watchdog, back so they fire no sooner than *N* microseconds
      from now, as in systemd (a keepalive re-arms the watchdog from
      that moment, as there): a daemon doing a long migration keeps
      asking, and is failed only once it stops. `WATCHDOG=trigger` acts
      as if the watchdog had expired (the service found itself broken),
      with or without a **watchdog-timeout**, as in systemd, once the
      service is started (before `READY=1` it is ignored; start-timeout
      bounds a start that hangs).
      `WATCHDOG_USEC=`*N* sets the watchdog timeout for the rest of the
      run, counted from now — arming one where none was configured, and
      `WATCHDOG_USEC=0` turning it off; it counts however early it comes,
      with `READY=1` in one message included (both since 4.6.0).
      `RESTART_RESET=1` (since 4.6.0), sent while the service runs or
      stops, starts its **restart-steps** or **restart-delay-step**
      backoff over, so the next restart waits **restart-delay** again. The socket lives under
      */run/slinit/notify*, or *$XDG_RUNTIME_DIR/slinit/notify* for a
      user instance. A systemd unit with **Type=notify** or
      **Type=notify-reload** gets this form. A shell script sends the
      messages with **slinit-notify**(1).

    Write the newline with `echo`, not `printf '...\n'`. A **command**
    is parsed before the shell sees it and a single backslash is
    consumed, so `printf 'r\n'` reaches the shell as `printf 'rn'` and
    emits the letter *n* — the service then never signals ready. Use
    `\\n` if you must have **printf**, for the same reason a runtime
    variable is written `$$VAR`.

**watchdog-timeout**=*duration*
:   Per-service software watchdog. Reuses the **ready-notification**
    pipe: after the initial readiness byte the pipe stays open and
    every subsequent write is treated as a keepalive that resets the
    timer. With *ready-notification = sd-notify* each `WATCHDOG=1` is
    the keepalive, and the service gets `$WATCHDOG_USEC` (the timeout in
    microseconds), as systemd's **WatchdogSec=** gives it, so
    **sd_watchdog_enabled**(3) works. If no keepalive arrives within *duration*, slinit declares
    the service unhealthy and stops it — the configured **restart**
    policy then handles the re-spawn. Closing the pipe while the
    service is still running counts as a miss (carrier-grade init
    does not let services silently disable their own watchdog).

    Requires **ready-notification** to be set on a **type=process**
    service; otherwise the service refuses to load. Accepts Go
    duration strings (*30s*, *2m*) or bare seconds (*30*, *0.5*).

    Use case: telco / 5G / digital-call workloads where a stuck
    service must be detected and restarted without operator
    intervention. The daemon-level **\--watchdog-device** in
    **slinit**(8) is the system-wide complement; together they cover
    "stuck slinit" and "stuck service" failure modes.

**close-stdin**=*yes*|*no*, **close-stdout**=*yes*|*no*, **close-stderr**=*yes*|*no*
:   Close the corresponding standard file descriptor before exec.

## SERVICE DIRECTORIES

systemd-style auto-managed directories. Each setting takes one or more
space-separated **relative** names (absolute paths and `.`/`..`
components are rejected; `$1`/`$VAR` are expanded). slinit creates each
directory (parents included) before the service starts, sets its mode,
and — when **run-as** is set — chowns it to that user/group. A creation
failure fails the start.

The roots below are the system instance's. In a user instance
(**slinit -u**, since 4.14.0) they are the user's, as in systemd's user
manager: *$XDG_RUNTIME_DIR*, *$XDG_STATE_HOME* (*~/.local/state*),
*$XDG_CACHE_HOME* (*~/.cache*), *$XDG_STATE_HOME/log* and
*$XDG_CONFIG_HOME* (*~/.config*). A setting whose root the instance does
not have (**runtime-directory** without *$XDG_RUNTIME_DIR*) refuses the
load; until 4.14.0 a user instance tried */run* and the others and
failed the start.

**runtime-directory**=*name*...
:   Created under */run*. **Removed when the service stops** (subject
    to **runtime-directory-preserve**). A file system mounted inside it
    is left as it is, and the directories above it with it, which is
    logged (since 4.22.0; before, it was emptied). A bind mount from the
    same file system is told apart from Linux 5.8 on, and where
    **statx**(2) is not denied.

**state-directory**=*name*...
:   Created under */var/lib*. Persistent (never auto-removed).

**cache-directory**=*name*...
:   Created under */var/cache*. Persistent.

**logs-directory**=*name*...
:   Created under */var/log*. Persistent.

**configuration-directory**=*name*...
:   Created under */etc*. Persistent. For a **dynamic-user** service
    it is never the service's: see **dynamic-user**.

**runtime-directory-mode**=*octal*, **state-directory-mode**=*octal*, **cache-directory-mode**=*octal*, **logs-directory-mode**=*octal*, **configuration-directory-mode**=*octal*
:   Mode for the corresponding directories (default *0755*), up to *7777*
    (since 4.24.0; before, a mode above *777* was refused): with *2775*
    what is made in the directory gets its group, with *1777* users cannot
    remove each other's files. The sticky bit is left out where neither
    group nor other may write, as it says nothing there. Equivalent to
    systemd's **RuntimeDirectoryMode=** and the others.

**runtime-directory-preserve**=*no*|*yes*|*restart*
:   *no* (default) removes **runtime-directory** every time the service
    stops; *restart* keeps it across a restart but removes it on a full
    stop; *yes* never removes it.

## FILESYSTEM SANDBOX (Linux)

systemd-style declarative filesystem isolation. Any stanza below implies
a private mount namespace — slinit auto-OR's *CLONE_NEWNS* into the
clone flags and **slinit-runner** sets up the requested mounts there
before exec'ing the service. The host filesystem is untouched.

The sandbox is a set of mounts in a mount namespace, and it confines a
service that runs as a user other than root. Against a service's own
code it does not hold in these cases, each measured with
**protect-system** = *strict*:

* A process with **CAP_SYS_ADMIN** remounts a read-only path writable
  and unmounts what hides a path, as it can under systemd. Not with
  **restrict-file-systems** = *yes*, nor with a **system-call-filter**
  that refuses *@mount*, nor without the capability.
* A process with **CAP_SYS_PTRACE** opens */proc/1/root* (or that of
  any process outside the sandbox) and writes the host's tree through
  it, with no mount call: **restrict-file-systems** and a filter on
  *@mount* do not stop it. Root with a
  **capability-bounding-set** that leaves *cap_sys_ptrace* out was
  refused there, and so was a non-root **run-as** user; the same user
  given *cap_sys_ptrace* through **capabilities** was not. Without the
  capability the kernel still lets a process into the root of another
  process of its own user that holds no capability it lacks, so a
  process of the service's user running outside the sandbox (one of
  the commands listed under **What the sandbox covers**, for one) lends
  it its view. With **private-pids** = *yes* the service's */proc* shows
  no process but its own, and */proc/1/root* is its own root.

So for a service running as root, set a **capability-bounding-set**
without *cap_sys_admin* and *cap_sys_ptrace*, or expect the settings
below to stop mistakes, not the service.

**Where the paths may lie** (since 4.18.0). The paths of
**temporary-filesystem**, **bind-paths** and **bind-read-only-paths**
(source and destination), **read-write-paths**, **read-only-paths**,
**inaccessible-paths**, **no-exec-paths** and **exec-paths** are
resolved by **slinit-runner**, as root, one component at a time, and
each mount is made on the directory or file found, not on the path a
second time. Three rules decide what a path may go through:

1.  A component that is not a symbolic link is entered, or used as the
    mount point, whoever owns it: a socket of root's in a directory of
    the service's user, another user's entry in a shared directory, a
    directory root made in a user's directory.
2.  A symbolic link is followed only when root owns the link and root
    owns the directory holding it, and that directory is not writable
    by group or others unless it is sticky: */var/run* -> */run*,
    */bin* -> *usr/bin*, a */srv/data* an administrator pointed at
    another disk, a link root made in */tmp*. Every other link fails
    the start, with an error naming the link and its directory: a
    user's link in */tmp*, any link in a directory a user owns, root's
    included, and a user's own relative link to a directory of their
    own beside it. Write the path the link leads to into the setting.
3.  On a FUSE file system that a user other than root mounted, and in
    everything reached through it, no link is followed, whatever owner
    it shows: the file system's daemon chooses the owners it reports.
    A FUSE file system root mounted, and virtiofs, are treated as any
    other.

In a user namespace (an unprivileged container) the files of the
host's root, who owns */*, */var*, */proc* and */dev* there, are shown
as owned by the overflow uid (65534), as are those of every other
owner outside the namespace's id map: a subordinate uid, the host's
*nobody*, the owner of a volume bound into the container. The runner
cannot tell these apart; it can tell them from a user *nobody* the
namespace itself maps, who is a user like any other. For rule 2 a
directory of an owner outside the map counts as root's when every
directory from */* down to it is root's or such an owner's and none of
them is writable by group or others; a link of that owner is then
followed in it when group and others cannot write the directory
itself, sticky or not. So the system's own links work in a container
(*/bin*, */var/run*, */proc/self*), a volume of an outside user
mounted below a directory that a user of the namespace owns does not
qualify, and neither does anything below a sticky */tmp* of the
host's.

A link directly in a directory that a group can write is refused even
when root owns both and the directory is setgid, as */usr/local* is on
systems that give it to a *staff* group (mode 2775): the members of
the group can replace the link.

All paths are checked before anything is created or mounted, so a
start refused for a link leaves nothing behind. A destination that is
missing is then created, a directory for each component, by root (mode
0755); when the start fails after that, the directories it made are
removed again. Before 4.18.0 the kernel followed every link, so a
service with a **run-as** user and a mount target below a directory of
that user's could, by putting a link there, have its next start mount
an empty tmpfs or a directory of its own over */etc* in its namespace,
or create directories anywhere as root. The service's user can still
make the start fail that way: keep mount targets out of directories
the service's user can write where you can; **slinit-check** warns
about one that is not.

**Paths that may be missing** (since 4.22.0). A path of
**read-only-paths**, **read-write-paths**, **no-exec-paths** or **exec-paths**
that does not exist when the service starts fails the start, and so does a missing source of **bind-paths** or
**bind-read-only-paths**. With a "-" before it (`-/srv/data`,
`-/srv/data:/mnt`) the entry is skipped then, as in systemd; a path that
exists and cannot be used, for a link or otherwise, still fails the
start.

The settings of this section need */proc* mounted where the service
starts (the mounts are made through */proc/self/fd*, and the mount
table is read from */proc/self/mountinfo*). Without it the start fails
(since 4.18.0); no setting is skipped. The service's own settings may
hide */proc* (**inaccessible-paths** = */proc*, a
**temporary-filesystem** or a bind on it): the runner keeps what it
needs open from before, and the order of the entries does not matter.
For a mount the runner steps into its */proc/self/fd* and back. If
the directory it was started in cannot be opened or entered again (root
is refused in a user's FUSE mount), the service starts in */*, as it
does when that directory is hidden by the sandbox, and a relative
**working-dir** fails the start instead of being taken from */*.

**private-devices**=*yes*|*no* (since 4.1.0)
:   Give the service a */dev* of its own: a tmpfs (*nosuid*, *noexec*)
    with only the pseudo devices *null*, *zero*, *full*, *random*,
    *urandom* and *tty*, the pseudo-TTY subsystem (*pts*, *ptmx*),
    */dev/shm*, */dev/mqueue*, */dev/hugepages*, */dev/log* and the
    */dev/fd* and */dev/std\** links; no disk, no */dev/mem*, no
    */dev/kmsg*. **CAP_MKNOD** and **CAP_SYS_RAWIO** leave the bounding
    set, so no device node can be made and no raw I/O done around it.
    systemd's **PrivateDevices=**, built as systemd builds it, except
    for the cgroup device filter systemd adds with it: set
    **device-policy** = *closed* for that. Applied by **slinit-runner**
    in the service's mount namespace; not with **chroot**.

**device-policy**=*auto*|*closed*|*strict* (since 4.1.0)
:   A cgroup device filter, an eBPF program on the service's cgroup that
    decides every open and **mknod**(2) of a device node by its
    processes, root's included. *strict*: only what **device-allow**
    lists. *closed*: that, and the pseudo devices *null*, *zero*,
    *full*, *random*, *urandom*, *tty*, *ptmx* and the pseudo-TTYs
    (read and write, not made). *auto* (the default): no filter unless
    **device-allow** lists something, then as *closed*. The filter is
    built when the service starts, attached to its cgroup before its
    process is forked into it, and replaces the one a previous start
    attached. A **reload-command** or **stop-command** runs under the
    same filter, a device whose node is gone by then still in it; if a
    reload changed the settings, the command has the filter built again,
    for the running service too, or, if that fails (a new entry names
    something that is no device), runs under the one the service has,
    and the reason is logged. A reload that takes it away has it
    detached at the next start or such command, as far as bpf(2) allows
    (a filter left behind is only stricter, so its removal failing does not fail the start). It needs
    a cgroup of the service's own and of no other service's (**slice**,
    or **cgroup** naming neither the root, a slice, the daemon's
    default cgroup nor one holding a loaded service): a description
    without one is refused, as a filter applies to the cgroup and every
    one below it. A filter that cannot be
    attached (a kernel without **CONFIG_CGROUP_BPF**, no cgroup v2, no
    privilege, as for **slinit --user**) fails the start, where systemd
    runs the service with every device and a warning. The hooks that
    run outside the service's cgroup (**pre-start-command**,
    **post-start-command**, **finish-command** and the like) are not
    filtered, where systemd filters **ExecStartPre=** too. systemd's
    **DevicePolicy=**, with the same program.

**ip-address-allow**=*addresses* (since 4.1.0)
:   A cgroup IP filter: two eBPF programs on the service's cgroup,
    judging each IP packet its processes' sockets receive by its source
    address and each one they send by its destination. An address in
    **ip-address-allow** passes; otherwise one in **ip-address-deny** is
    dropped; otherwise it passes. *addresses* are addresses and prefixes
    (*10.0.0.0/8*, *::1*) and the words *any*, *localhost* (127.0.0.0/8,
    ::1; also *localhost.localdomain* and names under *.localhost*, as
    systemd reads them), *link-local* and *multicast*; each line adds (**+=** too), an
    empty value clears. `ip-address-deny = any` with `ip-address-allow =
    localhost` is the usual pair. Unlike **namespace-net**, it leaves
    netlink, uevents and Unix sockets alone, which a daemon such as
    **udevd** needs. Sockets the service did not create, such as those
    **socket-listen** hands it, belong to slinit's cgroup and are not
    filtered. Attached, replaced and detached as **device-policy**'s
    filter, with the same need for a cgroup of the service's own and the
    same failure when it cannot be attached. systemd's
    **IPAddressAllow=** and **IPAddressDeny=**, with the same programs
    (no accounting).

**ip-address-deny**=*addresses* (since 4.1.0)
:   The addresses dropped unless **ip-address-allow** lists them; see
    there. systemd's **IPAddressDeny=**.

**socket-bind-allow**=*rule* (since 4.10.0)
:   A cgroup bind filter: two eBPF programs (cgroup/bind4, cgroup/bind6)
    on the service's cgroup judge each **bind**(2) of its processes. A
    bind an allow rule matches goes through; otherwise one a deny rule
    matches fails with EPERM; otherwise it goes through. *rule* is
    [*ipv4*|*ipv6*:][*tcp*|*udp*:][*port*[-*port*]] or *any*, each part
    optional: `socket-bind-allow = tcp:8080` with `socket-bind-deny =
    any` lets the service listen on TCP port 8080 and nothing else. A
    rule without ports matches every port, 0 (an ephemeral one) too.
    One rule per line, each adding (**+=** too), an empty value clears;
    at most 128 per list. The filter follows the process, not its
    network namespace. Attached, replaced and detached as
    **ip-address-allow**'s, with the same need for a cgroup of the
    service's own and the same failure when it cannot be attached.
    systemd's **SocketBindAllow=** and **SocketBindDeny=**, with the same
    decision, and one more case: an IPv4 socket bound with an *AF_UNSPEC*
    address, which the kernel takes for 0.0.0.0, is judged too (since
    4.22.0).

**socket-bind-deny**=*rule* (since 4.10.0)
:   The binds refused unless **socket-bind-allow** lets them through; see
    there. systemd's **SocketBindDeny=**.

**restrict-network-interfaces**=[*~*]*interface*... (since 4.24.0)
:   A cgroup filter of the network interfaces: two eBPF programs on the
    service's cgroup drop each IP packet its processes' sockets receive
    or send over an interface that is not listed, or with a leading *~*
    over one that is; a send fails with *EPERM*. Names are separated by
    blanks or commas. Each line adds to the list (**+=** too), but one of
    the other kind (with *~* where the first has none, or the reverse)
    takes its names out of it; an empty value clears. The loopback
    interface is an interface as any other: a service that needs
    *127.0.0.1* lists *lo*. The interfaces are looked up when the service
    starts: one that does not exist then is left out with a warning in
    the service's log, and an interface made later, or made again, is not
    the one the filter knows until the service is started again. The
    warning matters most with *~*: such an interface is not denied. The
    **reload-command** and **stop-command** run with the interfaces found
    at the start. An alternative name does as well. The
    names are those of slinit's own network namespace, so the setting is
    refused beside **network-namespace-path**. Attached, replaced and
    detached as **ip-address-allow**'s filter, with the same need for a
    cgroup of the service's own, the same failure when it cannot be
    attached, and the same sockets left alone (those **socket-listen**
    hands the service). Packet sockets (*AF_PACKET*) are not IP sockets
    and are not filtered: a service with *CAP_NET_RAW* can send and read
    over any interface with one. If it needs the capability, set
    **restrict-address-families** to a list without *AF_PACKET*, for
    example *AF_UNIX AF_NETLINK AF_INET AF_INET6*; if not, take it away
    (**capability-bounding-set**). Beside **namespace-net** only *lo* is
    sure to be the same interface in the service's own namespace; any
    other gives a warning when the service is loaded. systemd's
    **RestrictNetworkInterfaces=**.

**bind-network-interface**=*interface* (since 4.24.0)
:   Every IPv4 and IPv6 socket the service's processes make is bound to
    *interface*, as **SO_BINDTODEVICE** does, by an eBPF program on the
    service's cgroup. With a VRF this is `ip vrf exec`: the service, which
    need not know of VRFs, listens and connects in that one. The setting
    chooses the interface for a service that names none; it does not
    confine the service. An IPv4 packet that names an interface itself
    (*IP_PKTINFO*) goes over that one, and a process with *CAP_NET_RAW*
    can bind its socket to another. To confine the service, add
    **restrict-network-interfaces** with the same interface; for a VRF,
    list it and the interfaces in it. An interface that does not exist
    when the service starts fails the start, where systemd starts the
    service on every interface with a warning. Otherwise as
    **restrict-network-interfaces**. systemd's **BindNetworkInterface=**.

**device-allow**=*device* [*rwm*] (since 4.1.0)
:   A device the filter lets through, with the access: **r** read,
    **w** write, **m** mknod; all three when left out. *device* is a node
    (*/dev/fuse*, its numbers read when the service starts; one that
    does not exist is skipped with a note), */dev/char/*M*:*N or
    */dev/block/*M*:*N, or **char-***name* / **block-***name* for every
    device of a driver in */proc/devices* (*name* a glob such as
    *tty\**, a major number, or **\*** for the whole class). Each line
    adds one (**+=** too); an empty value clears the list. systemd's
    **DeviceAllow=**.

**private-tmp**=*yes*|*no*
:   Replace */tmp* and */var/tmp* with a fresh per-service *tmpfs*. The
    service sees an empty *tmp*; the host sees nothing. Equivalent to
    systemd's **PrivateTmp=**.

**protect-system**=*no*|*yes*|*full*|*strict*
:   *yes* read-only remounts */usr*, */boot* and */efi*. *full* adds
    */etc*. *strict* remounts the whole root */* read-only; only the
    paths listed in **read-write-paths**, plus whichever of */dev*,
    */proc*, */sys*, */tmp* and */var/tmp* are separate mount points
    (with the mounts below them), stay writable (use **private-tmp** to
    guarantee a writable */tmp*), and so do the **temporary-filesystem**
    mounts. */run* is read-only too (since 4.6.0, as in systemd 263;
    before, it was excepted, and a strict service could write the host's
    */run*). Under any level the service's own **runtime-directory**,
    **state-directory**, **cache-directory** and **logs-directory** stay
    writable, as systemd keeps them; **configuration-directory** does
    not. Since 4.15.0 **slinit-runner** makes each of them a mount point
    of its own before anything is made read-only, opening it by
    descriptor and following no symbolic link below its root (*/var/lib*
    and the others; a link in the root itself, such as a */var/log* on
    another disk, is followed), except one root made directly in the
    root, for a directory that is not the leaf (*/var/lib/foo* ->
    */data/foo* with **state-directory** = *foo/bar*), as systemd
    follows it; PID 1 creates and removes them by the same rule: any
    other link there fails the start, where it
    used to be followed, so a link the service left in its own directory
    could make another path writable at its next start. The mounts
    below such a directory keep the host's flags; a **read-only-paths**
    or **bind-read-only-paths** entry on the directory or below it (not
    one above it: the deeper path wins), and an **inaccessible-paths**
    entry on it or above it, still win, as in systemd. Under a
    **temporary-filesystem** or **bind-paths** mount above it the
    directory is bound again, as systemd does, on a mount point made in
    that mount (in a **bind-paths** source, that is a directory created
    on the host); a **bind-read-only-paths** mount above it from a tree
    without it hides it and fails the start. Every
    mount below a read-only path is remounted read-only too (until
    4.0.3, only the mount at the path was, so separate filesystems below
    it stayed writable). On Linux 5.12 and later the kernel remounts
    the whole tree in one call, whatever the paths of its mounts are at
    that moment, a mount under another mount included. On an older
    kernel the mounts are remounted one by one through their paths; a
    start in which one is not found at its path, because a directory
    above it is being renamed, is refused, and a mount root cannot get
    to is left as it is: one below a FUSE file system that a user
    mounted without *allow_other* lets only that user in, so it stays
    writable for a service that runs as that user. *no* (default)
    disables the remount.

**read-only-paths**=*path*...
:   Bind-mount each absolute path on top of itself and remount it
    read-only inside the sandbox, with every mount below it. A mount's
    *nosuid*, *nodev* and *noexec* stay as they were (until 4.0.3 the
    remount cleared them). Repeatable with `+=`. Paths must be
    absolute and free of `..` components.

**read-write-paths**=*path*...
:   Punch a writable hole through **protect-system**=*strict* for the
    listed paths. Applied before **read-only-paths**, so a path
    listed in both ends up read-only. The mounts below the path that
    the sandbox made read-only are writable again; one that was
    read-only already stays so, and so does a **protect-home**=*read-only*
    target or a **bind-read-only-paths** destination at or below the
    path: as in systemd, the deeper path wins, and of two on one path
    the read-only one. Repeatable with `+=`.

**protect-home**=*no*|*yes*|*read-only*|*tmpfs*
:   Hide */home*, */root* and */run/user* from the service. *yes*
    over-mounts each with an inaccessible (mode 0000) tmpfs; *read-only*
    ro-remounts them and every mount below them (*/run/user/<uid>*); *tmpfs* replaces them with empty read-only
    tmpfs (mode 0755, */root* 0700). Equivalent to systemd's **ProtectHome=**.

**inaccessible-paths**=*path*...
:   Hide each absolute path behind an empty inaccessible mount (an
    empty tmpfs for directories, */dev/null* bind for files). The
    service cannot read or list the original content. Repeatable with
    `+=`. A path that does not exist is skipped, so the setting hides
    only what a user other than root cannot move: whoever can write
    the directory holding the path can rename the entry away before
    the service starts, and nothing is hidden (**slinit-check** warns
    about such a directory). */* is refused (since
    4.18.0): an empty mount on the root directory hides nothing, since
    every absolute path passes under it.

**no-exec-paths**=*path*...
:   Nothing under each path may be executed: it is remounted *noexec* in
    the service's mount namespace, with every mount below it
    (since 4.6.0). Equivalent to systemd's **NoExecPaths=**. A path that does
    not exist fails the start. Repeatable with `+=`.

**exec-paths**=*path*...
:   Each path stays executable below a **no-exec-paths** one — the
    deeper path wins — and one on a mount the host made *noexec* becomes
    executable for this service (since 4.6.0). Equivalent to systemd's
    **ExecPaths=**: `no-exec-paths = /` with `exec-paths = /usr` lets the
    service run only programs under */usr* (a narrower list must keep
    the dynamic loader and the libraries, which **slinit-check**
    checks for the command).
    Repeatable with `+=`.

**network-namespace-path**=*path*
:   (since 4.6.0) Join the network namespace *path* names — */proc/PID/ns/net*,
    or a bind mount of one such as `ip netns add NAME` makes at
    */run/netns/NAME* — instead of running in the host's. The service
    gets a private mount namespace with a */sys* mounted from inside the
    joined namespace, so */sys/class/net* lists its interfaces (what was
    mounted below the old */sys*, the cgroup tree among it, is kept).
    *path* must name a network namespace when the service starts, or the
    start fails. **namespace-net** has no effect with it. Sockets slinit
    opens for the service (**socket-listen**) are still bound in the
    host's namespace. Equivalent to systemd's **NetworkNamespacePath=**.

**ipc-namespace-path**=*path*
:   (since 4.6.0) Join the IPC namespace *path* names (*/proc/PID/ns/ipc*,
    or a bind mount of one), so the service shares System V IPC and POSIX
    message queues with what runs there instead of with the host. Its
    */dev/mqueue* is remounted to show that namespace's queues, as systemd
    does. *path* must name an IPC namespace when the service starts, or
    the start fails; **namespace-ipc** has no effect with it. Equivalent
    to systemd's **IPCNamespacePath=**.

**protect-proc**=*default*|*noaccess*|*invisible*|*ptraceable*
:   Remount */proc* with the matching **hidepid=** option:
    *noaccess* hides PID entries of other users; *invisible* hides them
    entirely; *ptraceable* shows only PIDs the service can ptrace.
    Equivalent to systemd's **ProtectProc=**.

**proc-subset**=*all*|*pid*
:   Remount */proc* with **subset=pid** so the service sees only the
    per-PID directories — kernel knobs (*/proc/sys*, */proc/kcore*,
    etc.) become invisible. Combines with **protect-proc** in a single
    remount. Equivalent to systemd's **ProcSubset=**.

**bind-paths**=*src*|*src*:*dst*...
:   Bind-mount *src* onto *dst* (writable) inside the sandbox. If only
    *src* is given, *dst* defaults to *src*. The runner creates *dst*
    if missing, a directory, or an empty file when *src* is not one
    (since 4.22.0; before, such a start failed).
    A *src* below a **temporary-filesystem**, below */tmp* or */var/tmp*
    with **private-tmp**, below */home*, */root* or */run/user* with
    **protect-home** = *tmpfs*, or a device **private-devices** leaves
    out, is the host's, as in systemd (since 4.22.0; before, it was
    looked up in the empty directory and the start failed):
    `temporary-filesystem = /var/lib:ro` with
    `bind-paths = /var/lib/x` shows the service */var/lib/x* and
    nothing beside it. This needs Linux 5.2. Repeatable with `+=`. A *dst* of */* is refused (since
    4.18.0), here and for **bind-read-only-paths** and
    **temporary-filesystem**: the mount would not become the service's
    root, which every absolute path keeps reaching underneath it, and
    would be reachable through *..* only, where under
    **protect-system** = *strict* it was a writable copy of the root.
    The service does not load, and one whose path resolves to */*
    through a link does not start. systemd's
    *TemporaryFileSystem=/* with *BindReadOnlyPaths=* for what the
    service needs has no equivalent; **chroot** gives a service
    another root.

**bind-read-only-paths**=*src*|*src*:*dst*...
:   Like **bind-paths** but the resulting mount is read-only.
    Repeatable with `+=`.

**temporary-filesystem**=*path*|*path*:*options*...
:   Mount a fresh *tmpfs* at *path*; *options* (comma-separated) is
    forwarded to **mount**(2) verbatim, e.g. *size=64m,mode=0700*.
    Repeatable with `+=`. Equivalent to systemd's
    **TemporaryFileSystem=**. The tmpfs is owned by root with mode
    0755 unless *options* says otherwise, as systemd's is (since
    4.18.0; before, it had the kernel's default, 1777, writable by
    every user): for a service with a **run-as** user that is to write
    it, add *uid=NUMBER,gid=NUMBER,mode=0700* (tmpfs takes numeric ids),
    or *mode=1777* for the old behaviour.

## SECCOMP FILTER (Linux)

systemd-style seccomp-bpf filter installed in the child task just
before exec. Setting any stanza below auto-implies
**PR_SET_NO_NEW_PRIVS**, which the kernel requires for a non-root
seccomp install. The runner compiles the resolved list into BPF via
the internal **seccomp** package and installs it via the
**seccomp**(2) syscall; an install failure aborts the start.

slinit has the system call numbers of x86-64 and, since 4.24.0, of arm64
and riscv64. On any other architecture a filter that names a system call,
here or in the next section, fails the start rather than run the service
without it.

**system-call-filter**=*item*...
:   Each *item* is one of: a syscall name (e.g. *openat*; every
    syscall of x86-64, arm64 and riscv64 is known), a group token (e.g. *@system-service*), or a
    leading **~** prefix *only on the first item* to switch from
    allowlist (default) to denylist mode. The list is composable with
    `+=` across multiple lines. Unknown syscall names or groups are
    rejected at parse time. Equivalent to systemd's
    **SystemCallFilter=**.

    An item written *name*:*action* (*uname:EPERM*, *@clock:ENOSYS*) is
    refused with that action instead of the one of
    **system-call-error-number** (since 4.25.0). *action* is an errno name,
    a number from 0 to 4095, or *kill*. In a denylist it is one more
    refused item; in an allowlist it takes the call out of what the other
    items allow. Of several items naming the same call the last one
    counts. An errno of 0 makes the call do nothing and report success.
    slinit before 4.25.0 refuses to load a service with such an item.

    A name that one of those architectures has and the running one has not
    (*open*, *fork*, *stat* and *poll* on arm64 and riscv64,
    *riscv_hwprobe* elsewhere) is accepted, alone or in a group, and does
    nothing, as under systemd (since 4.24.0). Mind what that means for a
    list written on x86-64: denying *open* alone refuses nothing on arm64,
    where programs call **openat**, and an allowlist with *open* but not
    *openat* lets them open no file. The groups hold both.

    The groups are systemd's, generated from its *seccomp-util.c*
    (since 3.10.0; before, slinit kept twelve of its own whose members
    differed): *@aio*, *@basic-io*, *@chown*, *@clock*,
    *@cpu-emulation*, *@debug*, *@default*, *@file-system*,
    *@io-event*, *@ipc*, *@keyring*, *@known*, *@memlock*, *@module*,
    *@mount*, *@network-io*, *@obsolete*, *@pkey*, *@privileged*,
    *@process*, *@raw-io*, *@reboot*, *@resources*, *@sandbox*,
    *@setuid*, *@signal*, *@swap*, *@sync*, *@system-service*,
    *@timer*. `systemd-analyze syscall-filter` lists what each holds.

    An allowlist always admits *@default* (execve, exit, the time and
    sleep calls), as systemd's does, and the filter is installed last,
    right before the service's **execve**(2), so it filters the
    service and not the setup slinit-runner does for it.

    A system call newer than slinit's table cannot be named in a list. An
    allowlist answers it with *ENOSYS*, as a kernel without the call does,
    so that a C library that tries it falls back; since 4.25.0, as in
    systemd. Before, it took the action of any other refused call, and the
    default one killed the service. A denylist lets such a call through.

    An **io_uring**(7) request does the work of a system call without
    making one, so a seccomp filter never sees it. Where the kernel can
    filter io_uring (Linux 7.0 and later), every io_uring operation that
    stands for a refused system call is refused too, and the request
    fails with *EACCES*: *IORING_OP_OPENAT* when **open** or **openat**
    is refused, *IORING_OP_SOCKET* when **socket** is, and so on, with
    the mapping systemd uses. Only operations slinit knows of are
    refused, since a program cannot fall back from one the kernel still
    reports as supported. A filter that refuses **io_uring_setup**
    leaves nothing to do: the service cannot create a ring. On older
    kernels io_uring requests are not filtered, as under systemd; refuse
    **io_uring_setup** (or leave *@aio* out of an allowlist) to close
    that path there.

**system-call-architectures**=*name*...
:   Architectures the filter accepts: *native* (default — the running
    arch), *x86-64* / *amd64*, *x86* / *i386*, *arm64* / *aarch64*,
    *arm*, *riscv64* (since 4.24.0). Syscalls issued from any other architecture take the kill
    action, mirroring systemd's **SystemCallArchitectures=**. Unlike
    systemd, which filters each listed architecture with that
    architecture's own syscall numbers, slinit filters only the native
    one: a call through another listed architecture (*x86* on an x86-64
    host, *arm* on an arm64 one) is refused with the **system-call-error-number** action,
    whatever **system-call-filter** says, so a 32-bit program cannot run
    under the filter. Before 4.0.3 such a call was matched against the
    native numbers, where it means a different call (i386 **mount** is
    x86-64 **access**), so a denylist missed it. Set
    without **system-call-filter** — as is **system-call-log** or
    **system-call-error-number** — it refuses nothing else: every
    native syscall is allowed. Before 4.0.3 any of the three set alone
    refused every syscall, and the service died at its first one.
    The x32 ABI is never accepted: on x86-64 an x32 call (number with
    bit 30 set) is killed, as libseccomp does unless x32 is allowed.
    Before 4.0.3 such a call passed the arch check and missed every
    entry, so a denylist let it through.

**system-call-error-number**=*kill*|*log*|*trap*|*errno-name*|*errno-number*
:   Action for syscalls that do NOT match an allow entry (or DO match
    a deny entry). *kill* (default) sends **SECCOMP_RET_KILL_PROCESS**;
    *kill-process* is an alias of *kill*; *log* / *trap* use the
    corresponding seccomp returns; any errno name (*EPERM*,
    *EAFNOSUPPORT*, *ENOSYS*, ...; until 3.18.0 only five were known and
    the rest had to be given by number) or numeric
    value (1..4095) returns
    **SECCOMP_RET_ERRNO** with that value. Equivalent to systemd's
    **SystemCallErrorNumber=**.

**system-call-log**=*item*...
:   Syscalls (names or *@group* tokens) that always trigger
    **SECCOMP_RET_LOG**. Useful for observing a process before
    tightening the filter. Repeatable with `+=`. Equivalent to systemd's
    **SystemCallLog=**: the list is installed as a seccomp filter of its
    own, so a call that **system-call-filter** refuses stays refused —
    the kernel takes the most restrictive answer. Before 4.0.3 a listed
    call ran even when the filter refused it.

**io-uring-filter**=[**~**]*operation*...
:   (since 3.18.0) Restricts the **io_uring**(7) operations the service
    may submit.
    Each *operation* is an *IORING_OP_* constant in lower case without
    the prefix (*read*, *openat*, *socket*, *uring_cmd*, ...), separated
    by spaces or commas. Without **~** only the listed operations are
    allowed, and so are none of the operations of a newer kernel that
    slinit does not know of; with **~** the listed operations are
    denied. The first assignment decides which kind of list it is; a
    later assignment of the other kind removes its operations from the
    list, and an empty assignment resets it. A denied request fails with
    *EACCES*. Where the kernel cannot filter io_uring (before Linux
    7.0), **io_uring_setup**(2) fails with *ENOSYS* instead, so programs
    fall back to plain system calls. Equivalent to systemd's
    **IOUringFilter=**, except that an operation name slinit does not
    know is an error rather than ignored with a warning: in a deny list,
    a misspelt name would otherwise leave that operation allowed.

## RESTRICT*/PROTECT* HARDENING (Linux)

systemd-style hardening knobs. Each is a yes/no toggle. Active knobs
expand at runner-side to a fixed seccomp deny filter (installed
alongside any user **system-call-filter** — the kernel picks the most
restrictive action across all loaded filters) and/or a small mount
operation. **PR_SET_NO_NEW_PRIVS** is set whenever a knob installs a
seccomp filter (every knob except **protect-control-groups**; for
**memory-deny-write-execute** only when slinit runs without
*CAP_SYS_ADMIN*). A blocked call fails with an error and
the process carries on, as under systemd: *EPERM* for a refusal,
*EAFNOSUPPORT* from **restrict-address-families**, and *ENOSYS* where the
caller is meant to fall back to an older call that can be checked
(**clone3**(2), **openat2**(2)). Until 3.18.0 a blocked call killed the
process, which took down any program that probes and copes without the
call — under **restrict-namespaces**, every threaded program, since
glibc's **pthread_create**(3) tries **clone3** first. A syscall made
through a foreign ABI (a 32-bit call on x86-64, arm64 or riscv64 or, since
4.0.3, an x32 call on x86-64) is still killed.
**system-call-error-number** does not apply to these filters. slinit
knows syscall numbers on x86-64, arm64 and riscv64 (before 4.24.0, on
x86-64 only): on another architecture a knob that installs a seccomp
filter fails the start rather than run the service unprotected (since
4.0.3; before, the filter refused nothing).
The mount-based knobs (**protect-kernel-tunables**,
**protect-kernel-modules**, **protect-control-groups**,
**protect-kernel-logs**) additionally auto-imply *CLONE_NEWNS* so the
operations are confined to the service's private mount namespace. Paths
these hide or make read-only that do not exist are skipped.

**protect-kernel-tunables**=*yes*|*no*
:   Read-only remount */proc/sys*, */proc/sysrq-trigger*, */proc/irq*,
    */proc/bus*, */proc/fs*, */proc/acpi*, */proc/apm*, */proc/asound*,
    */proc/latency_stats*, */proc/mtrr*, */proc/scsi*,
    */proc/timer_stats* and */sys* (with the mounts below them, except
    */sys/fs/cgroup* and */sys/fs/selinux*), hide */proc/kallsyms* and
    */proc/kcore*, and deny **_sysctl**(2), as systemd's
    **ProtectKernelTunables=** does, and also **iopl**(2),
    **ioperm**(2), **swapon**(2), **swapoff**(2), which systemd leaves
    to **SystemCallFilter=**. Until 4.0.3 only */proc/sys* was made
    read-only.

**protect-kernel-modules**=*yes*|*no*
:   Deny **init_module**(2), **finit_module**(2),
    **delete_module**(2), hide */usr/lib/modules* and drop
    *CAP_SYS_MODULE* from the bounding set (since 4.0.3). Equivalent to
    systemd's **ProtectKernelModules=**.

**protect-kernel-logs**=*yes*|*no*
:   Deny **syslog**(2), bind-mount */dev/null* over */dev/kmsg* and
    */proc/kmsg*, and drop *CAP_SYSLOG* from the bounding set (the last
    two since 4.0.3). Equivalent to systemd's **ProtectKernelLogs=**.

**protect-clock**=*yes*|*no*
:   Deny **clock_settime**(2), **clock_adjtime**(2),
    **settimeofday**(2), **adjtimex**(2), and drop *CAP_SYS_TIME* and
    *CAP_WAKE_ALARM* from the bounding set (since 4.0.3). systemd's
    **ProtectClock=** also adds a device filter, which lets the service
    read the RTC and open no other device but the pseudo devices; slinit
    does not add one with it (**device-policy** = *closed* and
    **device-allow** = *char-rtc r* do).

**protect-control-groups**=*yes*|*no*
:   Read-only remount */sys/fs/cgroup*. Equivalent to systemd's
    **ProtectControlGroups=**.

**protect-hostname**=*yes*|*no*
:   Deny **sethostname**(2), **setdomainname**(2), and make
    */proc/sys/kernel/hostname* and */proc/sys/kernel/domainname*
    read-only in a private mount namespace. Equivalent to systemd's
    **ProtectHostname=**.

**lock-personality**=*yes*|*no*
:   Refuse changing the execution domain: a **personality**(2) call
    with any argument but the current personality, or 0xffffffff to
    query it, fails with *EPERM*. The personality locked
    is the one in effect at exec, after **personality=** if set.
    Equivalent to systemd's **LockPersonality=**, which allows the
    query since v263. Before 3.6.0 slinit meant to refuse every call
    but, through a missing syscall-table entry, refused none.

**restrict-realtime**=*yes*|*no*
:   Allow **sched_setscheduler**(2) to select only *SCHED_OTHER*,
    *SCHED_BATCH* or *SCHED_IDLE* (with or without
    *SCHED_RESET_ON_FORK*); any other policy, *SCHED_FIFO*, *SCHED_RR*,
    *SCHED_DEADLINE* or one added later, fails with *EPERM*.
    **sched_setattr**(2) is refused outright, since its argument is a
    struct pointer the filter can't inspect. Equivalent to systemd's
    **RestrictRealtime=**.

**restrict-namespaces**=*yes*|*no*|*types*|~*types*
:   Deny **unshare**(2) / **clone**(2) when the flags include any
    *CLONE_NEW\** bit, and every **setns**(2). **clone3**(2) keeps its
    flags behind a user pointer, so it fails with *ENOSYS*: glibc and
    others then fall back to **clone**(2), which is checked, so threads
    still work. Equivalent to systemd's **RestrictNamespaces=**.

    A space-separated list of namespace types — *cgroup*, *ipc*, *net*,
    *mnt*, *pid*, *user*, *uts*, *time* — allows those and refuses the
    rest; with a leading **~** it refuses those and allows the rest
    (since 4.15.0). The types allowed may be created and joined; for
    the others **unshare**(2), **clone**(2) and **setns**(2) with their
    flag fail with *EPERM*, as does **setns**(2) with an *nstype* of 0,
    which joins whatever type the descriptor names. Unless *mnt* is
    allowed, the other ways to a mount namespace are refused too:
    **unshare**(2) with *UNSHARE_EMPTY_MNTNS*, **open_tree**(2) and
    **open_tree_attr**(2) with *OPEN_TREE_CLONE* or
    *OPEN_TREE_NAMESPACE*, and **fsmount**(2). Every type allowed is
    the same as *no*; an unknown type is a load error. Unlike systemd,
    one assignment replaces the last (systemd merges lists); the
    converter merges a unit's lines as systemd does.

**restrict-suidsgid**=*yes*|*no*
:   Deny every call that would give a file or directory the *S_ISUID*
    or *S_ISGID* bit: **chmod**(2), **fchmod**(2), **fchmodat**(2),
    **fchmodat2**(2), and creating with such a mode through
    **open**(2) / **openat**(2) (with *O_CREAT* or *O_TMPFILE*),
    **creat**(2), **mkdir**(2), **mkdirat**(2), **mknod**(2) and
    **mknodat**(2). **openat2**(2) keeps its flags in a structure the
    filter cannot read, so it fails with *ENOSYS* and callers use
    **openat**(2). On Linux 7.0 and later the same check applies to
    files created through **io_uring**(7) (*IORING_OP_OPENAT* and
    *IORING_OP_OPENAT2*, whose flags io_uring does expose), which fail
    with *EACCES*. Equivalent to systemd's **RestrictSUIDSGID=**.
    Before 3.18.0 only the chmod family was covered, so a service could
    still create a set-user-ID file with **open**(2).

**restrict-file-systems**=*yes*|*no*
:   Deny the entire mount syscall family: **mount**(2),
    **umount2**(2), **fsopen**(2), **fsconfig**(2), **fsmount**(2),
    **fspick**(2), **move_mount**(2), **open_tree**(2),
    **open_tree_attr**(2), **mount_setattr**(2), **pivot_root**(2) —
    systemd's *@mount* group but **chroot**(2). The last three were
    missing before 4.0.3, so **mount_setattr** could make a read-only
    mount writable. Classic
    seccomp-BPF cannot inspect the fsname string; the most-
    restrictive interpretation ships (deny all). systemd's
    fstype allow-list variant requires BPF-LSM.

**restrict-address-families**=*AF_INET* *AF_UNIX* *AF_INET6* ...
:   Allow-list of address families for **socket**(2); anything not
    listed fails with *EAFNOSUPPORT*, so a program that tries IPv6 and
    falls back to IPv4 still works. **socketpair**(2) is not affected,
    as under systemd: it only makes connected *AF_UNIX* pairs. On Linux
    7.0 and later the same list applies to sockets created through
    **io_uring**(7) (*IORING_OP_SOCKET*), which fail with *EACCES*. Empty
    directive value = deny every socket call. Repeatable via *+=*.
    Every *AF_\** name systemd takes is recognised (case-insensitive,
    *AF_* optional); before 4.22.0 only ten were, and a service naming
    another, such as *AF_QIPCRTR* or *AF_ALG*, did not start. Use numbers
    for any other family. An unknown name is not caught at parse time —
    it fails the start.

**memory-deny-write-execute**=*yes*|*no*
:   **prctl**(2) *PR_SET_MDWE* with *PR_MDWE_REFUSE_EXEC_GAIN*.
    Kernel 6.3+ required; older kernels return *EINVAL* and slinit
    fail-closes to match the operator's stated intent. Since 4.22.0 a
    seccomp filter also refuses **shmat**(2) with *SHM_EXEC* (*EPERM*),
    which the kernel check does not cover; it applies on x86-64 and,
    since 4.24.0, on arm64 and riscv64, there through the 32-bit ABI too,
    and does not limit the service to the native ABI.

Runner-side ordering: **memory-deny-write-execute** and the shared
*PR_SET_NO_NEW_PRIVS* prctl run before the hardening filters are
installed, but after any user **system-call-filter** — so a user filter
that denies **prctl**(2) breaks **memory-deny-write-execute**. Each
**restrict-\*** directive installs as its OWN seccomp filter; the
kernel stacks filters and takes the most restrictive result.

## NAMESPACES (Linux)

**namespace-pid**=*yes*|*no*, **namespace-mount**=*yes*|*no*,
**namespace-net**=*yes*|*no*, **namespace-uts**=*yes*|*no*,
**namespace-ipc**=*yes*|*no*, **namespace-user**=*yes*|*no*,
**namespace-cgroup**=*yes*|*no*
:   Create the corresponding new namespace before exec. **namespace-pid**
    alone leaves the host's */proc* in place, so the service still sees
    every process there; **private-pids** does not.

    With a **slice** or **cgroup**, **namespace-cgroup** needs **clone3**(2):
    where that is refused, as by Docker's default seccomp filter, the
    service fails to start and the error says so.

    In the network namespace of **namespace-net**, **slinit-runner**(8)
    brings the loopback interface *lo* up (with 127.0.0.1 and ::1), as
    systemd does for **PrivateNetwork=**; a failure is logged and the
    service starts, as under systemd. Joining a namespace
    (**network-namespace-path**) leaves its *lo* as it is. Since 4.15.0;
    before, *lo* stayed down and the service could not reach itself.

    Since 4.24.0 **namespace-net** and **namespace-ipc** bring a mount
    namespace too, as **namespace-mount** makes it, in which
    **slinit-runner** mounts a new */sys* (what is mounted below the
    host's, the cgroup tree among it, is kept) and a new */dev/mqueue*
    (where that directory exists), as systemd's **PrivateNetwork=** and
    **PrivateIPC=** do. Before, the service found the host's interfaces
    in */sys/class/net* and the host's message queues as files, and what
    it mounted was mounted on the host. Where the environment allows
    neither mount, as in many containers, the reason is logged and the
    service starts with the host's; so it does without the runner, and
    with **namespace-ipc** in a **namespace-user** whose map has no ID 0. A
    **chroot** gets the new ones through **mount-api-vfs**. A service that
    has to mount for the host says **namespace-mount = no**: it then keeps
    the host's mounts, */sys* and */dev/mqueue*, unless a sandbox or
    **protect-\*** setting needs a mount namespace anyway.

    In the mount namespace of **namespace-mount**, **slinit-runner**(8)
    makes */* a slave before anything is mounted, then shared again
    inside the namespace, as systemd's **PrivateMounts=** does: no mount
    the service makes reaches the host, the host's later mounts still
    reach the service, and the service's own reach the namespaces it
    creates. The sandbox and **protect-\*** settings then make it
    private. With a **namespace-user** whose map has no ID 0,
    the runner cannot remount: the kernel has already made every mount
    a slave, which the runner checks in */proc/self/mountinfo* (the start
    fails if one is still shared), and the namespace stays slave. Since 4.15.0; before, the namespace kept the host's
    propagation, and where */* is shared (a host systemd booted, many
    containers) the service's mounts appeared on the host. The runner is
    needed: without it a service with **namespace-mount** fails to start.

    With **namespace-user** or **private-users** a path of the sandbox settings
    (**read-write-paths**, **bind-paths** and the others) may go through
    a symbolic link only where the map has root of slinit's own
    namespace as the owner of the link and of its directory. All other
    owners show alike there, and one of them may be a user who made the
    link to lead the sandbox elsewhere; the start fails and names the
    link. Where slinit runs in a container whose root file system belongs
    to a user outside it, that includes the system's own links: write
    */run* for */var/run*. (Since 4.21.0; before, such links were
    followed.)

**private-pids**=*yes*|*no* (since 4.10.0)
:   Run the service in a PID namespace of its own, with a */proc* that
    lists only that namespace's processes: systemd's **PrivatePIDs=**.
    slinit-runner mounts the new procfs in a mount namespace of the
    service's own, before the sandbox and the **protect-kernel-\***
    settings, which then act on it; with **chroot** it is mounted in the
    jail, as **mount-api-vfs** does. The service's process is PID 1 of
    the namespace, so, as under systemd, a SIGTERM it has no handler for
    is ignored and a stop falls through to SIGKILL after **stop-timeout**.
    Control processes (**stop-command**, **reload-command**) stay in
    slinit's PID namespace, as systemd's do, so *$MAINPID* names the
    service there.
    For **type**=*scripted* it applies to the start command since 4.22.0
    (before, the setting was ignored): what that command leaves running
    is killed when it exits.
    Refused for **type**=*bgprocess*: the kernel kills a PID namespace
    with its first process, and the launcher exits by design. Needs
    privilege to mount, so a **slinit --user** service with it fails to
    start.

**private-users**=*yes*|*no*|*self*|*identity* (since 4.21.0)
:   Run the service in a user namespace of its own that maps IDs to
    themselves: systemd's **PrivateUsers=**.

    *self*, or *yes*, maps root, the **run-as** user and group and the
    supplementary groups, and nobody else: every other user's files and
    processes show as *nobody* (65534). *identity* maps the IDs 0 to
    65535. Either way the service's capabilities hold only inside the
    namespace: a service run as root cannot load a module, set the
    clock, trace another process or, with *self*, read a file another
    user keeps to itself. It still owns what root owns. A capability
    from **capabilities** is worth nothing over the host, so
    *CAP_NET_BIND_SERVICE* does not open a port below 1024 in the
    host's network namespace. systemd's *full* and *managed* are not
    supported.

    The control commands (**stop-command** and the rest) run in such a
    namespace too, except one systemd would run with the **+** prefix.
    The start fails when the namespace cannot be made: the limit
    *user.max_user_namespaces* is reached, or slinit itself runs in a
    container that has not the IDs (*identity* needs 65536 of them in
    one range). A **slinit \--user** instance can map its own user, and so
    has *self* only.

    The service's other namespaces belong to this one, where under
    systemd they belong to the host. So a service run as root that keeps
    *CAP_SYS_ADMIN* can unmount what the sandbox mounted: the
    **protect-\*** mounts, **inaccessible-paths**,
    **temporary-filesystem**, **private-tmp** and the bind mounts. Most
    of that it can do without **private-users** too, but not with
    **private-devices**: there the host's */dev* is taken away first,
    which the kernel does not allow in a user namespace, so it stays
    under the private one, and after an unmount the service has the
    host's device nodes back, the disks among them, which root owns and
    may open. Take *CAP_SYS_ADMIN* away with **capability-bounding-set**
    from a root service with both settings; one with **run-as** and no
    capabilities cannot unmount anything.

    For the same reason these are refused at load beside **private-users**: **protect-proc** and **proc-subset**,
    **mount-api-vfs** with **chroot**, **network-namespace-path**,
    **ipc-namespace-path**, **mlockall** and **smack-process-label**. A
    **temporary-filesystem** entry whose *uid=* or *gid=* is not mapped
    is refused at load as well, or fails the start where the service's
    IDs are known only then (**dynamic-user**).

    These fail the start, where without **private-users** the service
    runs: an **exec-paths** entry on a mount that is *noexec*, and a
    **read-write-paths** one on a mount that is read-only, since a mount
    the host made cannot be loosened from inside; a path named in the
    sandbox settings that lies in a directory closed to everyone but a
    user who is not mapped; and, before Linux 5.12, a mount in such a
    directory with **protect-system** = *strict* or another setting that
    covers it.

    **namespace-user** makes the same kind of namespace with maps of your
    own, and is refused together with this one.

**namespace-uid-map**=*inside*:*outside*:*count*, **namespace-gid-map**=*inside*:*outside*:*count*
:   ID mappings written into */proc/PID/uid_map* and */proc/PID/gid_map*
    when **namespace-user=yes**; *count* must be positive. Several
    mappings may be given with `+=`; a plain `=` replaces the list. To
    map the service's IDs to themselves use **private-users**.

    **run-as** names IDs of the namespace: with *0:100000:65536* and
    **run-as** = *1000* the service is UID 101000 on the host. Without
    **run-as** it is slinit's own user where the map has that one
    (*0:0:65536*), and else the namespace's root, UID 100000 on the host
    in the first example. With only one of the two maps given, the other
    ID stays slinit's own: a service with a **namespace-uid-map** alone is
    in root's group on the host. Its credentials, its
    **runtime-directory** and the like, and a delegated cgroup belong to
    that host user, and
    **remove-ipc** removes that user's objects; with **dynamic-user** the
    directories stay the pool UID's. No ID may be above 4294967294.
    A map without the ID the service is
    to run as fails the start. A hook, which runs outside the namespace,
    is the host's user of the **run-as** number. (Since 4.23.0; before, a
    service without **run-as** whose map left slinit's user out kept
    running as it on the host, and the files went to the host's user of
    the **run-as** number.)

## CGROUPS (cgroup v2)

**cgroup**=*path* (alias **run-in-cgroup**)
:   Absolute cgroup v2 directory the service is moved into before
    exec; it must lie under */sys/fs/cgroup* and is created if
    missing. A path outside it is not rejected at load: the start
    logs a warning and the service runs without the cgroup, as it does
    when the cgroup cannot be created or a value written to it. The
    warning is in slinit's log since 4.24.0, before only on its standard
    error; a service that keeps restarting logs it once an hour. When
    neither **cgroup** nor **slice** is set, the daemon's
    **\--cgroup-path** is used. That cgroup is shared by every service
    without one of its own, and so are the values written to it: a
    **cgroup-memory-max** there caps all of them together, and without
    **\--cgroup-path** it is written nowhere. Give a service with
    resource settings a **slice** (`slice = system.slice`); since 4.15.0
    the loader, and **slinit-check**, warn about one that has none. A
    systemd unit loaded directly that sets resource-control directives
    and no **Slice=** gets *system.slice*, as systemd gives it.

    The cgroup is taken for the service's own: what signals all of it
    (**kill-all-on-stop**, **kill-mode** = *control-group* or *mixed*,
    **exit-type** = *cgroup*) reaches every process in it and below it,
    another service's too. Since 4.25.0 a description that has one of
    these, or **delegate**, with the root of the hierarchy
    (*/sys/fs/cgroup*, or a directory above it) is refused, for a stop
    would signal every process of the machine; so is one with the cgroup
    slinit itself runs in, or one above that (only the daemon knows it,
    **slinit-check** does not say); and the loader and
    **slinit-check** warn where the cgroup is, or holds, that of another
    loaded service or the **\--cgroup-path** one.

    The kernel does not let a cgroup both hold processes and limit the
    cgroups below it. So a service in a cgroup below the one another
    loaded service runs in, whether that one is started or not, runs
    without its limits, and the log names the other (since 4.21.0;
    before, the service above could no longer start). With a
    **delegate-subgroup** a service runs in that subgroup, not in its
    cgroup. The **\--cgroup-path** cgroup counts when a loaded service
    has neither **cgroup** nor **slice** and so runs in it, or a process
    is in it; otherwise the limits below it apply. A service loaded only
    after a limited one below its cgroup has started cannot start while
    that one runs: one that falls to **\--cgroup-path**, or whose own
    **cgroup** is a *\*.slice* directory or the parent of the limited
    one. Its start fails with the reason. Give each a cgroup beside the
    other, in a slice.

    Controllers that an idle cgroup still hands down are taken out, with
    a warning, when a service is about to run in it (since 4.21.0).

**slice**=*name*
:   Hierarchical parent, systemd-style. With no **cgroup** of its own the
    service runs in */sys/fs/cgroup/*\<slice\>*/*\<service\>, so a family
    of services can be capped together by setting limits on the slice
    without editing any of them. Nested slices are written as a path
    (`system.slice/database.slice`), where systemd encodes nesting in the
    name with dashes; **slinit-systemd-convert**(8) and the direct unit
    loader translate `Slice=user-1000.slice` into
    `user.slice/user-1000.slice` for you. In a container the slice is
    made below the cgroup of the container (since 4.24.0; see
    **slinit**(8)). In a user instance the slice
    is made under the instance's own cgroup when that was delegated to
    it, and ignored otherwise (see *User instances* in **slinit**(8)).

**delegate**=*yes*|*no*|*controller* [*controller*...] (since 2.6.0)
:   Hand this service's own cgroup subtree to the service, so a payload
    that manages cgroups itself — a container runtime, a worker pool that
    caps its workers, a nested service manager — can create and configure
    children inside it. Default *no*. A controller list is the narrower
    and usually better answer: `delegate = memory pids` says what the
    payload may do, where *yes* grants whatever the parent happens to
    offer and so changes meaning when the parent does. In a slice, *yes*
    enables every controller the root has on each slice above (since
    4.21.0), *cpu* included: CPU time is then shared out per cgroup, and
    a kernel built with *CONFIG_RT_GROUP_SCHED* may refuse *cpu*, or let
    no thread outside the root cgroup become realtime
    (**sched-policy**, audio). Name the controllers to avoid that.

    What slinit does: creates the cgroup, enables the named controllers in
    the **parent's** *cgroup.subtree_control*, and in those of the slices
    above it up to the root (since 4.21.0; a user instance stops at its
    own delegated cgroup, and a system instance that is not PID 1 writes
    the parent's alone), so they are available inside
    the service's cgroup, and — when the service runs unprivileged
    (**run-as**) — chowns the cgroup directory, *cgroup.procs*,
    *cgroup.subtree_control* and *cgroup.threads* to that user, and with
    the memory controller *memory.oom.group* and *memory.reclaim* (since
    4.24.0), as systemd and the kernel's */sys/kernel/cgroup/delegate* have
    it. Nothing else is chowned, so the payload can manage its subtree without being
    able to rewrite the limits set on it.

    What the payload must do: move its own processes into a child cgroup
    before enabling controllers in its *cgroup.subtree_control*. The
    kernel refuses that write while the cgroup holds processes, and the
    service's main process is in it, so slinit cannot do this on the
    payload's behalf. This is cgroup v2's "no inner processes" rule and
    delegation is the point at which it becomes the payload's problem.
    **delegate-subgroup** starts the main process in a child to begin
    with.

    A **stop-command** or **reload-command** of a delegated service runs
    in its *.control* child, as systemd runs its control processes (since
    4.10.0): once the payload has enabled controllers, the service's own
    cgroup is an inner node, and a process started there was refused by
    the kernel, so the command never ran.

    The service's user can freeze what is in the delegated cgroup. A
    process that starts there, or in an explicit **cgroup** inside one
    another user controls, therefore begins in slinit's own cgroup, in
    **slinit-runner**, and is moved before it runs the command
    (since 4.21.0): a freeze holds that process and not slinit. Without
    **slinit-runner** it is moved only after it has started, and a service
    with a device, IP or bind filter is refused.

    Where the system refuses **clone3**(2), as Docker's default seccomp
    filter does, no process can begin in a cgroup, and every service with
    one starts in this way (since 4.24.0). Where the limits leave
    **slinit-runner** little room (fewer than 16 tasks or 32 MiB), it enters
    the cgroup only as its last act before the command, so that a small
    **cgroup-pids-max** holds for the command and does not stop its start.
    On a kernel before 5.16 without the fix for CVE-2021-4197 the kernel
    refuses that to a **run-as** user, and such a service does not start;
    give it more room there.

    On stop, a delegated cgroup is reclaimed together with the children
    the payload left behind, deepest first. Each removal is still an
    *rmdir*, so anything that still holds processes is left exactly as it
    was. Without this a payload that exits untidily would leak one set of
    directories per restart, since an *rmdir* of the parent can never
    succeed again.

    Processes that outlive the main one keep a stop from removing the
    cgroup. The next start does it first, when nothing runs there any more
    (since 4.21.0).

    Otherwise a start fails when the cgroup still hands controllers down
    and more than 512 empty cgroups are below it, or it and they hand them
    down over more than 5 levels (since 4.21.0): remove them
    (**find** *cgroup* **-mindepth 1 -type d -delete**) and start the
    service again.

**delegate-subgroup**=*name* (since 4.10.0)
:   With **delegate**, start the main process in the child cgroup *name*
    of the service's cgroup, which slinit creates and, for a **run-as**
    service, hands to the user as it does the delegated cgroup: systemd's
    **DelegateSubgroup=**. The delegated cgroup then holds no process,
    so the payload can enable controllers for its children at once (a
    container runtime, a nested manager). Limits and device or IP
    filters stay on the service's cgroup, which the child inherits. The
    name must be a cgroup name of its own: no */*, no leading *\_* or
    *.*, not a file the kernel puts there (*cgroup.procs*,
    *memory.max*). With **namespace-cgroup** the namespace's root is
    still the service's cgroup, so the payload can manage what it was
    given: the process is born there and moved into the subgroup before
    it runs, as systemd does. **guess-main-pid** looks for the main
    process in the subgroup. Without **delegate** it does nothing
    (**slinit-check** warns).

**cgroup-memory-max**=*N*, **cgroup-memory-high**=*N*,
**cgroup-memory-min**=*N*, **cgroup-memory-low**=*N*,
**cgroup-swap-max**=*N*
:   Memory controller knobs (write-through to *memory.max*, *memory.high*, …).

**cgroup-pids-max**=*N*
:   pids.max.

**cgroup-cpu-weight**=*N*, **cgroup-cpu-max**=*spec*
:   cpu.weight, cpu.max.

**cgroup-io-weight**=*N*
:   io.weight.

**cgroup-io-read-bandwidth-max**=*device* *bytes*
:   (since 4.6.0) Cap the service's reads from *device* at *bytes* per
    second (io.max *rbps*). *device* is a block device node, any path on
    the file system to limit, or *MAJ*:*MIN*; a path is resolved when the
    service starts — a btrfs file system to its device, a LUKS or LVM
    device to the disk under it, a partition to its whole disk — as
    systemd does (a
    number fixed in the description would name another disk after a
    reboot). *bytes* takes K, M, G, T, P, E as powers of 1000, fractions
    (*1.5G*), or *infinity*. A device that cannot be resolved (missing, or a file
    system with no block device behind it, such as tmpfs) is logged and
    skipped. Repeatable, one device each; the service needs a cgroup of
    its own (**slice** or **cgroup**). Equivalent to systemd's
    **IOReadBandwidthMax=**.

**cgroup-io-write-bandwidth-max**=*device* *bytes*
:   (since 4.6.0) The same for writes (io.max *wbps*); systemd's
    **IOWriteBandwidthMax=**.

**cgroup-io-read-iops-max**=*device* *count*
:   (since 4.6.0) Cap read operations per second (io.max *riops*);
    systemd's **IOReadIOPSMax=**.

**cgroup-io-write-iops-max**=*device* *count*
:   (since 4.6.0) Cap write operations per second (io.max *wiops*);
    systemd's **IOWriteIOPSMax=**.

**cgroup-io-device-weight**=*device* *weight*
:   (since 4.6.0) The service's io weight on *device*, 1 to 10000
    (io.weight); systemd's **IODeviceWeight=**.

**cgroup-io-device-latency-target**=*device* *time*
:   (since 4.6.0) The latency target on *device* (io.latency *target*),
    a time span such as *25ms*; systemd's **IODeviceLatencyTargetSec=**.

**cgroup-cpuset-cpus**=*list*, **cgroup-cpuset-mems**=*list*
:   cpuset.cpus, cpuset.mems.

**cgroup-hugetlb**=*size N*
:   hugetlb.\<size\>.max. *N* is written as given and the kernel
    reads it as a byte limit (suffixes K, M, G accepted), rounded down
    to whole pages; it is not a page count. `cgroup-hugetlb=2MB 8M`
    allows four 2 MB pages, while `2MB 4` allows none.

**cgroup-setting**=*file value*
:   Generic write to any controller knob: *file* is the basename
    inside the cgroup directory (no slashes, no `..`), *value* is
    the literal contents to write.

**slice-setting**=*slice file value* (since 4.25.0)
:   A limit of the service's **slice**, or of one above it, over all the
    services in it together: *slice* is written as **slice** has it, *file*
    and *value* as for **cgroup-setting**. For an *io.\** file the value may
    begin with a device, a path or *MAJ:MIN*. May be repeated.

        slice = db.slice/db-pg.slice
        slice-setting = db.slice memory.max 4G
        slice-setting += db.slice pids.max 500

    slinit has no slice units, so each service of a slice can bring its
    limits. They are written before the first of them starts, and again
    when a start finds them changed or the cgroup a new one; what is
    written into the cgroup by hand meanwhile is left alone. Where services
    name different values for one file, that of the description loaded
    last holds. A limit that no loaded service names any more is lifted by
    the next start in the slice: after a change to a *.slice* unit,
    **slinitctl reload** the services in it. A *memory.max* or
    *memory.high* below what the slice's running services use is not
    written, with a warning, until a start finds them using less or gone. A line for a slice the
    service is not in is ignored with a warning, as are all of them in a
    service with a **cgroup**; one the kernel refuses is logged and the
    service starts without it. The limits of a systemd unit's **Slice=**
    become this (see **slinit**(8)). **slinitctl show** lists them as
    *SliceSetting*.

A value taken out of the description is lifted at the next start also
when the cgroup outlived the stop (since 4.22.0): the kernel's default is
written over it. Not for a **cgroup-setting** file none of the settings
above writes, whose default slinit does not know.

### PSI pressure watches (Linux ≥ 5.13)

Reactive resource events rather than static limits: slinit arms a
kernel PSI trigger on the cgroup's `memory.pressure`, `cpu.pressure`
or `io.pressure` file and emits a pressure service event each time
the kernel signals it, while the service is STARTED. **slinit-monitor**(8)
does not name these events yet (it prints them as `unknown(N)`).
Requires cgroup v2 and a cgroup (**cgroup**, **slice**, or the
daemon's **\--cgroup-path**).

**memory-pressure-watch**=*yes*|*no*, **cpu-pressure-watch**=*yes*|*no*,
**io-pressure-watch**=*yes*|*no*
:   Arm the pressure watcher for the given controller. Default *no*.
    Watchers are per-service; a single service may arm all three.

**memory-pressure-threshold**=*duration*, **cpu-pressure-threshold**=*duration*,
**io-pressure-threshold**=*duration*
:   Stall time within a fixed 2-second window at which the event
    fires, as a duration with a unit (*150ms*); a bare number is a
    parse error. Default *200ms*, clamped to 500us..2s. slinit writes
    the kernel trigger `some <threshold> 2s`; the kernel signals at
    most once per window, and each signal is one event — there are
    no separate high/low events.

Example — page a scaler when memory pressure spikes for a workload:

    cgroup                    = /sys/fs/cgroup/workload
    memory-pressure-watch     = yes
    memory-pressure-threshold = 200ms

**memory-pressure-export**=*auto*|*yes*|*no*|*skip* (since 4.7.0)

**cpu-pressure-export**=*auto*|*yes*|*no*|*skip* (since 4.7.0)

**io-pressure-export**=*auto*|*yes*|*no*|*skip* (since 4.7.0)
:   systemd's **MemoryPressureWatch=**, **CPUPressureWatch=** and
    **IOPressureWatch=**: the service watches its own pressure rather
    than slinit watching it. slinit tells it how through two variables,
    as systemd does: *$MEMORY_PRESSURE_WATCH* is the path of the
    cgroup's *memory.pressure* file, and *$MEMORY_PRESSURE_WRITE* the
    trigger to write into it, base64-encoded (`some <threshold> 2000000`
    and a NUL, in microseconds); *CPU_* and *IO_* likewise.
    **sd_event_add_memory_pressure**(3) and GLib's **GMemoryMonitor**
    read them, so such a service sheds caches under pressure with no
    configuration of its own. The file is handed to the service's
    **run-as** user (mode 0644) so it can write the trigger, and stays
    writable under **protect-control-groups**, which makes the rest of
    the tree read-only.

    *yes* exports the pair; *no* sets *$MEMORY_PRESSURE_WATCH* to
    */dev/null*, telling the service not to watch; *skip* sets neither.
    *auto*, the default, exports memory for every service with a cgroup
    of its own (systemd accounts memory for every unit), and cpu or io
    only when the service sets a value of theirs (**cgroup-cpu-weight**,
    **cgroup-cpu-max**, **startup-cpu-weight**; **cgroup-io-weight**,
    the per-device io settings, **startup-io-weight**). That is slinit's
    rule, not systemd's **MemoryAccounting=**/**IOAccounting=**, which
    slinit has no use for: a unit converted with *IOAccounting=yes* and
    no io value gets no io pair under *auto*; write *yes* for it.

    The pair needs a cgroup that is the service's alone (**slice**, or
    a **cgroup** of its own): not the daemon's shared
    **\--cgroup-path**, the root, a *.slice* directory, or a cgroup that
    holds the default one or a loaded service's. Their pressure is not
    the service's, and their files stay root's: *yes* exports nothing
    there. A service loaded later into the cgroup is not seen. Nothing is exported either when the
    kernel accounts no pressure (*psi=0*), or when the file cannot be
    handed to the service's user. Each variable stands alone, as in
    systemd: one the service's own environment sets is left as it set
    it, and one **unset-environment** names is not set.

    The threshold is the matching **memory-pressure-threshold** (and
    **cpu-**, **io-**) above, default *200ms*, clamped to 1us..2s here;
    **memory-pressure-watch** need not be on for it. The two can be used
    together: slinit's event for a monitor, the variables for the
    service.

        slice                     = system.slice
        memory-pressure-export    = yes
        memory-pressure-threshold = 100ms

### Managed OOM kills (systemd-oomd's ManagedOOM*=)

slinit's PID 1 does what **systemd-oomd**(8) does for a unit with
**ManagedOOMMemoryPressure=kill** or **ManagedOOMSwap=kill**, without a
daemon of its own: it watches the memory pressure of the service's
cgroup, and the system's memory and swap use, and SIGKILLs the
service's cgroup when they stay too high. The kernel's OOM killer acts
only once memory is gone; this acts while the system is still thrashing.
**oom-policy** above is about the kernel's kills; the two can be used
together.

One monitor serves every service, sampling once a second while at least
one monitored service is STARTED. A service is put under it when it
starts, with its settings as they are then (a reload applies them at
the next start), and taken off when it begins to stop.

The kill writes *1* to the cgroup's **cgroup.kill** (Linux ≥ 5.14), which
SIGKILLs every process in the subtree at once; on an older kernel, the
pids listed in its **cgroup.procs** files are SIGKILLed, in up to ten
rounds until none are left. It is logged as a warning with the measured
values, and **slinitctl show** reports it as **ManagedOOMKills** (the
count since the service was loaded), **ManagedOOMLastKillTimestamp**
and **ManagedOOMLastKillReason**; **slinitctl status** prints it as an
*OOM:* line. The service then stops as for any process killed by
SIGKILL (**StopReason**=*terminated*, signal *KILL*), and its **restart**
policy applies: *on-failure* and *yes* restart it. Each started instance
is killed at most once.

The monitor reads and kills the service's cgroup, which must therefore
be the service's alone: a *kill* needs **slice** (the service gets
*slice*/<service>) or a **cgroup** of its own. A service without one is
refused at load, as is one whose **cgroup** is the root, a *.slice*
directory, the daemon's shared **\--cgroup-path** or a cgroup that
holds another loaded service's. A service loaded later into the cgroup
is caught when the monitored one next starts, and that start is then
not monitored (logged as an error). Requires cgroup v2 and a kernel
with PSI (*psi=1*) for the memory pressure, and the memory controller
with swap accounting for the swap kill.

**managed-oom-memory-pressure**=*auto*|*kill* (since 4.14.0)
:   *kill* watches the *full avg10* figure of the cgroup's
    **memory.pressure**: the share of the last ten seconds in which
    every task of the cgroup was stalled waiting for memory. When it
    is above **managed-oom-memory-pressure-limit** for
    **managed-oom-memory-pressure-duration**, the cgroup is killed.
    *auto*, the default, watches nothing (in systemd, *auto* leaves the
    decision to an ancestor slice set to *kill*; slinit has no such
    slices). At most one service is killed per second for pressure,
    and after a pressure kill none is for 15 seconds, as systemd-oomd
    waits for the lagging averages to come down.

**managed-oom-memory-pressure-limit**=*percent* (since 4.14.0)
:   The limit, as a percentage from *0%* to *100%* with at most two
    decimals (*60%*, *12.5%*, *33.33%*); the *%* is required. *0%* is
    the default, as in systemd: *60%*, oomd.conf's
    **DefaultMemoryPressureLimit=**. The pressure must be above the
    limit, so *100%* never fires.

**managed-oom-memory-pressure-duration**=*duration* (since 4.14.0)
:   How long the pressure must stay above the limit, as a duration
    with a unit (*30s*, *1m30s*), at least *1s*. Default *30s*,
    oomd.conf's **DefaultMemoryPressureDurationSec=**. A sample at or
    below the limit starts the count again.

**managed-oom-swap**=*auto*|*kill* (since 4.14.0)
:   *kill* makes the service a candidate for the swap kill. When both
    the available memory and the free swap of the system
    (*/proc/meminfo*) are below 10% of their totals — oomd.conf's
    **SwapUsedLimit=**, fixed at *90%* used in slinit — the candidate
    using the most swap (its cgroup's **memory.swap.current**) is
    killed, one per second, among those using more than 5% of the
    swap there is. A system without swap never triggers it. *auto*,
    the default, is not a candidate.

**managed-oom-preference**=*none*|*avoid*|*omit* (since 4.14.0)
:   *avoid* puts the service after every *none* candidate for the swap
    kill: it is killed only when no other qualifies. *omit* means the
    monitor never kills it, for pressure or swap. *none* is the
    default. A pressure kill has the service as its only candidate,
    so *avoid* does not change it.

What systemd-oomd does that this does not: it picks the cgroup to kill
among the descendants of a monitored slice by their reclaim rate, and
skips a pressure kill when there was no reclaim in the last 30
seconds; slinit kills the monitored service's cgroup. **OOMRules=**
(oomd's rulesets) has no counterpart. A systemd unit's **ManagedOOM*=**
settings are translated to the directives above; a *kill* in a unit
without **Slice=** is dropped with a warning, since the service would
have no cgroup of its own.

    slice                                = system.slice
    managed-oom-memory-pressure          = kill
    managed-oom-memory-pressure-limit    = 50%
    managed-oom-memory-pressure-duration = 20s
    managed-oom-swap                     = kill
    restart                              = on-failure

## RESOURCE LIMITS

**rlimit-nofile**=*spec*, **rlimit-core**=*spec*,
**rlimit-data**=*spec*, **rlimit-as**=*spec* (alias **rlimit-addrspace**)
:   Each *spec* is *soft*[:*hard*]. The literal `unlimited` is also
    accepted.

**rlimit-memlock**=*spec* (since 3.9.0)
:   **RLIMIT_MEMLOCK**: how many bytes of memory the service may lock,
    with **mlock**(2), **mlockall**(2), or a DMA mapping such as a
    DPDK application makes through VFIO. Same *spec* as above. A
    service that runs as root has **CAP_IPC_LOCK** and is not bound by
    it; one that runs as another user is.

    **mlockall** raises this limit to `unlimited` on its own. Set both,
    and **rlimit-memlock** wins: the runner then leaves the limit as
    configured, so a lock bigger than it fails and the service does not
    start.

    A systemd unit's **LimitMEMLOCK=** maps to it, with systemd's
    `infinity` and its base-1024 suffixes (`64M`) translated.

**rlimit-nproc**=*spec* (since 4.1.0)
**rlimit-cpu**=*spec* (since 4.1.0)
**rlimit-fsize**=*spec* (since 4.1.0)
**rlimit-stack**=*spec* (since 4.1.0)
**rlimit-rss**=*spec* (since 4.1.0)
**rlimit-locks**=*spec* (since 4.1.0)
**rlimit-sigpending**=*spec* (since 4.1.0)
**rlimit-msgqueue**=*spec* (since 4.1.0)
**rlimit-nice**=*spec* (since 4.1.0)
**rlimit-rtprio**=*spec* (since 4.1.0)
**rlimit-rttime**=*spec* (since 4.1.0)
:   The other resource limits of **setrlimit**(2), with the same *spec*
    as above, in the kernel's own unit: a count for **nproc** (processes
    of the service's user), **locks**, **sigpending** and **rtprio**;
    bytes for **fsize**, **stack**, **rss** and **msgqueue**; seconds of
    CPU time for **cpu**; microseconds for **rttime**; and for **nice**
    the raw value, 20 minus the lowest nice level the service may set
    (`20` allows nice 0, `40` allows -20). A soft limit above the hard
    one is a load error. **rlimit-nproc** counts every process of the
    user, not only the service's: `rlimit-nproc = 1` is a service that
    cannot fork, as long as its user runs nothing else. **rlimit-stack**
    mostly had no effect before 4.21.0: check a small value, which now
    counts. The kernel also takes at most a quarter of it, but never less
    than 128 KiB, for the arguments and the environment together.

    A systemd unit's **Limit*NAME*=** maps to the matching setting, with
    systemd's units translated: sizes with base-1024 suffixes, a time
    span for **LimitCPU=** (rounded up to whole seconds) and
    **LimitRTTIME=** (a bare number is microseconds), and **LimitNICE=**
    as a nice level (`-5`, `+5`) or, unsigned, the raw value.

**nice**=*-20..19*
:   Process scheduling niceness.

**oom-score-adj**=*-1000..1000*
:   Linux OOM-killer adjustment.

**umask**=*octal*
:   File-creation mask for the service process, in octal (`000`..`777`,
    e.g. `027` or `0077`). When unset the service inherits slinit's own
    umask (set via the `--umask` daemon flag, default `0022`).

**ioprio**=*spec*
:   Linux I/O priority, e.g. `realtime:4`.

**cpu-affinity**=*list*
:   CPU affinity, e.g. `0-3` or `0,2,4`.

## REAL-TIME SCHEDULING (telco / 5G data plane)

slinit can configure the kernel scheduler for jitter-sensitive
workloads via **sched_setattr**(2). The scheduler primitives below
require **CAP_SYS_NICE** (or a sufficient **RLIMIT_RTPRIO** /
**RLIMIT_NICE**) at start time; without them the post-fork attr step
fails best-effort and the service starts with the default policy.

A runaway RT task can starve the scheduler. **sched-reset-on-fork**
defaults to *yes* so any **fork**(2) the service issues drops back to
**SCHED_OTHER** — a build script or shell exec'd by an RT service
will not inherit FIFO priority.

**sched-policy**=*fifo*|*rr*|*deadline*|*batch*|*idle*|*other*
:   Kernel scheduling policy. *fifo* and *rr* are the classic real-time
    classes (priority 1-99); *deadline* (Linux 3.14+) is bandwidth-
    reservation EDF. *batch* / *idle* are throughput-friendly variants
    of OTHER. Aliases: *realtime* → *fifo*, *normal* → *other*. Unset
    means "inherit slinit's policy", and so does *other*: selecting
    it changes nothing (and **sched-reset-on-fork** is not applied
    with it).

**sched-priority**=*1..99*
:   Static priority for **SCHED_FIFO** / **SCHED_RR**. Required when
    those policies are selected; rejected for any other policy.

**sched-runtime**=*duration*, **sched-deadline**=*duration*, **sched-period**=*duration*
:   **SCHED_DEADLINE** parameters. All three are required and must
    satisfy *runtime* ≤ *deadline* ≤ *period*. Accept Go duration
    strings (*500us*, *5ms*) or bare nanosecond integers. The kernel
    runs admission control: a deadline reservation that does not fit
    the system's available bandwidth is rejected at start time.

**sched-reset-on-fork**=*yes*|*no*
:   Set **SCHED_FLAG_RESET_ON_FORK** so children fork()ed by the
    service drop to **SCHED_OTHER**. Default *yes*, also for a systemd
    unit without **CPUSchedulingResetOnFork=**, where systemd's is *no*;
    a *no* in the unit is kept (since 4.24.0; before, it was lost).
    Under *deadline* the kernel lets a process without the flag
    neither **fork**(2) nor start a thread (*EAGAIN*). Only set *no* if
    you have a specific reason — e.g. a service that uses worker
    threads via a privileged thread pool you want to keep at RT
    priority. Note: Linux applies the reset *only across fork*, not
    across **execve**(2). With **namespace-user** or
    **private-users** a deadline service keeps the flag also with *no*: the
    kernel lets only the initial user namespace take it off, and the
    service's output says so.

Example — a low-jitter mediation service pinned to CPU 3 with
**SCHED_FIFO/80**:

```
type        = process
command     = /usr/bin/mediator
cpu-affinity = 3
sched-policy   = fifo
sched-priority = 80
```

Example — a 200µs-out-of-every-1ms reservation via **SCHED_DEADLINE**:

```
type           = process
command        = /usr/bin/rt-loop
sched-policy   = deadline
sched-runtime  = 200us
sched-deadline = 800us
sched-period   = 1ms
```

## MEMORY LOCKING & NUMA PLACEMENT

These two settings address the second pillar of jitter elimination
(after **REAL-TIME SCHEDULING**): keeping the service's working set
resident and on the right NUMA node. Both are applied by an exec
helper (**slinit-runner**) that slinit transparently prepends to the
service command — the running process is the real binary, not the
helper, so signals and PIDs match what slinitctl reports.

See **WHEN slinit-runner IS MISSING** below for where the runner is
looked up; without it these two settings are skipped with a console
message and the service still starts.

**mlockall**=*current*|*future*|*both*|*onfault*|*no*
:   Lock the service's pages in RAM via **mlockall**(2). *current*
    locks already-mapped pages, *future* locks every page mapped after
    the call, *both* combines them. *onfault* (Linux 4.4+) defers the
    lock until the page is faulted in. Comma- or `+`-separated
    combinations are accepted (`current+future+onfault`). *yes* is an
    alias for *both*; spaces also separate flags; *no*/*off* disable.

    Memory locks do not survive **execve**(2), and nothing locks
    another process's memory, so the call has to be made inside the
    service: **slinit-runner**(8) preloads *libslinit-mlock.so*
    (**LD_PRELOAD**), whose constructor calls **mlockall**(2) with these
    flags before the program's *main*. The lock follows the service's
    main process through further execs (`sh -c '... exec daemon'` ends
    with the daemon locked); processes the service forks are not
    locked. The runner also raises **RLIMIT_MEMLOCK** to unlimited, so
    the service may lock more memory itself.

    The preload only works for a dynamically linked program, so the
    start is refused — rather than the service running unlocked — when
    the library is missing (it is looked for beside the runner, in
    *\<prefix\>/lib/slinit/*, then */usr/lib/slinit*,
    */usr/local/lib/slinit* and */lib/slinit*), is writable by anyone
    but root, is hidden by the service's sandbox, or when *command* is
    statically linked, of a different architecture than the library,
    setuid/setgid, or carries file capabilities. A failing
    **mlockall**(2) call ends the service's process with exit status
    127. A static binary the service execs *later* cannot be checked
    and simply runs unlocked.

    *libslinit-mlock.so* is the one piece of C in slinit, and it is C
    because of what this setting asks for rather than for historical
    reasons. The library runs **inside the service's own process**, so
    whatever it is written in is loaded there too. Built as a Go shared
    library it would carry the Go runtime: measured against the C build,
    a do-nothing Go equivalent is 1.9 MB rather than 17 kB, and
    preloading it takes a trivial process from 2.8 MB of address space
    and one thread to 78 MB and two.
    **mlockall**(2) would then lock all of that into RAM, in every
    service using this setting, and the garbage collector's thread would
    run inside a process that **cpu-affinity**, **numa-mempolicy** and
    **sched-policy** exist to keep quiet — so a Go rewrite would not
    merely be larger, it would work against the directive it
    implements, and against **numa-mempolicy** shipped beside it. The
    C file uses no stdio and parses its own integers so that one build
    loads under any version of the libc it was built against.

**numa-mempolicy**=*bind*|*preferred*|*preferred-many*|*interleave*|*weighted-interleave*|*local*|*default*
:   NUMA memory-allocation policy applied via **set_mempolicy**(2).
    *bind* hard-restricts allocation to **numa-nodes**; *preferred*
    tries those nodes first but allows fallback; *interleave*
    round-robins across them; *local* allocates from whatever node the
    thread is running on at allocation time; *default* clears any
    inherited policy.
    *preferred-many* is *preferred* over a set of nodes rather than one
    (since Linux 5.15), and *weighted-interleave* interleaves in
    proportion to the per-node weights in the kernel's
    *weighted_interleave* sysfs files rather than evenly (since Linux
    6.9) — the weights are the kernel's, so there is nothing to set
    here beyond the node list. (since 3.2.2)
    Every mode except *local*, *default* and *preferred* requires
    **numa-nodes**; *preferred* without them (since 4.24.0) prefers the
    node the thread is running on.

**numa-nodes**=*list*
:   Comma- or hyphen-spec like *0-3* or *0,2,4*. Required for every
    mempolicy except *preferred*, which can do without, and *local* and
    *default*, which reject it.

Example — a 5G mediation service pinned to NUMA node 0, locking all
its pages:

```
type           = process
command        = /usr/bin/mediator
cpu-affinity   = 0-3
numa-mempolicy = bind
numa-nodes     = 0
mlockall       = current+future
```

## CAPABILITIES & SANDBOXING

**capabilities**=*caps*
:   Comma- or space-separated capabilities (with or without the
    *cap_* prefix, or numeric; e.g. `cap_net_bind_service,cap_chown`)
    raised into the inheritable and ambient sets, so a **run-as**
    service keeps them across exec. Nothing is dropped: a service
    running as root keeps its full set — use
    **capability-bounding-set** to remove capabilities.

    For this setting, **capability-bounding-set** and **securebits**,
    an unknown name is a load error naming the setting, and **+=**
    appends to the list.

**capability-bounding-set**=*caps*
:   Comma- or space-separated positive list of capability names (same
    forms as **capabilities**) retained in the
    bounding set (`CapBnd`). All other capabilities are dropped via
    `PR_CAPBSET_DROP` in **slinit-runner**(8) before `execve`,
    permanently — the process cannot re-acquire them for the rest of
    its lifetime. Use this to strip capabilities the service must
    never gain, even transitively via setuid execs it later performs.
    Systemd-style `~` drop prefix is not supported; the list is
    interpreted positively (only the listed caps survive).

    *none*, as the whole value, is the empty set: every capability
    is dropped, as systemd's empty **CapabilityBoundingSet=** does.
    **+=** after *none* adds to the empty set (only what it names is
    kept); *none* cannot be added to a list, nor share a value with a
    capability name — both are load errors. An empty value is not the
    empty set: it is the directive left out, and nothing is dropped.
    An ambient capability (**capabilities**) outside the bounding set,
    empty or not, is not passed on to the service, and a warning in its
    output names it, as does **slinit-check**(8) and the log when the
    service is loaded; as in systemd (since 4.24.0; since 4.22.0
    without **run-as**; before, the start failed with **run-as**, and
    without it the service kept the capability). What slinit itself has in its inheritable set, as in some
    containers, is limited to the bounding set too. The capabilities
    that **private-devices**, **protect-kernel-modules**,
    **protect-kernel-logs** and **protect-clock** take out of the bounding
    set are treated the same way.

**securebits**=*bits*
:   Comma- or space-separated securebit names (*noroot*,
    *no-setuid-fixup*, *keep-caps*, *no-cap-ambient-raise*,
    *exec-restrict-file*, *exec-deny-interactive*, each with a
    *-locked* variant); no bitmask.
    The last two come from the kernel's **AT_EXECVE_CHECK** work:
    *exec-restrict-file* refuses to execute a file the caller could not
    have executed directly, and *exec-deny-interactive* refuses
    interactive interpretation of a script. A kernel that does not know
    a bit rejects the whole **PR_SET_SECUREBITS** call, so an
    unsupported name shows up as a start failure rather than as
    silently absent enforcement. (since 3.2.2)
    Applied by **slinit-runner**(8) with **PR_SET_SECUREBITS** just
    before exec, after the **run-as** drop. Without the runner the
    service does not start.

**apparmor-load**=*path*
:   Absolute path to an AppArmor profile loaded with
    `apparmor_parser -r` *before* the service starts (so a service may
    ship its own profile). The load runs in the slinit process; if it
    fails the service start fails — a security control never silently
    degrades to unconfined. `apparmor_parser` is looked up on `PATH`
    then `/sbin/apparmor_parser`.

**apparmor-switch**=*profile*
:   Name of an AppArmor profile the service transitions into on exec
    (equivalent to libapparmor's `aa_change_onexec`). It is applied by
    **slinit-runner**, which writes `exec` *profile* to
    `/proc/self/attr/exec` immediately before `execve` — the kernel
    binds the transition to the task that performs the exec, which is
    why a parent-side apply is impossible. Requires the AppArmor LSM to
    be active; if it is not, the start fails (fail closed). Combine
    with **apparmor-load** to both ship and enter a profile.

**selinux-context**=*context*
:   SELinux security context the service transitions into on the
    upcoming exec (e.g. *system_u:system_r:my_service_t:s0*). The
    runner writes the context to `/proc/self/attr/exec` right before
    `execve`, so the kernel schedules the domain transition for that
    exec call. Fails closed if `/sys/fs/selinux` is absent (LSM not
    active) — a silent write on a non-SELinux system would leave the
    service unconfined, exactly the outcome the operator asked to
    prevent. Mirror of **apparmor-switch** for SELinux hosts.

**smack-process-label**=*label*
:   SMACK label applied to the calling task via
    `/proc/self/attr/current`. Unlike SELinux and AppArmor, SMACK
    changes the label immediately (no exec-transition) but the label
    survives `execve` and applies to the service. Runs BEFORE the
    SELinux/AppArmor transitions so those carry the SMACK label as
    starting state on kernels with LSM stacking (kernel 4.16+). Fails
    closed if `/sys/fs/smackfs` is absent.

**debug**=*bool*
:   Developer aid. When `yes`, the service is wrapped with
    **slinit-runner**, which raises `SIGSTOP` on itself after the
    memory, sandbox and seccomp setup. Attach a debugger to that PID
    (`gdb -p`), set breakpoints, then resume it with `kill -CONT`
    *pid*; the runner then narrows the bounding set, drops to
    **run-as**, sets no-new-privs, applies any SMACK/SELinux/AppArmor
    label and exec's the real command, so the debugger lands in the service from its
    first instruction. Off by default.

**options**=*flag* [*flag*...]
:   Space-separated boolean flags. Recognised:

    * **runs-on-console** — service owns the console (only one such service may run).
    * **starts-on-console** — service borrows the console while starting.
    * **shares-console** — does not block other console services.
    * **start-interruptible** — slinitctl stop may interrupt startup.
    * **skippable** — failure does not propagate to dependents.
    * **signal-process-only** — signal only the main PID, not the process group.
    * **always-chain** — apply **chain-to** whenever the service stops, dropping all three of its conditions (see **chain-to**); the only way a **scripted** service can chain.
    * **kill-all-on-stop** — deliver the stop signal (and any later
      escalation) to every process in the service's cgroup, not just
      the main process. What is left there once the main process, or a
      *bgprocess* service's daemon, has ended gets **SIGKILL** at once;
      with **remain-after-exit** the stop ends it.
    * **unmask-intr** — unblock SIGINT before exec.
    * **starts-rwfs** — this service marks the read-write filesystem as ready (boot bootstrap).
    * **starts-log** — this service marks the system logger as ready.
    * **stops-last** — at shutdown, keep this service, and what it
      **depends-on**, running until every other service has stopped,
      then stop it (since 3.22.0). Meant for the log daemon: a service
      nothing depends on is otherwise stopped among the first, and what
      the rest log on their way down is never persisted. Only a whole
      shutdown waits; **slinitctl stop** stops it at once. A service
      that will not stop holds it, until the shutdown's emergency
      timeout. A slinit extension; dinit has no equivalent.
    * **pass-cs-fd** — pass the slinit control-socket fd to the child via *SLINIT_CS_FD* (and *DINIT_CS_FD*).
    * **no-new-privs** — set the `no_new_privs` prctl bit on the child.

**load-options**=*flag*...
:   Loader-time flags:

    * **export-passwd-vars** — export *USER*, *HOME*, *SHELL*, *LOGNAME* derived from **run-as**.
      When the user does not exist at load, or the user database does not
      answer, they are looked up
      again at the next start (since 4.23.0), which goes on without them,
      with a warning in the log, if there is still no answer. Until that
      start a service that is running, and what smooth recovery launches,
      has those it had, or none.
    * **export-service-name** — export *SERVICE* (legacy alias for *SLINIT_SERVICENAME*).
    * **sub-vars** — variable substitution in command args (always on; accepted for parity).

## SOCKET ACTIVATION

**socket-listen**=*path*|*tcp*[*4*|*6*]**:**\ *host*:*port*|*udp*[*4*|*6*]**:**\ *host*:*port*
:   Listen on *path* (Unix socket) or, with a *tcp:* / *udp:* prefix, on
    a host and port — e.g. *tcp:0.0.0.0:8080*, *udp6:[::1]:9000*.
    *tcp:* and *udp:* with a wildcard address, *0.0.0.0* or *[::]*, take
    IPv4 and IPv6 connections alike; *tcp4:* / *udp4:* take only IPv4,
    *tcp6:* / *udp6:* only IPv6, and the two together can share a port.
    *host* may be a name and *port* a service name (*tcp:localhost:http*;
    systemd's **ListenStream=** takes addresses only). They are looked up at
    each start that opens the socket, for at most 30 seconds, the service
    **STARTING** meanwhile and other services unaffected (since 4.23.0;
    before, all of slinit waited for the answer), and the first address is
    used, an IPv4 one if there is any. A name that needs DNS fails the start
    while the network is down: use an address for a service of the boot. The
    listening fd is passed to the service via the **LISTEN_FDS** /
    **LISTEN_PID** convention, and on a kernel with pidfs
    **LISTEN_PIDFDID** too (since 4.6.0, as systemd 258 sets it: the
    service's pidfd inode id, which a pid namespace or a reused pid cannot
    repeat; **sd_listen_fds**(3) checks it when set). Only a service of
    **type** = *process* gets sockets; on another type the setting is
    ignored, with a warning (since 4.22.0). Use `+=` for
    multiple sockets, which yields *LISTEN_FDS=N* in declaration order.
    A `=` replaces what came before it, and with an empty value clears
    the list (a drop-in uses that to start it over); the first socket
    named, by `=` or by `+=`, is the primary one, and an empty `+=`
    adds nothing.
    (since 4.15.0) The directory of a socket or FIFO *path* (and of a
    **socket-symlinks** link) is resolved, made, and a stale socket in
    it removed without following a symbolic link owned by a user other
    than root (or a user instance's own user), or one pointing out of
    such a user's directory, so a service user cannot have root remove
    and replace a socket of the same name elsewhere; such a link fails
    the start with an error naming it. After the bind, the start also
    fails, the socket closed and nothing removed or given a mode or
    owner, unless the file at *path* is the one the socket was bound to
    (as the kernel's unix_diag reports it; without it, or where its
    device is not the file's, as on btrfs subvolumes and an overlay
    over several filesystems, owned by slinit's user) and has a single
    link: a directory on the path
    replaced by a link during the bind. The socket then left in that
    link's target is not removed, as reaching it means following the
    link; remove it by hand.

    Four more forms open the other kinds of socket systemd's
    **ListenStream=@**, **ListenDatagram=**, **ListenSequentialPacket=**
    and **ListenFIFO=** do (since 4.15.0); a *path* alone stays a Unix
    stream socket:

    - **unix:@**name: an abstract Unix stream socket.
    - **unixgram:**path or **unixgram:@**name: a Unix datagram socket, by
      path or abstract.
    - **unixpacket:**path or **unixpacket:@**name: a Unix sequenced-packet
      socket (**SOCK_SEQPACKET**), which listens and accepts like a stream
      socket.
    - **fifo:**path: a FIFO, made with **socket-permissions** (*0600*
      without it, as a socket in a path gets; **slinit-systemd-convert**
      writes systemd's *0666* for a **ListenFIFO=** unit without
      **SocketMode=**) if it is not there, opened read-write and
      non-blocking without following a symlink, as systemd's
      **ListenFIFO=** does, and refused unless it is a FIFO. A FIFO
      that is already there is used only if it has the owner and mode a
      new one would have (the process's own uid and gid, or
      **socket-uid** and **socket-gid** where set, and the mode above),
      as systemd checks; any other is refused with an error naming
      what differs, and is not chmod'ed or chown'ed, so a user cannot
      put a FIFO of their own where the service listens. The FIFO is left
      in place when the service stops and found right again at the next
      start. (systemd, which checks against its own uid, refuses its own
      FIFO after a stop when **SocketUser=** is set, unless
      **RemoveOnStop=** is.) **socket-uid** and **socket-gid** are
      applied to a FIFO this start made; the socket options
      (**socket-pass-credentials** and the rest) do not.

    Two more open what systemd's **ListenNetlink=** and **ListenSpecial=**
    do (since 4.15.0):

    - **netlink:**family [*group*]: a raw netlink socket (**SOCK_RAW**)
      of *family*, bound to the multicast *group* bitmask (*0* when left
      out), e.g. *netlink:kobject-uevent 1* for the kernel's uevents.
      *family* is one of systemd's names (*route*, *firewall*,
      *inet-diag*, *nflog*, *xfrm*, *selinux*, *iscsi*, *audit*,
      *fib-lookup*, *connector*, *netfilter*, *ip6-fw*, *dnrtmsg*,
      *kobject-uevent*, *generic*, *scsitransport*, *ecryptfs*, *rdma*)
      or a number; *group*, and *family* by number, are read as systemd
      reads them: decimal, *0x* hexadecimal, *0o* or a leading *0*
      octal (*010* is 8), *0b* binary, an optional *+*, never negative. The socket options apply
      to it as in systemd (**socket-pass-packet-info** as
      **NETLINK_PKTINFO**; **socket-backlog** has nothing to do).
      **slinitctl show** lists it in *SocketPaths*, which separates the
      listeners with spaces, as *netlink:family:group*; that spelling
      is not taken here.
    - **special:**path: a regular file or a character device (a file in
      */proc*, */sys* or */dev*), opened read-only, non-blocking and
      without following a symlink in the last component, and refused
      unless the descriptor opened is one of those two kinds, as
      systemd's **ListenSpecial=** is. **special-rw:**path opens it
      read-write, as **Writable=yes** does; (since 4.15.0) not through
      a symbolic link a user other than root could have planted on
      *path*, as for **logfile**. *path* must be absolute and
      have no *..* component (a load error; systemd ignores such a
      path); repeated and trailing slashes are dropped, as systemd
      drops them.
      Nothing is created or removed, and **socket-permissions**,
      **socket-uid**, **socket-gid** and the socket options do not apply.

    With **socket-activation** = *on-demand*, a netlink socket or a
    special file launches the service when it becomes readable, and is
    not watched while the process runs, as systemd stops watching while
    the service runs: a regular file, which is always readable, starts
    the service once, and again only after the process has exited. When
    the launch limit described under **socket-activation** is reached
    with processes that exited 0, the service fails, as systemd fails
    the socket (*trigger-limit-hit*), and the log names the listener:
    unlike a stream or datagram socket's client, which may be served by
    a later launch, what such a process leaves unread stays readable,
    and holding the launches back would repeat them for ever.

    A socket in a path gets **socket-permissions**, **socket-uid** and
    **socket-gid** like a stream socket, and its file is removed when the
    service stops. **An abstract socket lives in no file system, so it has
    no mode or owner and no file to remove:** those directives do not apply
    to it, and any process in the network namespace may connect, as with
    systemd's. Where one of them is set and would have kept other users
    out (a mode without write for others), loading the service warns,
    naming the abstract listeners when there are others they apply to,
    and **slinit-check** shows it; systemd says nothing. The name after
    the *@* is at most 107 bytes. *unixgram:*,
    *fifo:*, *netlink:* and *special:* cannot be used with
    **socket-accept**.

**socket-fdname**=*name* (since 4.14.0)
:   Name the listening sockets in **LISTEN_FDNAMES**, which
    **sd_listen_fds_with_names**(3) reads, so a service passed several
    sockets can tell them apart by name rather than by position. This is
    systemd's **FileDescriptorName=**. One value names every
    **socket-listen**; with `+=`, give one name per **socket-listen**, in
    the same order (any other count is a load error). An empty `=` clears
    the names. A name is 1 to 255 printable ASCII characters other than
    *:*, as systemd requires.

    **LISTEN_FDNAMES** lists one name per passed descriptor, in fd
    order: the fd store's descriptors first (see
    **file-descriptor-store-max**), then the **socket-listen** sockets,
    then the **open-file** entries. A socket without a name is an empty
    field there. Without **socket-fdname**, a service passed only
    sockets gets no **LISTEN_FDNAMES** at all, as before. A systemd
    socket unit read with its service names its sockets after itself
    (*foo.socket*) unless **FileDescriptorName=** says otherwise, as
    systemd does. Ignored with **socket-accept**, whose instances get
    their connection on stdio and no **LISTEN_FDNAMES**.

**socket-pass-credentials**=*yes*|*no* (since 4.14.0)
:   Set **SO_PASSCRED** on the listeners, so the service receives each
    sender's credentials (**SCM_CREDENTIALS**) with its messages:
    systemd's **PassCredentials=**. Default *no*.

**socket-pass-security**=*yes*|*no* (since 4.14.0)
:   Set **SO_PASSSEC** on the listeners, so the service receives the
    sender's security context (**SCM_SECURITY**) with its messages:
    systemd's **PassSecurity=**. Default *no*.

**socket-pass-packet-info**=*yes*|*no* (since 4.14.0)
:   Set **IP_PKTINFO** on IPv4 listeners and **IPV6_RECVPKTINFO** on
    IPv6 ones, so a datagram service learns the address and interface
    each packet arrived on: systemd's **PassPacketInfo=**; on a
    *netlink:* listener **NETLINK_PKTINFO** (since 4.15.0). A Unix
    listener has no packet information; the option is skipped there.
    Default *no*.

**socket-keepalive**=*yes*|*no* (since 4.14.0)
:   Set **SO_KEEPALIVE** on the listeners, which the connections
    accepted from them inherit: TCP then probes an idle peer (after
    *net.ipv4.tcp_keepalive_time*, two hours by default). systemd's
    **KeepAlive=**. Default *no*.

**socket-receive-buffer**=*size* (since 4.14.0)
:   Set **SO_RCVBUF** on the listeners, systemd's **ReceiveBuffer=**.
    *size* is in bytes, or with a *K*, *M*, *G* or *T* suffix (base
    1024); at most 2147483647, and *0* leaves the kernel's default. As
    systemd does, slinit sets the plain option first, which the kernel
    caps at *net.core.rmem_max*, and **SO_RCVBUFFORCE** when the kernel
    did not grant the size, which goes past the cap for a manager with
    **CAP_NET_ADMIN** (the system manager; not a user instance).

**socket-send-buffer**=*size* (since 4.14.0)
:   Set **SO_SNDBUF** on the listeners, systemd's **SendBuffer=**, as
    **socket-receive-buffer** sets **SO_RCVBUF** (the cap is
    *net.core.wmem_max*, the forcing option **SO_SNDBUFFORCE**).

**socket-backlog**=*N* (since 4.14.0)
:   The **listen**(2) backlog of the stream listeners (*tcp:* and Unix
    sockets): how many connections the kernel queues before the service
    accepts them. systemd's **Backlog=**. *N* is 1 to 2147483647, and
    the kernel caps it at *net.core.somaxconn*. Without it the backlog
    is *net.core.somaxconn* itself; systemd's default is **SOMAXCONN**
    (4096), which differs only on a host that raised somaxconn past
    that. A *udp:* listener has no backlog and is left alone.

**socket-priority**=*N* (since 4.22.0)
:   Set **SO_PRIORITY** on the listeners, the priority of what is sent
    from them: systemd's **Priority=**. *N* is 0 to 2147483647; a value
    above 6 needs **CAP_NET_ADMIN**.

**socket-timestamping**=*off*|*us*|*ns* (since 4.22.0)
:   Set **SO_TIMESTAMP** (*us*) or **SO_TIMESTAMPNS** (*ns*) on the
    listeners, so the service receives the time each message arrived with
    it: systemd's **Timestamping=**. Default *off*.

**socket-free-bind**=*yes*|*no* (since 4.25.0)
:   Set **IP_FREEBIND** (**IPV6_FREEBIND**) on the TCP and UDP listeners
    before they are bound, so that one on an address the machine does not
    have yet opens all the same: systemd's **FreeBind=**, advised for a
    listener on a named address that a network service brings up later.
    Default *no*: such a start fails.

**socket-bind-to-device**=*interface* (since 4.25.0)
:   Bind the TCP and UDP listeners to one network interface
    (**SO_BINDTODEVICE**), so that they take only what arrives there:
    systemd's **BindToDevice=**. The interface has to be there: without it
    the sockets are not opened and the start fails, rather than listen on
    every interface. An empty value takes it back.

**socket-transparent**=*yes*|*no* (since 4.25.0)
:   Set **IP_TRANSPARENT** (**IPV6_TRANSPARENT**) on the TCP and UDP
    listeners, for a transparent proxy: systemd's **Transparent=**. Needs
    **CAP_NET_ADMIN** or **CAP_NET_RAW**. Default *no*.

**socket-broadcast**=*yes*|*no* (since 4.25.0)
:   Set **SO_BROADCAST**, which lets the service send broadcast datagrams
    from the socket: systemd's **Broadcast=**. Default *no*.

**socket-no-delay**=*yes*|*no* (since 4.25.0)
:   Set **TCP_NODELAY** on the TCP listeners, which the connections accepted
    from them inherit: systemd's **NoDelay=**. Default *no*.

**socket-keepalive-time**=*seconds* (since 4.25.0)
:   With **socket-keepalive**: how long a TCP connection is idle before it is
    probed (**TCP_KEEPIDLE**), up to 32767: systemd's
    **KeepAliveTimeSec=**. *0*, the default of this and the two below,
    leaves the kernel's (*net.ipv4.tcp_keepalive_time* and so on).

**socket-keepalive-interval**=*seconds* (since 4.25.0)
:   The time between two probes (**TCP_KEEPINTVL**), up to 32767:
    systemd's **KeepAliveIntervalSec=**.

**socket-keepalive-probes**=*N* (since 4.25.0)
:   How many probes go unanswered before the connection is dropped
    (**TCP_KEEPCNT**), up to 127: systemd's **KeepAliveProbes=**.

**socket-defer-accept**=*seconds* (since 4.25.0)
:   Hand the service a TCP connection only once data has arrived on it, or
    after about this long (**TCP_DEFER_ACCEPT**): systemd's
    **DeferAcceptSec=**. For protocols where the client speaks first.
    *0*, the default, is off.

**socket-ip-tos**=*low-delay*|*throughput*|*reliability*|*low-cost*|*N* (since 4.25.0)
:   Set **IP_TOS**, the type of service of what is sent, by name or as a
    number up to 255: systemd's **IPTOS=**.

**socket-ip-ttl**=*N* (since 4.25.0)
:   Set **IP_TTL** (**IPV6_UNICAST_HOPS**), 1 to 255: systemd's **IPTTL=**.

**socket-mark**=*N* (since 4.25.0)
:   Set **SO_MARK**, the firewall mark of what is sent, for *ip rule* and
    netfilter: systemd's **Mark=**. *N* is 0 to 2147483647, or hexadecimal
    with *0x*. Needs **CAP_NET_ADMIN** or **CAP_NET_RAW**.

**socket-tcp-congestion**=*name* (since 4.25.0)
:   The congestion control algorithm of the TCP listeners and what they
    accept (*bbr*, *cubic*; see *net.ipv4.tcp_allowed_congestion_control*):
    systemd's **TCPCongestion=**.

**socket-pass-pidfd**=*yes*|*no* (since 4.25.0)
:   Set **SO_PASSPIDFD** on the Unix listeners, so the service receives a
    pidfd of each message's sender: systemd's **PassPIDFD=**. Linux 6.5.
    Default *no*.

**socket-accept-file-descriptors**=*yes*|*no* (since 4.25.0)
:   *no* turns **SO_PASSRIGHTS** off on the Unix listeners: a client can send
    the service no file descriptors, which it would have to close:
    systemd's **AcceptFileDescriptors=**. Linux 6.16; an older kernel takes
    them as before. Default *yes*.

**socket-pipe-size**=*size* (since 4.25.0)
:   The size of the buffer of the *fifo:* listeners, in bytes or with *K*,
    *M* or *G* (**F_SETPIPE_SZ**): systemd's **PipeSize=**.

    An option the kernel refuses — these or any of the socket options
    above — does not stop the service from starting: as in systemd, it
    is logged ("failed to set ... socket option, ignoring") and the
    socket is passed without it. A refusal
    because the option does not apply to that kind of socket, or for
    lack of privilege, is logged at info level.

**socket-set-environment**=*NAME*=*VALUE* ... (since 4.14.0)
:   Assignments made in the manager's environment, as **slinitctl
    setenv-global** makes them, each time slinit opens the service's
    sockets: services started after this one, its dependents among them,
    find the socket by them. A value cannot hold a space; *=* replaces
    the list, *+=* adds. Needs a **socket-listen** that slinit opens
    itself, not **socket-accept**. Nothing is unset when the sockets
    close, as in systemd. A *.socket* unit's
    *ExecStartPost=systemctl \--user set-environment NAME=VALUE*, the
    way *dbus.socket* publishes *DBUS_SESSION_BUS_ADDRESS* and
    *gcr-ssh-agent.socket* *SSH_AUTH_SOCK*, becomes this setting; any
    other program there is a **socket-post-start-command**.

**socket-pre-start-command**=*command* (since 4.24.0)
:   A command that runs before slinit opens the service's sockets: a
    systemd socket unit's **ExecStartPre=**. The start waits for it, and
    fails, with no socket opened, when it fails. A stop ends it.

    This command and the two below belong to the sockets, not to the
    service. They run once each time the sockets are opened or closed, so
    not at an automatic restart, which keeps them open; **slinitctl
    restart** closes and opens them, and runs the commands. They run as slinit
    itself (root under PID 1), without the service's **run-as**,
    **working-dir**, environment and sandbox, whether or not a *+* comes
    before the command, and have 90 seconds each. They need a
    **socket-listen** that slinit opens itself, not **socket-accept**.

**socket-post-start-command**=*command* (since 4.24.0)
:   A command that runs once the sockets are open: a socket unit's
    **ExecStartPost=**. The service does not wait for it, where systemd
    starts nothing on the socket before it has ended. A failure is only
    logged; systemd closes the socket. A stop ends it, a restart that keeps
    the sockets open does not.

**socket-post-stop-command**=*command* (since 4.24.0)
:   A command that runs when the sockets have been closed, or could not be
    opened: a socket unit's **ExecStopPost=**. The service is stopped
    meanwhile; its next start waits for the command, and it cannot be
    unloaded before the command has ended. A failure is only
    logged. At a shutdown, a command still running is killed with
    everything else; a user instance that exits does not wait for it.

**socket-directory-mode**=*octal* (since 4.22.0)
:   The mode of the directories slinit makes for a Unix socket or a FIFO
    of **socket-listen**, and for **socket-symlinks**: systemd's
    **DirectoryMode=**. Default *0755*. *0700* keeps other users from the
    socket whatever its own mode. A directory that is already there keeps
    its mode, and slinit's umask (*0022* unless **slinit \--umask** says
    otherwise) is taken off. With `+=`, one mode per **socket-listen**, as
    for **socket-permissions** (since 4.24.0).

**socket-non-blocking**=*yes*|*no* (since 4.22.0)
:   Pass the **socket-listen** descriptors with **O_NONBLOCK** set:
    systemd's **NonBlocking=**. Descriptors from the fd store and
    **open-file** are not changed. Default *no*, which leaves them as
    slinit opened them: in blocking mode, but for *fifo:*, *netlink:*,
    *special:* and *special-rw:*. Not with **socket-accept**.

**socket-symlinks**=*path*[**=***socket*] ... (since 4.14.0)
:   Symlinks to the service's Unix socket, made once it is bound and
    removed when it is closed: systemd's **Symlinks=**, typically to keep
    the name a socket had before it moved (*/var/run/foo.sock* for
    */run/foo/foo.sock*). Space-separated absolute paths; `=` replaces the list (empty clears
    it), `+=` adds. Their directories are created as the socket's is.
    The service needs exactly one **socket-listen** in the file system
    for them to point to, a Unix socket (a path, **unixgram:** or
    **unixpacket:** with a path) or a **fifo:**, as systemd's
    (*/dev/initctl* to the FIFO */run/initctl*); it may have inet,
    abstract and special ones besides. Any other number is a load
    error, as systemd refuses such a unit, with one exception kept from
    when only a Unix stream socket's path counted: one such path beside
    other Unix sockets or FIFOs loads, the symlinks point at it, and a
    warning (also from **slinit-check**) says that systemd refuses
    the unit.

    A service with several of them names the one a symlink is for (since
    4.24.0): */dev/log=/run/foo/dev-log* makes */dev/log* point to
    */run/foo/dev-log*, which has to be the path of a **socket-listen**.

    Nothing already at a symlink's name is replaced: **symlink**(2)
    never follows or overwrites it, so a file, a directory or a symlink
    pointing elsewhere is left as it is and the failure logged, and the
    service starts without that symlink, as under systemd. A symlink to
    the socket that a previous run left behind is taken as made. On
    close, slinit removes the symlinks it made when the socket was
    opened, and of those only the ones still pointing to the socket in
    the directory they were made in; a reload that changes
    **socket-symlinks** or **socket-listen** while the socket is open
    takes effect the next time it is opened.

**socket-accept**=*yes*|*no* (since 3.1.6)
:   Run one instance of the service's command per accepted connection,
    with the **connected** socket on standard input, output and error.
    This is inetd's `nowait` mode, launchd's **InetdCompatibility** with
    *Wait* false, and systemd's **Accept=yes**.

    The default, *no*, hands the service its **listener** and lets the
    service accept for itself — inetd's `wait` mode, and what
    **socket-listen** has always done.

    slinit implements this by prepending **slinit-inetd**(8) to the
    command. The helper holds the listener and owns the per-connection
    processes, so they are never children of slinit itself; read that
    page for why. When the helper is not installed the service **fails
    to start** rather than starting with the listener on stdio, because
    the latter is a different protocol rather than a degraded one: the
    program would accept once itself, or read a listening socket as
    though it were a connection, and look healthy either way.

    **Requires a stream or sequenced-packet socket-listen.** A *udp:*,
    *unixgram:* or *netlink:* listener, a *fifo:* or a *special:* file
    has no accept call, so the
    combination is a load error instead of a directive that could never
    fire.

    Combines with the security directives in the expected order:
    **slinit-runner**(8) wraps the helper, so seccomp filters, the
    capability bounding set, namespaces and **run-as** are inherited by
    every per-connection instance.

    **rlimit-as**, **rlimit-data**, **rlimit-nproc** and **rlimit-stack**
    are set on each instance and not on the helper, which could not run
    under small ones
    (since 4.21.0). With a **system-call-filter** that refuses
    *prlimit64* they bind the helper too, as before, with a warning. The
    other limits always bind both. **rlimit-nproc** counts every process
    and thread of the user, and the helper runs as the service's user with
    several threads, and more while connections are open: leave room for
    them when instances are to fork.

    Each instance's stderr is the client's socket, which is inetd
    behaviour and worth knowing before using this on a chatty program.
    That holds for the program alone: why it could not be started is
    written to the service's own stderr, never to the client.

    Each instance has the remote peer's address in **REMOTE_ADDR** and
    **REMOTE_PORT**, and the connection's **SO_COOKIE**, as systemd
    sets them (since 4.21.0); **slinit-inetd**(8) has the details, and
    what a Unix peer can put in them.

**socket-accept-fds**=*stdio*|*listen-fds* (since 4.18.0)
:   With **socket-accept**, where each instance gets its connection.
    *stdio*, the default, is inetd's: on standard input, output and
    error. *listen-fds* is systemd's for an **Accept=yes** instance: as
    file descriptor 3, with **LISTEN_FDS**=1, **LISTEN_PID** the
    instance's own PID and **LISTEN_FDNAMES** the listener's
    **socket-fdname**, or *connection* without one, as
    **sd_listen_fds**(3) reads them; the instance's standard input,
    output and error are then the service's own, so its output goes
    where the service's does. systemd passes the connection on the
    standard streams instead, and no **LISTEN_FDS**, when one of them is
    **socket** (**StandardInput=socket**, as for **sshd -i**): that is
    *stdio*. **slinit-inetd**(8)'s **\--fds**.
    Without **socket-accept** it is a load error.

**socket-max-connections**=*N* (since 4.14.0)
:   With **socket-accept**, the most connections served at once, all
    listeners together: **slinit-inetd**(8)'s **\--max-concurrent**,
    and systemd's **MaxConnections=**. *N* is at least 1; the default is
    64, as systemd's. Unlike systemd, which closes a connection past the
    cap at once, **slinit-inetd** leaves it waiting in the backlog until
    a slot frees. Without **socket-accept** it is a load error: a
    service handed its listener accepts for itself, and nothing would
    count.

**socket-max-connections-per-source**=*N* (since 4.14.0)
:   With **socket-accept**, the most connections from one remote IP
    address served or waiting at once: **slinit-inetd**(8)'s
    **\--max-per-source**, and systemd's **MaxConnectionsPerSource=**. A
    connection past it is closed as soon as it is accepted, as systemd
    closes it. *0*, the default, is no cap, as in systemd; set it below
    **socket-max-connections** on a listener reachable from untrusted
    hosts, or one host can hold every slot. Clients of a Unix listener
    are not counted, where systemd counts them per UID. Without
    **socket-accept** it is a load error.

**socket-multicast-group**=*address*|*hostname* (since 3.1.6)
:   Join a multicast group on this service's datagram listeners, after
    bind. This is launchd's **MulticastGroup** key. The common use is a
    service that must receive mDNS (*224.0.0.251*, *ff02::fb*) or SSDP
    (*239.255.255.250*) without doing the join itself — slinit opens the
    socket, so slinit is where the membership has to be added.

    A *hostname* is resolved and the first multicast address it yields is
    used, as launchd does with **getaddrinfo**. A literal address must
    match the listener's family: an IPv6 group on a *udp4:* listener is a
    load error, and the reverse likewise. launchd calls that case
    "undefined"; refusing is better, because a socket that failed to join
    is indistinguishable from a working one — it binds, the service
    starts, and the traffic simply never arrives.

    A unicast address is also refused by name. Both kernels reject the
    join with a bare **EINVAL** that does not say why.

    **Requires a *udp:*, *udp4:* or *udp6:* socket-listen.** A group can
    only be joined on a datagram socket, so on a *tcp:* or Unix listener
    this directive would be stored and never used; it is a load error
    instead of being ignored.

    The interface is left to the kernel, which selects it from the
    routing table. Joining on one specific interface would need a second
    directive and has no caller yet.

**socket-protocol**=*mptcp*|*mptcp-auto* (since 4.6.0)
:   Open the *tcp* listeners with Multipath TCP, systemd's
    **SocketProtocol**=. *mptcp* refuses to start the service where the
    kernel has no MPTCP (or has it disabled), as systemd does; *mptcp-auto*
    falls back to plain TCP there, as systemd 263's value of that name
    does. A multipath client can then use several paths (Wi-Fi and LTE,
    two uplinks) for one connection; a plain TCP client still connects.
    Applies to *tcp*, *tcp4* and *tcp6* listeners only. systemd's *sctp*
    and *udplite* values are not supported.

**socket-reuseport**=*yes*|*no* (since 2.4.8)
:   Set **SO_REUSEPORT** on the inet listeners of this service, before
    bind. Several services may then hold the same *host*:*port*, and the
    kernel hashes each incoming connection to one of them.

    The shape this is for: N instances of one template — *web@1* …
    *web@4*, each an ordinary service with its own supervised process —
    sharing one hot port. Each worker is started, stopped and restarted
    on its own, and a worker that dies takes only its own socket out of
    the set, so its siblings keep serving the port while slinit brings it
    back. That is the difference from passing a single shared fd to one
    process, where the process dying takes the listener with it.

    Every socket sharing a port this way must have been created by the
    same effective UID; slinit opens all of them itself, so this holds
    whatever each service's **run-as** is.

    Applies to the *tcp:* and *udp:* forms only. On a Unix socket the
    option is accepted by the kernel and does nothing, so slinit does not
    set it there rather than imply a guarantee it is not making; a Unix
    socket with this directive still opens normally.

**socket-activation**=*immediate*|*on-demand*
:   *immediate* (default): starting the service opens its socket(s)
    and launches the process, which inherits them.

    *on-demand*: starting the service opens the socket(s) and marks it
    **STARTED** without launching anything — the socket already accepts,
    so dependents proceed and an early client waits in the backlog. The
    first connection (or, for *udp:*, datagram) on any of the sockets
    launches the process, which inherits them and accepts that client
    itself; slinit never accepts on its behalf. **pre-start-command**,
    **start-delay** and **post-start-command** run at that launch. When
    the process exits — cleanly, with an error, or because it failed to
    exec — the service stays **STARTED** and listens again, so the next
    client launches it anew; **restart** does not apply. With
    **watchdog-timeout**, a launched process that stops sending
    keepalives is sent **watchdog-signal** and, once it exits, the
    service listens again the same way; so does one that overruns
    **start-timeout** (sent the start-timeout signal) or that
    **healthcheck-command** finds unhealthy (sent **term-signal**).
    A process still there **stop-timeout** later is sent
    **final-kill-signal**. Each process ended as unhealthy counts
    against **restart-limit-count** in **restart-limit-interval**, as
    an automatic restart does; at the limit the service is stopped as
    failed, its sockets closed, and is not restarted. **slinitctl
    status** shows no PID while it is listening. Only stopping the
    service closes the sockets. A reload that changes this setting
    applies from the next start. A process that fails more than 20 times
    within 2 seconds — one that exits without accepting its client is
    launched again at once, the client still waiting — stops the
    service as failed: systemd's socket trigger limit
    (*TriggerLimitBurst*=20, *TriggerLimitIntervalSec*=2s), when the
    launch before was a failure (exec failure, non-zero exit, signal,
    failed **pre-start-command**). Unlike systemd, after a launch whose
    process exited 0 the limit holds the next launch back until the
    window allows it instead of failing the service, so a process
    serving one client per launch survives a burst of clients. A process
    that calls **shutdown**(2) on the listening socket ends it for every
    later process too: the service is stopped as failed (since 4.23.0;
    before, processes were launched on it without end), as systemd fails
    the socket. From there **restart** applies as to any failure. An
    automatic restart, or a **smooth-recovery**, keeps the sockets open,
    with the clients waiting on them, and opens again one that was shut
    down.

    Socket activation applies to **type**=*process* only.

**socket-permissions**=*octal*, **socket-uid**=*N*, **socket-gid**=*N*
:   Mode (default *0600*) and ownership of the listening socket: Unix
    sockets and FIFOs in the file system only; both ids default to *-1*,
    meaning slinit leaves ownership alone. One value is for every
    **socket-listen**. With `+=` (since 4.24.0) give one value per
    **socket-listen**, in the same order, as for **socket-fdname**; any
    other count is a load error. A listener without a file, such as
    *tcp:*, has its place in the list too, and *-1* stands for no owner:

        socket-listen = /run/foo/public.sock
        socket-listen += /run/foo/admin.sock
        socket-permissions = 0666
        socket-permissions += 0600

    The file is never open to more users than that, not even right after
    it is made (since 4.24.0): it is made for slinit's own user alone, and
    then gets its group, its mode and its user. A mode of *0* is not a
    mode: it leaves the file as slinit's umask makes it, *0755* for a socket
    and *0644* for a FIFO under the default one. An open
    socket keeps its mode and owner over a reload that changes them; they
    are for the next time it is opened. **slinitctl show** has them as
    *SocketMode*, *SocketUser* and *SocketGroup*, one value or one per
    listener in the order of *SocketPaths* (since 4.24.0).

## PATH-BASED ACTIVATION

slinit can start a service when a filesystem condition is met, in the
spirit of systemd path units. Each of the stanzas is a list (since
4.14.0; before, a service could have one stanza with one path): **+=**
adds a path, **=** replaces the paths that stanza named earlier
(another stanza's are kept), and they may be mixed. Any one path
meeting its condition starts the service, as any path of a systemd path
unit starts its service:

    start-on-path-exists = /etc/pki/trust/.updated
    start-on-path-changed = /etc/pki/trust
    start-on-path-changed += /etc/pki/trust/anchors

Each path must be absolute. **slinitctl show** reports them as
*StartOnPathExists*, *StartOnPathExistsGlob*, *StartOnPathChanged*, *StartOnPathModified* and
*StartOnDirectoryNotEmpty* (the paths of each stanza, space-separated),
and the first stanza as *StartOnPath* and *StartOnPathTrigger*, as
before. Activation is one-shot: after the trigger fires the watch is
re-armed only when the service returns to **STOPPED**. The condition is
then checked at once, so a service that ends with its
**start-on-path-exists** file still there is started again without end;
past 60 such starts in a minute the log says so once and leaves the rest
of that minute out (since 4.23.0). A **scripted**
service stays **STARTED** once its command has run, so it runs for the
first change alone unless it has **start-on-path-rerun**. A service whose
start a **condition-\*** skipped is watched for the next change, which
has its conditions checked again (since 4.23.0; before, it was not
watched again until it was stopped), at most 5 times in 10 seconds, and
not while a service with a hard dependency on it is up.

Once a shutdown has begun, **start-on-path-\*** and **start-on-mount**
start nothing (since 4.15.0; before, the shutdown's own stop of the
service could fire the watch again and start it, with its
dependencies).

A path need not exist when the service loads (since 4.14.0; before,
a missing path, or the missing parent of a **start-on-path-exists**
path, disabled the watch for good). As systemd does, slinit watches the
nearest directory on the path that exists for the next component to
appear, and follows the path down as directories are created and back
up as they are removed; every step adds the watch before it looks, so
an entry made in between is not missed. A component that is there but
cannot be watched (a file where a directory belongs, a directory a
**--user** instance may not read) is waited on until it is replaced. A
watch the kernel refuses (*fs.inotify.max_user_watches* reached) is
logged and retried every second. A path that comes to lead elsewhere,
because a symbolic link on it is replaced or a directory above it is
renamed, is watched at its new place (since 4.22.0; before, at the old
one for good). A file system mounted over a directory on the path is
something inotify does not report: every path is looked at again once
the boot service has started or failed, or after two minutes if it still
has not, which covers those the boot mounts (since 4.22.0), but not one
mounted later. A changed or modified path that only came or went with
the mount does not fire. When the kernel's inotify queue
overflows and events are lost, every watched path is checked again:
a condition that holds fires then, and so does a changed or modified
path that appeared or went away meanwhile; a write to a file that
existed throughout cannot be recovered, as in systemd.

Any number of services may watch the same path (since 4.14.0; before,
a second service naming a path another one watched got no watch).

**start-on-calendar**=*expression* (since 4.1.0)
:   Start the service at each time the systemd-style calendar
    *expression* names (the forms of **cron-calendar**: *daily*,
    *Mon..Fri 09:00*, *\*:0/15*, a trailing timezone), as a systemd
    timer with **OnCalendar=** starts its unit. A service already
    running is left alone, and one that is stopping is started once it
    has stopped (since 4.22.0; before, that time was lost). Unlike
    **cron-command**, which runs a command beside a running service, this
    starts the service itself, with its own sandbox and settings: the
    shape for a job written as a oneshot
    (**type** = *scripted*) or a process that exits when done. Pair it
    with **manual** = *yes* for a service only the calendar should start.
    A malformed expression is a load error; a reload that changes it
    re-arms the timer. **+=** (since 4.15.0) adds another expression: the
    service starts at the earliest next time any of them names, as a
    timer with several **OnCalendar=** lines elapses; **=** replaces them
    all. A **scripted** service that is *started* (its
    command has run) is run again at each time — not counted as a
    restart, and not while a running service depends on it, as its
    stop would wait for that service or take it down.

    The times are wall-clock times in the system's time zone, and
    follow both (since 4.14.0): when the wall clock is set (an NTP step,
    **date -s**, **slinit-timedatectl set-time**) or */etc/localtime* is
    replaced, the next time is reckoned again on the new clock, as
    systemd does. Until then a timer counted down the time it was armed
    with, so a step or a new zone made a job run at the wrong hour, or
    a day late. A step forward over a time the expression names starts
    the service once, at once; after a step back the times are named
    again from the new time, so a job already run may run again. On a
    machine without a real-time clock the first NTP step at boot is
    such a step forward: each calendar job whose time it passes runs
    then, as under systemd. A gradual NTP correction is no step. With
    **TZ** in slinit's environment the zone is that one, and a change
    of */etc/localtime* is not followed. **cron-calendar** follows both
    the same way.

**start-on-boot-sec**=*duration* (since 4.1.0)
:   Start the service once, *duration* (a Go duration: *15m*) after the
    kernel booted, counted on the monotonic clock, which pauses while
    the machine is suspended, as systemd's; at once if that is already
    past when the service loads, and not again on a reload. In a
    container (**slinit -o**) it counts from slinit's start, as systemd
    counts **OnBootSec=** there. A finished
    **scripted** job is run again, as for **start-on-calendar**.
    systemd's **OnBootSec=** (and **OnStartupSec=**, which for PID 1 is
    the same).
    Several times, with **start-on-boot-sec +=** *duration* (since
    4.25.0), start the service once at each.

**start-on-unit-active-sec**=*duration* (since 4.1.0)
:   Start the service *duration* after it last started, again and
    again: an operator's start counts, and so does the last start this
    timer made, so a slow job still coming up does not make it fire
    again. A service other than a **scripted** job is not started while
    it runs: the time is reckoned again when it stops. With no start yet to count from it waits for the first
    (with **start-on-boot-sec**, the boot one). systemd's
    **OnUnitActiveSec=**. **start-on-calendar-randomized-delay** applies
    to both.

**start-on-active-sec**=*duration* (since 4.15.0)
:   Start the service once, *duration* after the timer was armed, which
    is when the service is loaded (at boot for a service of the boot
    graph), counted on the monotonic clock; not again on a reload. A
    finished **scripted** job is run again, as for **start-on-calendar**.
    systemd's **OnActiveSec=**, which counts from the activation of the
    timer unit.
    Several times, with **+=** (since 4.25.0), start it once at each.

**start-on-unit-inactive-sec**=*duration* (since 4.15.0)
:   Start the service *duration* after it last stopped, again and
    again; the last start this timer made counts too, so a service that
    fails to stay up is not started in a loop shorter than *duration*.
    For a **scripted** job the time counts from when its command last
    finished: the job stays *started* then, and is run again *duration*
    after each run, as every other timer setting runs a finished job again
    (a systemd oneshot without **RemainAfterExit=** goes inactive when its
    command ends, and its timer starts it again). For a **process** or
    **bgprocess** service it counts from the stop only: nothing fires
    while it runs, however long, and it is started *duration* after it
    stops. A service that has not stopped yet, or whose command is still
    running, is waited for. At least one second, as for
    **start-on-unit-active-sec**. systemd's **OnUnitInactiveSec=**.
    **start-on-calendar-randomized-delay** applies to it too.

    The timer and the service are one object, so a plain
    **slinitctl stop** is followed by the next start *duration* later,
    as a stop of a systemd service is by its timer's; this holds for
    **start-on-unit-active-sec** as well. To make a stop stick, use
    **slinitctl stop --pin**, which refuses the timer's start until
    **slinitctl unpin** (held in memory, so a restart of slinit ends
    it); or a *name*.down file beside the service file, read when the
    service is loaded, which the timer's start respects and only an
    explicit **start** lifts; or **slinitctl unload** the service, which
    disarms the timer until the service is loaded again.

**start-on-calendar-randomized-delay**=*duration* (since 4.1.0)
:   Start the service up to *duration* (a Go duration: *30m*, *1h30m*)
    later than each time **start-on-calendar** names, a fresh random
    amount each time (the same one with
    **start-on-calendar-fixed-random-delay**), so a fleet does not run
    a job at the same instant. The next time is the expression's next after the late
    start, as systemd reckons from the last trigger. systemd's
    **RandomizedDelaySec=**.

**start-on-calendar-wake**=*yes*|*no* (since 4.25.0)
:   Wake the machine from suspend for the times **start-on-calendar**
    names. It takes a clock that can (*CLOCK_REALTIME_ALARM*, an RTC) and
    *CAP_WAKE_ALARM*; without them an error is logged once and the service
    starts when the machine is awake again. systemd's **WakeSystem=**.
    Default: *no*.

**start-on-calendar-persistent**=*yes*|*no* (since 4.1.0)
:   Record each calendar start (in */var/lib/slinit/cron/calendar/*\
    *service*) and, when the calendar is armed again — when the service
    is loaded, at boot or by a reload — start the service at once if a
    time it names went by since then: a daily job on a machine that was
    off at midnight runs when it comes up. systemd's **Persistent=**.
    With no record nothing is caught up, and one with the time of then
    is made, as systemd does, so that the times missed from there on are
    (since 4.22.0; before, only a start at a time the calendar names made
    the first record, and a machine off at that time every night never
    ran the job). A record that is not there when the service is loaded
    is looked for again, and made, only once the boot service has
    started or failed, or after two minutes if it still has not: */var*
    may be a file system of its own, mounted later (since 4.22.0; before,
    nothing was caught up then). One dated
    in the future, on a machine whose clock is behind at boot, counts as
    the last start once the clock is set (since 4.22.0).

**start-on-calendar-fixed-random-delay**=*yes*|*no* (since 4.14.0)
:   Take the delay of **start-on-calendar-randomized-delay** from a hash
    of the machine ID (*/etc/machine-id*), of whether slinit is the
    system's or a user's manager, of its uid and of the service's name
    with *.timer*, instead of drawing it at each time: every start is
    that same amount late, at every boot, while services and machines
    still spread over the window. The hash is systemd's, so a service
    that loads *foo.timer* gets the delay systemd gave that timer on the
    same machine. Without a machine ID (not written yet, or
    *uninitialized*) the hash takes 16 zero bytes, as systemd's: still
    stable. It applies to **start-on-boot-sec** and
    **start-on-unit-active-sec** as well. **slinitctl list-timers**
    shows the time with the delay in. systemd's **FixedRandomDelay=**.

**start-on-calendar-randomized-offset**=*duration* (since 4.14.0)
:   Move every time **start-on-calendar** names by a stable offset
    between 0 and *duration*, taken from the same hash as
    **start-on-calendar-fixed-random-delay**: with *start-on-calendar =
    weekly* and *6d*, each machine runs the job on a weekday of its
    own, every week, whether or not it was rebooted meanwhile, where a
    randomized delay starts counting again at each boot. The next time
    is reckoned from before the offset, so a start made late (a
    catch-up) does not skip the time after it. It combines with the
    randomized delay, which comes on top; **start-on-calendar-persistent**
    catches up the offset times. **slinitctl list-timers** shows the
    moved times. systemd's **RandomizedOffsetSec=**.

**start-on-clock-change**=*yes*|*no* (since 4.14.0)
:   Start the service when the wall clock is set (**date -s**, an NTP
    step, **slinit-timedatectl set-time**; a gradual correction is no
    step), as **start-on-calendar** would: a stopped service is
    started, a finished **scripted** job is run again, one running is
    left alone. With **start-on-calendar** too, its next time is then
    reckoned from the change, so a step forward over a time it names
    runs the job once, not twice. Needs no calendar of its own: pair it
    with **manual** = *yes* for a service the change alone starts.
    systemd's **OnClockChange=**.

**start-on-timezone-change**=*yes*|*no* (since 4.14.0)
:   Start the service when the time zone changes (*/etc/localtime*
    replaced or rewritten with another zone), as
    **start-on-clock-change** does for a step. With **TZ** in slinit's
    environment the zone is that one and is not watched, so this never
    fires. systemd's **OnTimezoneChange=**.

**start-on-mount**=*yes*|*no*|*path* (since 3.1.6)
:   Start the service when a filesystem is mounted. This is launchd's
    **StartOnMount**.

    launchd's key is a boolean, and *yes* keeps that meaning exactly:
    the service starts every time **any** filesystem is mounted.
    **Expect that to be noisy.** It fires for each tmpfs, bind mount,
    container mount and **for the filesystems the boot sequence mounts
    while the system is still coming up**. It is here for parity; the
    path form is almost certainly what you want.

    With an absolute *path*, the service starts when that path becomes a
    mount point and nothing else fires it. A relative path is a load
    error rather than a trigger that could never match. Trailing and
    doubled slashes do not count (since 4.23.0); a symbolic link on the
    path is not followed.

    It is a **transition**, not a one-shot: an unmount followed by a
    remount fires it again, unless the same file system is back within
    a fraction of a second, which can go unseen. If the path is already mounted when the
    service loads, it fires then — "start when /mnt/data is mounted" is
    a statement about the state the service needs, and waiting for an
    unmount-remount cycle that may never come would be useless.

    What a mount does depends on the state the service is in. One that
    is stopped is started. One whose start a **condition-\*** skipped has
    its conditions checked again (since 4.23.0; before, it was left as it
    was until it was stopped), unless it is pinned started or a service
    with a hard dependency on it is up. One that is running, or a
    **scripted** one whose command has run, which stays **STARTED**, is
    left alone: stop it for the next mount to start it again.

    **Why this is not a start-on-path-\* variant.** It cannot be one.
    Mounting creates no directory entry, so **inotify produces no event
    for it** — measured, not assumed: an IN_ALL_EVENTS watch on a
    mountpoint reports nothing at all across a mount, and the watch
    stays attached to the now-hidden underlying inode. inotify has
    IN_UNMOUNT and no counterpart for mounting. This trigger therefore
    follows **/proc/self/mountinfo** instead, with its own watcher; see
    **slinit**(8).

    The service's own state still applies: pair it with **manual** =
    *yes* if the trigger should be the only thing that starts it.

**start-on-path-exists**=*path*
:   Fire when *path* exists. If *path* already exists at load time the
    service starts immediately; otherwise slinit waits for it to appear
    (**IN_CREATE** / **IN_MOVED_TO** on the nearest existing directory
    on the way to it).

**start-on-path-exists-glob**=*pattern* (since 4.25.0)
:   Fire when something matches *pattern*, read as **glob**(3) does, with
    braces (*/run/jobs/\*.req*, */srv/{a,b}/ready*); at once if it does at
    load time. **TRIGGER_PATH** is the first match. As with systemd's
    **PathExistsGlob=**, what is watched is the directory of the first
    part with a wildcard: with */srv/\*/ready*, a new directory in */srv*
    is noticed and one that is there but gets its *ready* later is not.
    The braces may make 64 patterns at most.

**start-on-path-changed**=*path*
:   Fire when *path* is written and closed (file) or has entries
    created/removed/renamed (directory). Uses **IN_CLOSE_WRITE** plus
    directory mutation events. A change of the metadata fires as well
    (**IN_ATTRIB**, since 4.23.0: **touch**, **chmod**, **chown**, an
    extended attribute, a hard link made or removed), of the file or the
    directory and, for a directory, of an entry in it; reading does not. A file's parent directory is also
    watched for the file's name, so replacing it by renaming another
    file over it, or removing it, also fires, and the trigger keeps
    working on the replacement. As in systemd, *path* appearing or
    disappearing fires too; at load and on re-arm its existence is only
    noted.

**start-on-path-modified**=*path*
:   Like **start-on-path-changed** but also fires on every write
    (**IN_MODIFY**), not only on close.

**start-on-directory-not-empty**=*path*
:   Fires when the directory *path* contains at least one entry; if
    already non-empty at load, fires immediately. A missing *path* is
    waited for; a file in its place is logged and waited on until it
    is replaced by a directory. Hidden files count, where systemd's
    **DirectoryNotEmpty=** ignores them.

**start-on-path-rerun**=**yes**|**no** (since 4.23.0)
:   For a **scripted** service: once its command has run, its paths are
    watched again, and the next one to meet its condition runs the job
    again, as a systemd path unit starts its oneshot at every change. The
    run between is a stop and a start of the service that is not counted
    as a restart; a **stop-command** runs in it. What the job itself does
    to the paths while it runs does not fire them, but a path that exists,
    or a directory with entries, once the job has finished does, so a file
    that came meanwhile is not missed. At most 5 runs are started in 10
    seconds, systemd's default start limit; further ones are held back,
    not dropped. The job is not run again while a service with a hard
    dependency on it is up, nor when it is pinned started. Other service
    types ignore it. Default **no**; a systemd unit with **Type=oneshot**
    and no **RemainAfterExit=yes** whose path unit has only
    **PathChanged=** and **PathModified=** paths is read with **yes**.
    **slinitctl show** reports it as *StartOnPathRerun*.

**start-on-path-limit**=*burst*/*interval*|**no** (since 4.25.0)
:   How often the watched paths may start the service: *burst* times in
    *interval* (*5/1m*). At the limit they start it no more, with a
    warning, until it is started some other way or reloaded. The default is
    *200/2s*. **no** sets no limit: a service that leaves its path as it
    was then starts over and over. systemd's **TriggerLimitBurst=** and
    **TriggerLimitIntervalSec=** of a path unit.

**start-on-path-make-directory**=**yes**|**no**|*mode* (since 4.15.0)
:   Creates the directories the **start-on-path-changed**,
    **start-on-path-modified** and **start-on-directory-not-empty**
    paths name, with their missing parents, when the service loads and
    before they are watched, as systemd's **MakeDirectory=** does for a
    path unit. **yes** makes them with mode 0755, which is systemd's
    default **DirectoryMode=**; an octal *mode* (up to 7777) is that
    mode, less the umask, given to every directory made, a parent too, as
    systemd does; the sticky bit is kept (*1777* makes *1755* under a
    umask of 022), while setuid and setgid are not, since the kernel
    ignores them in **mkdir**(2) as it does for systemd. **no**, the
    default, makes none. A
    **start-on-path-exists** path is never made, and a directory that is
    there keeps its mode. A path that cannot be made is logged and the
    others are still made. A symbolic link on the path owned by a user
    other than root (or a user instance's own user), or one pointing out
    of such a user's directory, is not followed: that path is not made
    and the failure is logged. **slinitctl show** reports it as
    *MakeDirectory* and *DirectoryMode*.

## HEALTH CHECKS

**healthcheck-command**=*program* [*args*...]
:   Run *program* every **healthcheck-interval** after
    **healthcheck-delay**; each run is killed after one interval.
    After **healthcheck-max-failures** consecutive non-zero exits the
    process is stopped as having failed, exactly as when
    **watchdog-timeout** expires: hard dependents stop with it, and the
    **restart** policy decides whether it comes back (and its
    dependents with it). After a restart, checking starts over.
    With **socket-activation** = *on-demand* only the process is ended
    and the service keeps listening, so a waiting or later client
    launches a new one; each such ending counts against
    **restart-limit-count**, and at the limit the service is stopped
    as failed and not restarted (an unhealthy on-demand process used
    to stop the service at once, under the **restart** policy).
    **type**=*process* only. The check runs with the service's
    **run-as** user and **supplementary-groups**, **working-dir** and
    environment, as **finish-command** does (until 4.0.3 it ran as
    root).

**healthcheck-interval**=*duration*, **healthcheck-delay**=*duration*,
**healthcheck-max-failures**=*N*
:   Polling interval (default *30s*), initial delay, and
    consecutive-failure threshold (default *0*: never act).

**unhealthy-command**=*program* [*args*...]
:   Run after *each* failed check, with a 10-second timeout (e.g. send
    a notification, kick a circuit breaker). Same **run-as**
    user, groups, **working-dir** and environment as the check (until
    4.0.3 it ran as root).

## CRON-LIKE PERIODIC TASKS

**cron-command**=*program* [*args*...]
:   A sub-task that runs while the service is up. Honoured for
    **type**=*process* and, since 3.13.0, **type**=*internal*, which is
    the way to write a periodic job with nothing to supervise between
    runs; other types ignore every **cron-\*** setting.

    The command runs with the service's **run-as** user and
    **supplementary-groups**, **working-dir** and environment, as
    **finish-command** does (until 4.0.3 it ran as root); an internal
    service has no **run-as**, so its command runs as slinit. A
    **reload** that changes them applies from the next run.

    A run under **cron-interval** may not outlive its period. A run under
    **cron-calendar** has no limit (until 3.13.0 it had a minute); wrap the
    command in **timeout**(1) to give it one. A service stopping lets a run
    finish, for up to a minute, and stays in *stopping* until then; slinit
    goes on answering other requests meanwhile (until 3.15.0 it did not). A
    run that has to end gets SIGTERM with its process group, then SIGKILL 10
    seconds later.

    Since 3.15.0, each line the command writes to stdout or stderr is an
    event of the service in the journal (**slinit-journalctl -u**
    *service*), at the level a **<**_N_**>** or **ERROR:** prefix gives it,
    and every run ends with one event saying how it ended:
    **SLINIT_CRON_RESULT** is *success*, *exit-code* (with
    **SLINIT_EXIT_STATUS**), *error* or *stopped*. One run sends at most
    10000 lines. Until 3.15.0 the output went to */dev/null*.

**cron-interval**=*duration*, **cron-delay**=*duration*
:   Period (default *60s*) and initial delay (interval mode).

**cron-on-unit-active**=*duration*
:   Systemd-portability alias for **cron-interval**. Use whichever
    name is easier to keep in sync with an existing systemd timer
    unit; slinit treats them identically.

**cron-on-active**=*duration*
:   Systemd-portability alias for **cron-delay**. See above.

**cron-accuracy-sec**=*duration*
:   Coalesce fire times within *duration* of each other so slinit
    can batch wake-ups instead of firing on the exact microsecond.
    Mostly relevant on battery-powered devices and for large fleets
    of cron-style services that would otherwise wake independently.
    Default *0* (no coalescing). Applies to **cron-calendar** only.
    Mirrors systemd's **AccuracySec=**.

    A fire time is snapped **up** to the next bucket, never down: the
    window is *[nominal, nominal+duration]*, so a service never runs
    earlier than the time you wrote. (Before 2.4.8 it was snapped down,
    which could fire ahead of the calendar.) Buckets are aligned to UTC,
    which is invisible unless your zone offset is not a whole number of
    buckets — coalescing only needs every timer on the host to agree
    with the others, not with the local clock face.

    Keep this **smaller** than **cron-randomized-delay** when both are
    set. Snapping happens after the jitter is added, so a bucket coarser
    than the jitter window collapses the spread the jitter was there to
    create.

**cron-on-error**=*continue*|*stop*
:   What to do when **cron-command** exits non-zero (default
    *continue*). *stop* ends further cron runs for this start of the
    service; the service itself keeps running.

**cron-calendar**=*expression*
:   systemd-style **OnCalendar=** expression. When set, replaces the
    interval scheduler — fire times come from the calendar.

    Recognised forms:

    - **Aliases:** *minutely*, *hourly*, *daily* / *midnight*,
      *weekly*, *monthly*, *quarterly* (since 2.4.8),
      *semiannually* (since 2.4.8), *yearly* / *annually*.
    - **Time only:** `HH:MM`, `HH:MM:SS`. Bare time = daily.
    - **Weekday filters:** `Mon`, `Mon,Wed,Fri`, `Mon..Fri`. Full names
      work too (since 2.4.8): `Monday..Friday`. Combine with a time:
      `Mon..Fri 09:00`. `Mon-Fri` is `Mon..Fri` (since 4.21.0).
    - **Date pattern:** `YYYY-MM-DD`, or `MM-DD` with the year omitted
      (since 2.4.8), e.g. `*-*-1 00:00` (first of every month). A year
      of two digits is one from 1970 to 2069 (since 4.21.0).
    - **Seconds since the epoch** (since 4.21.0): `@1835000000`, once.
    - **Every field takes the same forms** (since 2.4.8 for the date
      fields, which previously accepted only `*` or a single number):
      `*` for any, a single value, a list `01,07`, an inclusive range
      `01..07`, a range with a step `08..18/2`, or a step from a start
      `01/7`. So `*-*-01..07 09:00` is 9am on the first week of every
      month, and `*:0/15` is every 15 minutes.
    - **Day counted from the end of the month:** a `~` in place of the
      last `-`, as systemd writes it (since 4.21.0): `*-*~01 23:00` runs
      at 11pm on the 30th, 31st or 28th as the month requires,
      `*-02~03` is the third to last day of February, `*-*~01..03` the
      last three days of every month, and `Mon *-05~07/1` the last
      Monday in May (the seventh to last day and each one after it).
      The older way to write it, `*-*-~01` and `*-*-~3..~1` (since
      2.4.8), still works; systemd does not read it.
    - **Timezone** (since 2.4.8): a trailing `UTC` or IANA zone name,
      as in `Mon..Fri 09:00 Europe/Bucharest`; a name without a slash,
      such as `Japan`, since 4.21.0. Without one the
      expression is read in the daemon's local time. The zone database
      is compiled into slinit, so a name resolves even before
      `/usr/share/zoneinfo` is mounted.
    - **Omitted time** (since 2.4.8): a weekday-only or date-only
      expression means midnight. `Mon` is `Mon *-*-* 00:00:00`.

    **The year is a real constraint** (since 2.4.8). It used to be
    parsed and discarded, so `2027-01-01 00:00` fired every January 1st
    for ever; it now fires once and then has no next match.

    **Daylight saving.** In the expression's zone, or the local one
    without any, a fire time that does not exist — the hour the clocks
    skip forward over — is passed over rather than substituted, so
    `03:30 Europe/Bucharest` simply does not run on the spring-forward
    day. In the repeated hour at the other transition it runs on the
    first occurrence only. Counted from inside the second pass (a
    service started then), the next time is the second occurrence if
    that is still to come, as with systemd. Before 4.21.0 that held
    only in part: depending on the zone the first occurrence was
    missed, or the second pass ran the command over and over.

    Out of scope: week-of-year, sub-second precision.

**cron-randomized-delay**=*duration*
:   An **upper bound** on jitter: each fire is pushed later by an offset
    drawn uniformly from `[0,duration)`. Useful for fleets that would
    otherwise herd on the same boundary — everyone backing up at
    midnight, every machine fetching updates the second the hour turns.
    Mirrors systemd's **RandomizedDelaySec=**.

    Since 2.4.8 this applies to **cron-interval** as well as
    **cron-calendar**. Before, it was silently ignored in interval mode:
    the directive parsed, and nothing jittered. In interval mode the
    offset is added to the initial **cron-delay** and after each period.
    Keep it smaller than the interval — jitter is waited out after the
    period elapses, so a bound larger than the period stretches the
    effective cadence.

**cron-fixed-random-delay**=*yes*|*no* (since 2.4.8)
:   Draw the **cron-randomized-delay** offset once instead of per fire,
    from the host's machine-id and the service name. The offset is then
    stable: this machine always runs in the same slot of the window,
    while the fleet is still spread across it. That is the difference
    between "nobody knows when this box runs its backup" and "this box
    runs at 03:17, every time" — the latter being what you want to plan
    a maintenance window around. Mirrors systemd's **FixedRandomDelay=**.

    With no readable `/etc/machine-id` there is nothing stable to key
    on, so slinit draws one offset and keeps it for the lifetime of the
    process, logging that it did. That still stops per-fire herding; it
    just does not survive a restart.

**cron-persistent**=*yes*|*no*
:   When *yes*, if a scheduled fire was missed while the daemon was
    down, run once immediately on startup to catch up, then resume the
    normal schedule. Mirrors systemd's **Persistent=**. A
    **cron-calendar** job with no record gets one, with the time of then,
    once the boot is over, so that times missed before its first run are
    caught up too (since 4.22.0; see **start-on-calendar-persistent**).

    The last-run instant is written to `/var/lib/slinit/cron/`*service*
    after every run, atomically, so **catch-up survives a reboot** —
    which is the whole point, and which the documentation up to 2.4.7
    wrongly denied ("the persistence store is currently in-memory
    only"). It has been on disk since the directive shipped. A run that
    did not take place, skipped with a message in the log or not started
    for want of memory or descriptors in slinit, is not recorded (since
    4.23.0): the next start of the service catches it up. In user
    mode the store moves under `$XDG_STATE_HOME/slinit/cron` (since
    2.4.8), because `/var/lib` is not writable there and every fire was
    logging a failure.

    Since 2.4.8 this also applies to **cron-interval**, which is a
    deliberate divergence: systemd honours **Persistent=** for
    `OnCalendar=` only, on the grounds that a monotonic timer has no
    absolute time to have missed. slinit stores the last-run instant
    either way, which makes "did the period elapse while we were down"
    answerable — and answering it is plainly what someone writing
    `cron-interval = 24h` together with `cron-persistent = yes` means.
    A catch-up run skips the initial **cron-delay**: that delay exists
    to stagger a normal start, not to hold back a run already late.

    Example — backup every Sunday at 03:00 in Bucharest time, in a
    fixed slot of a 30-minute window, catching up if a boot was missed:

        type             = process
        command          = /bin/sleep infinity
        cron-command     = /usr/local/bin/backup
        cron-calendar    = Sun 03:00 Europe/Bucharest
        cron-randomized-delay    = 30m
        cron-fixed-random-delay  = yes
        cron-persistent  = yes

## CUSTOM ACTIONS (OpenRC / runit)

**extra-command**=*name* *program* [*args*...]
:   Define a custom action (`slinitctl action *svc* *name*`) callable
    in any state.

**extra-started-command**=*name* *program* [*args*...]
:   Like **extra-command**, but only callable when the service is
    *started*.

**control-command-***SIG*=[**+**]*program* [*args*...]
:   Run *program* instead of sending signal *SIG* to the service,
    whether the signal comes from **slinitctl signal**, from a stop
    (**control-command-TERM**), or from **slinitctl pause** /
    **continue** (*STOP* / *CONT*). It runs as the service's **run-as**
    user, or as root with the **+** prefix (since 4.0.3).

    It runs outside slinit's scheduling lock, bounded by
    **hook-timeout**. In a stop, the service stays *STOPPING* while it
    runs and the stop-timeout is armed when it has finished, as it is
    after a signal.

## VTTY (sunlight-os)

**vtty**=*yes*|*no*
:   Reserve a virtual TTY for this service. Clients attach over a Unix
    socket (*vtty-*\ *service*\ *.sock* in */run/slinit*, or for a user
    instance in *$XDG_RUNTIME_DIR/slinit* or *~/.slinit*; see
    **slinitctl attach**) and several may watch at once. A client that stops reading is
    disconnected after five seconds rather than waited on (since 2.5.2):
    the drain loop is shared, so a viewer that stalls would otherwise stop
    the PTY being emptied and block the service on its own console output.
    Reattach to resume; scrollback replays what was missed, up to the
    buffer size.

**vtty-scrollback**=*N*
:   Scrollback buffer size in **bytes** (default 65536). Earlier versions
    of this page said lines, which was wrong.

## WHEN slinit-runner IS MISSING

Several directives are applied by **slinit-runner**(8) rather than by
slinit itself, because they act on the calling process and so must be set
after the fork and before the exec: the seccomp filter, the
**protect-\***/**restrict-\*** set, the sandbox directives, an LSM label
(**apparmor-switch**, **selinux-context**, **smack-process-label**),
**capability-bounding-set**, **securebits** and **options**=*no-new-privs*, plus
**keyring-mode**, **mlockall**, **numa-mempolicy**, **memory-thp**, **debug**,
**coredump-filter**, **timer-slack-nsec**, **memory-ksm**,
**personality** and **ignore-sigpipe**.

If slinit cannot find the runner — it is looked for beside the slinit
binary, then on *PATH*, then in */usr/sbin*, */sbin* and
*/usr/local/sbin* — then **since 2.7.0**:

* a service asking for any **confinement** (seccomp, hardening, sandbox,
  LSM label, bounding caps, securebits, no-new-privs, a mount namespace
  since 4.15.0) **fails to start**, naming what
  is missing. A service whose configuration says it is confined and is not
  is a hole nobody sees; a service that does not start is an error somebody
  fixes.
* the rest — **mlockall**, **numa-mempolicy**, **memory-thp**, **debug**,
  **coredump-filter**, **timer-slack-nsec**, **memory-ksm**,
  **personality**, **ignore-sigpipe**, bringing up the loopback
  interface of **namespace-net** and the */sys* and */dev/mqueue* of
  **namespace-net** and **namespace-ipc** — are **skipped with a message on the
  console**, and the service starts. Losing a performance knob is not worth
  refusing to boot over.

Before 2.7.0 all of it was skipped in silence, with no error and no log
line, so a service could run completely unconfined while looking healthy.
**no-new-privs** was the one exception and already refused to start.

## PRE-START GUARDS (OpenRC)

**required-files**=*path* [*path*...], **required-dirs**=*path* [*path*...]
:   Checked before exec: each **required-files** entry must exist, be
    readable and not be a directory; each **required-dirs** entry must
    be a directory. The start fails on the first violation. Not
    checked for **internal** and **triggered** services.

## START PREDICATES (systemd-style)

Each predicate is checked *before* **required-files**/**required-dirs**
and before fork/exec. Predicates come in two flavours:

- **condition-**\* — on failure the start is *skipped silently*: the
  service transitions to STARTED with no process running. Dependents
  see a satisfied dep and proceed; nothing is logged as an error.
  Equivalent to systemd's *Condition\** directives.
- **assert-**\* — on failure the start is *aborted* and propagates to
  hard dependents like any other failed start. Equivalent to
  systemd's *Assert\** directives.

Negate any predicate by prefixing the value with `!` (whitespace
between the bang and the value is tolerated) — except **exec-condition**,
whose value is a raw command.

A `|` before the value (and before a `!`) makes the check *triggering*
(since 4.1.0), as in systemd: when the conditions include triggering
ones, the start needs at least one of those to hold, besides every
plain condition; the assertions are a list of their own and work the
same way. *condition-path-exists = |/etc/foo.conf* with
*condition-path-exists = |/etc/foo.d* starts the service when either is
there.

A look at a path on a file system with a server or a daemon behind it
(NFS, CIFS and the like, FUSE, autofs) may never get an answer. Where the
mount table puts a path a start looks at on one of those, a symbolic link
on the way included, the look does not hold up the rest of slinit (since
4.23.0): the service is STARTING meanwhile, a stop ends the wait, and
**slinitctl reload** of it is refused. This goes for the paths of the
predicates, **required-files**, **required-dirs** and **wants-mounts-for**,
and for those the launch opens: **working-dir**, **chroot**,
**env-file**, **logfile**, **pid-file**, **standard-input-file** and the
command. Without an answer in 30 seconds a condition skips the start and an
assertion fails it, negated ones too, since no answer is not "no"; any
other path fails the start, but for **wants-mounts-for**, which logs its
warning.
With an **exec-condition** the predicates are evaluated one after the other,
in their order, and each path among them has 30 seconds of its own.
Its command needs **working-dir** and **env-file**: without an answer for
those it could not run, which skips the start as a condition that does not
hold. **start-timeout** does not bound these waits.

Recognised predicates (each has both a `condition-` and an `assert-`
form):

**\*-capability**=*CAP_NAME* (since 4.1.0)
:   *CAP_NAME* is in slinit's own capability bounding set, as systemd's
    **ConditionCapability=** checks the manager's. In a container that
    took **CAP_SYS_ADMIN** away, a service that needs it is skipped.

**\*-mounts-for**=*path* (since 4.1.0)
:   Every mount point */etc/fstab* names on the way to *path* (*path*
    itself or a directory above it; */* and swap left out) is mounted
    now, *noauto* ones included. As **assert-mounts-for** it is
    systemd's **RequiresMountsFor=**: systemd mounts those file systems
    for the unit and orders it after them; slinit mounts nothing for a
    service, so the boot graph must have mounted them, and the start
    fails, saying which, when one is not, rather than let the service
    write into the directory underneath. With no */etc/fstab* it holds.
    For the weak form, which never stops the start, see
    **wants-mounts-for**.

**wants-mounts-for**=*path*... (since 4.14.0)
:   Not a predicate, though it checks what **\*-mounts-for** checks:
    at each start, every mount point */etc/fstab* names on the way to
    each *path* that is not mounted is logged as a warning, saying
    which, and the start goes on. systemd's **WantsMountsFor=**: systemd
    wants those mounts and orders the unit after them, and starts the
    unit when one is missing or fails; slinit mounts nothing for a
    service and leaves the ordering to the boot graph, so what is left
    is the warning, where **assert-mounts-for** would fail the start and
    **condition-mounts-for** skip it. Each line adds its paths
    (absolute, separated by spaces); an empty value clears the list.
    **slinitctl show** lists them as *WantsMountsFor*.

**\*-path-exists**=*path*
:   *path* exists (any file type, symlinks followed).

**\*-path-exists-glob**=*pattern*
:   *pattern* matches at least one filesystem entry, as **glob**(3) reads
    it: *[!a]* negates and a leading dot is matched only by a dot. Braces
    name alternatives, */dev/tpm{0,rm0}* (since 4.25.0).

**\*-path-is-directory**=*path*
:   *path* exists and is a directory.

**\*-path-is-mount-point**=*path*
:   *path* (symlinks followed) is the root of a mount, as the kernel's
    `STATX_ATTR_MOUNT_ROOT` reports it, which sees a bind mount within
    one filesystem and does not take a btrfs subvolume for a mount.
    Kernels before 5.8 compare the mount id, then the device, with the
    parent's. Before 4.1 slinit compared the device only.

**\*-file-not-empty**=*path*
:   *path* is a regular file with non-zero size.

**\*-directory-not-empty**=*path*
:   *path* is a directory with at least one entry that is not hidden
    or a backup, as systemd's **ConditionDirectoryNotEmpty=**: names
    starting with `.`, ending in `~`, `lost+found`, `aquota.user`,
    `aquota.group` and the suffixes `.rpmnew`, `.rpmsave`, `.rpmorig`,
    `.dpkg-*`, `.ucf-*`, `.swp`, `.bak`, `.old`, `.new` and `.ignore`
    are skipped. A directory that exists but cannot be read counts as
    not empty. Before 4.1 every entry counted and an unreadable
    directory failed the check.

**\*-kernel-command-line**=*token*
:   `/proc/cmdline` contains *token*. *token* may be a bare key
    (`quiet`) or a `key=value` pair.

**\*-virtualization**=[*id*|`vm`|`container`|`private-users`|`yes`|`no`]
:   Detect the running virtualization the way systemd-detect-virt(1)
    does, with its ids. A container is looked for first: OpenVZ, WSL,
    proot, `/run/host/container-manager`, the `$container` variable
    (slinit's own, then `/run/systemd/container` and PID 1's when slinit
    is not PID 1; the value is used verbatim, `oci` aside),
    `/run/.containerenv` (`podman`), `/.dockerenv` (`docker`), the
    container manager in `/proc/1/cgroup` (`docker`, `lxc`,
    `kubernetes`, `podman`) and a PID namespace other than the initial
    one (`container-other`). Then a VM: DMI vendors, User-Mode Linux,
    Xen, the CPUID hypervisor signature (`kvm`, `qemu` without KVM,
    `vmware`, `microsoft`, ...), DMI again, `/sys/hypervisor`, the
    device tree and z/VM; an unknown hypervisor is `vm-other`.
    `yes` / empty matches any virtualization, `no` bare metal; `vm`
    and `container` match the category; `container-other` a container
    whose manager has no systemd id; `private-users` a user namespace
    other than the initial one.

    Until 4.1 slinit reported a KVM guest as `qemu` and VirtualBox as
    `virtualbox`. Both still match: `qemu` holds on a KVM guest whose
    DMI names QEMU (systemd says `kvm` there, and only `kvm`), and
    `virtualbox` where systemd says `oracle`. An unknown hypervisor was
    `vm`, which now matches every VM. WSL2 was found as a VM, and Docker
    on cgroup v2 not at all.

**\*-first-boot**[=`yes`|`no`]
:   `/etc/machine-id` is missing or `uninitialized`. Defaults to `yes`.
    During the boot of PID 1 the answer is the one at its start (since
    4.25.0), also after a service has written the file, and
    **systemd.condition_first_boot=** on the kernel command line gives
    another.

**\*-host**=*hostname*
:   System hostname matches *hostname* (case-insensitive).

**\*-security**=*lsm*
:   Named LSM or feature is active. Recognised: `selinux`, `apparmor`,
    `tomoyo`, `smack`, `ima`, `audit`, `measured-uki` (the sd-stub
    *StubPcrKernelImage* EFI variable exists and the TPM measurement log
    is not empty), `measured-os` and `cvm` (since 4.6.0: a confidential
    VM, as **slinit-detect-virt**(1) **\--cvm** finds it). `audit` holds when the kernel's
    audit netlink socket can be opened and answers, as systemd's
    `use_audit` decides (until 4.1 it looked for audit in the LSM list,
    where it never is, and never held). `measured-os` follows
    `$SYSTEMD_FORCE_MEASURE`, then the `systemd.tpm2_measured_os=`
    kernel argument, and otherwise `measured-uki`, as systemd's
    `efi_measured_os`; until 4.1 any non-empty TPM log satisfied it.

**\*-needs-update**[=`yes`|`no`|*directory*]
:   `yes` (the default): `/run/systemd/update-on-next-boot` or
    `/run/needs-update` exists; `no`: neither does. An absolute
    *directory* (since 4.1) is systemd's **ConditionNeedsUpdate=**:
    `/usr` was modified after *directory*`/.updated` (or that file is
    missing), not in the initrd and not on a read-only filesystem, the
    kernel argument `systemd.condition_needs_update=` overriding.

**\*-ac-power**[=`yes`|`no`]
:   Whether the machine runs on external power, as systemd's
    **ConditionACPower=** decides it from `/sys/class/power_supply`: on AC
    when a supply that is not a battery is online (a USB one only while
    it draws power, as its type-C port's power role says), on battery
    when none is and a battery of the machine is discharging, and on AC
    when neither: a server or VM with no supply, a charged battery. A
    device's battery (a wireless mouse's, *scope* *Device*) does not
    count (since 4.10.0; before, any battery present meant "on battery",
    and only a *Mains* supply meant AC). **slinit-ac-power**(1) answers
    the same question.

**\*-network-online**[=`yes`|`no`] (since 3.1.6)
:   At least one non-loopback interface is up and has an IPv4 or IPv6
    address assigned. That is launchd's definition of "up" for
    `KeepAlive{NetworkState}`, used verbatim, and all three parts of it
    matter: an interface up with no address cannot carry traffic, a
    loopback is always up so counting it would make the predicate
    constant, and an address on a down interface is configuration
    rather than connectivity.

    **This is not reachability.** No route is consulted and nothing is
    probed, so an interface holding only a link-local address and no
    gateway reads as online. launchd reports the same, and a predicate
    that probed the network would block a start on a timeout.

    **It is evaluated at each start, including each restart, not
    continuously.** So it expresses "do not start without a network",
    not "stop when the network drops" — which is where it differs from
    launchd, whose `KeepAlive` conditions are a keep-alive test. For the
    continuous behaviour, pair the service with something that watches
    the link and stops it.

    If the interface list cannot be read at all, the predicate passes:
    turning a transient kernel or permission error into a refusal to
    start would be the larger harm.

**\*-path-is-socket**=*path*
:   *path* exists and is a socket file (S_ISSOCK).

**\*-path-is-encrypted**=*path* (since 4.25.0)
:   The file system *path* is on is encrypted by dm-crypt (LUKS, plain,
    BitLocker): its block device is, or every device that one is built
    on (LVM on LUKS, a RAID of encrypted disks). dm-verity and
    dm-integrity do not count. It fails for a path that is missing, is a
    symbolic link, or has no block device behind it: a **tmpfs**, a
    network file system, **btrfs** over several disks. systemd's
    **ConditionPathIsEncrypted=**.

**\*-fraction**=*TAG*:*PERCENT*
:   Staged rollout. An FNV-1a hash of the machine-id and *TAG* gives a
    bucket from 0.00 to 99.99; the predicate holds when the bucket is
    below *PERCENT* (decimals allowed). The same *(TAG, machine)* pair
    always produces the same decision. Fails when */etc/machine-id* is
    missing.

**\*-architecture**=*x86-64*|*x86*|*arm64*|*arm*|*ppc64-le*|`native`|...
:   CPU architecture slinit runs on, in systemd's spelling: `x86-64`,
    not `amd64`; `x86`, not `386`; `ppc64-le`, `mips64-le`, `mips-le`
    and `loongarch64`. `native` always holds. The names slinit used
    before 4.1, `x86_64`, `mipsle` and `loong64`, are still accepted.

**\*-cpu-feature**=[*ARCH*.]*avx2*|*sha_ni*|*bti*|...
:   The CPU has the named feature: on x86 a word of the `flags` line of
    `/proc/cpuinfo` (systemd's `pclmul` and `fma3` are taken for the
    kernel's `pclmulqdq` and `fma`), on arm64 a word of the `Features`
    line (the hwcap names systemd reads). On any other architecture it
    fails, as systemd's does. Until 4.1 only the `flags` line was read,
    so every feature failed on arm64. An *ARCH*`.` prefix
    (`x86-64.avx2`, `arm64.bti`) restricts the check to that
    architecture; on any other it fails.

**\*-cpus**=[*OP*]*N*
:   Number of usable CPUs (the affinity mask) compared with *OP*:
    `>=`, `<=`, `>`, `<`, `=` or `==`; no operator means equality.
    There is no `!=`; negate with a leading `!` instead. The same
    operators apply to the two predicates below.

**\*-memory**=[*OP*]*SIZE*
:   `MemTotal` from `/proc/meminfo` matches, with K/M/G/T suffix.

**\*-kernel-version**=[*OP*]*VERSION*
:   `uname(2)` `release` field compared as semver-ish; `6.0`,
    `>= 6.6.5`, etc.

**\*-kernel-module-loaded**=*name*
:   `/sys/module/`*name* exists and, when it has an `initstate`, that
    reads `live`: a built-in module (no `initstate`) counts as loaded,
    one still initialising does not. `-` and `_` in *name* are the same.
    Until 4.1 slinit read `/proc/modules`, which lists no built-in
    module.

**\*-os-release**=*KEY*=*VALUE*
:   Field *KEY* of `/etc/os-release` (or `/usr/lib/os-release`)
    equals *VALUE*, quotes stripped. `condition-os-release = ID=voidlinux`.

**\*-user**=*uid*|*name*|`@system`
:   The daemon's effective UID matches (*name* is looked up; a `uid:`
    prefix is accepted). `@system` matches any UID below 1000.

**\*-group**=*gid*|*name*|`@system`
:   The daemon's effective GID or supplementary groups include the
    value (`gid:` prefix accepted). `@system` as for **\*-user**.

**\*-environment**=*KEY*=*VALUE* | *KEY*
:   Daemon environment contains the exact assignment, or, for a bare
    *KEY*, the variable set to any value.

**\*-file-is-executable**=*path*
:   *path* is a regular file with at least one execute bit set.

**\*-path-is-symbolic-link**=*path*
:   *path* is a symlink (lstat).

**\*-path-is-read-write**=*path*
:   *path* resides on a read-write filesystem (statfs MS_RDONLY
    check).

**\*-firmware**=*uefi*|*bios*|*device-tree*|*smbios*|*string*
:   `uefi`: */sys/firmware/efi* exists. `bios`: the DMI *bios_vendor*
    is non-empty, which is also true on most UEFI machines.
    `device-tree`, `smbios`: the matching */sys/firmware* node exists.
    Any other value is a case-insensitive substring match on the DMI
    *product_name*.

**\*-machine-tag**=*tag*
:   `/etc/machine-info` has a `TAGS=` line containing *tag*.

**\*-credential**=*name*
:   Credential *name* exists in the slinit daemon's own credentials
    (`$CREDENTIALS_DIRECTORY`, then `$ENCRYPTED_CREDENTIALS_DIRECTORY`,
    set only when slinit itself was handed credentials — not the
    service's; for PID 1 also the *System credentials* of **slinit**(8),
    since 4.25.0), or in a system credential store: *credstore* and then
    *credstore.encrypted* under */etc*, */run*, */usr/local/lib* and
    */usr/lib*. Only existence is checked; a symlink counts without
    being followed, and a store the caller cannot read counts as not
    having it. Matches systemd's **ConditionCredential=** since v263;
    before 3.6.0 slinit looked in `$CREDENTIALS_DIRECTORY` only.

**\*-control-group-controller**=*memory*|*cpu*|*io*|...
:   Named cgroup v2 controller enabled in
    `/sys/fs/cgroup/cgroup.controllers`; in a container that sees the
    host's cgroups, in the container's own (since 4.24.0).

**\*-memory-pressure**=*OP N*
:   Instantaneous check of `/proc/pressure/memory` `some` `avg10`
    value against *N* (percentage). Sibling of the runtime PSI
    pressure watches (see **memory-pressure-watch**).

**\*-cpu-pressure**=*OP N*, **\*-io-pressure**=*OP N*
:   Same shape for CPU and IO PSI. For all three, a bare *N* means
    `>=` *N*, and *N* may be fractional.

**\*-file-value**=*PATH*:*VALUE*
:   The first 4 KiB of *PATH*, trailing whitespace trimmed, equal
    *VALUE* (split on the last `:`). Meant for sysfs enum and boolean
    files.

**exec-condition**=[**+**]*shell command*, **assert-exec-condition**=[**+**]*shell command*
:   Pre-flight command run through `/bin/sh -c`, 10-second timeout.
    Exit 0 = proceed with start; non-zero, timeout, or empty
    command = fail. **condition-** form skips silently on non-zero
    (matches other **condition-\*** family); **assert-** form
    fails the start and cascades. Systemd's **ExecCondition=**.
    Like systemd's, it runs with the service's **run-as** user and
    **supplementary-groups** (until 4.0.3 it ran as root), its
    environment, and its **working-dir** when that exists already (a
    directory slinit creates for the service, such as a
    **state-directory**, is not made until the process starts). With
    the **+** prefix, `exec-condition = +test -w /dev/foo`, it runs as
    root (since 4.0.3), as systemd's *ExecCondition=+* does.

    It runs outside slinit's scheduling lock (for a **process** service
    since 4.0.3, for the other types since 4.23.0), with the service in *STARTING*, and so do the other
    predicates checked with it; before, every other service's starts
    and stops, and every **slinitctl** request, waited for it, for up
    to its 10 seconds. A stop that arrives meanwhile ends it, killing
    its process group, and the start ends there; a **reload** of the
    service is refused until it is done. The outcome is the same as
    before: skipped, failed or started.

**condition-boot-cond**=*name*, **assert-boot-cond**=*name*
:   Match a value from the comma-separated **slinit.cond=** kernel-
    command-line argument. `slinit.cond=factory,upgrade` sets two
    boot conditions; a service with `condition-boot-cond = factory`
    starts only in that mode. Used for factory / upgrade /
    provisioning boot selection without editing service files.
    Multiple **slinit.cond=** tokens on the same cmdline are all
    merged. finit-parity: **finit.cond=** is also honoured so an
    unchanged finit boot cmdline still triggers the right services
    after a switch to slinit.

**condition-service-started**=*name*, **assert-service-started**=*name*
:   (since 3.0.6) The named service must already be *STARTED*. This is
    the only predicate that asks about slinit's own state rather than
    the machine's, and it is how systemd's **Requisite=** is expressed:
    the service must already be running, *this* service does not bring
    it up, and if it is down the start fails (**assert-**) or is
    skipped (**condition-**).

    No dependency type says this. **depends-on**, **depends-ms** and
    **prepared-by** start the target; **before** and **after** only
    order against it; **waits-for** waits but does not require success.
    A precondition that refuses to start rather than pulling the other
    service up had no spelling before this.

    It does not order. Pair it with **after:** when the two services
    could be starting at the same moment, or the answer depends on
    which one got there first — the same caveat systemd's Requisite=
    carries. `slinit-systemd-convert` emits that note when it
    translates a unit.

    Prefix the name with `!` to require the opposite: that the named
    service is *not* running.

    Every service type honours predicates. On an `internal` service a
    false **condition-** skips the milestone (it is marked started, so
    its dependents proceed) and a false **assert-** fails it; a
    `triggered` service skipped by a condition does not wait for its
    trigger. Before 3.7.0 `internal` and `triggered` services ignored
    predicates altogether.

Examples:

    # Refuse to start unless the database is already up (does not
    # start it; add `after: db` if they may race):
    assert-service-started = db

    # Skip the service on first boot (silent skip, dependents proceed):
    condition-first-boot = no

    # Refuse to start outside a KVM guest:
    assert-virtualization = kvm

    # Only run when the laptop is on AC:
    condition-ac-power = yes

    # Only run if the kernel was booted with debug=1:
    condition-kernel-command-line = debug=1

    # Only run in factory mode (operator booted with slinit.cond=factory):
    condition-boot-cond = factory

## INITTAB (UTMPX)

**inittab-id**=*ID*, **inittab-line**=*tty*
:   Write a UTMPX record on start so that **who**(1) and friends see
    the session. *ID* is up to 4 characters; *tty* is the TTY name.

## PLATFORM KEYWORDS

**keyword**=[*-*]*platform* [...]
:   OpenRC-style platform gate: the service is not loaded when any
    listed platform is the detected one. Every entry is a skip entry —
    a leading `-` (or OpenRC's `no` prefix) is accepted and stripped,
    so `docker`, `-docker` and `nodocker` mean the same. Platforms:
    `docker`, `podman`, `lxc`, `systemd-nspawn`, `openvz`, `vserver`,
    `rkt`, `uml`, `wsl`, `xen0`, `xenu`, `kvm`, `qemu`, `vmware`,
    `microsoft`, `oracle` (VirtualBox), `bochs`. The form without `=`
    (`keyword -docker`) is accepted too. The daemon's auto-detection
    can be overridden with **slinit**(8) `--sys`.

## CONSUMER / PROVIDER

**provides**=*name*
:   Register *name* as an alias for this service. Other services may
    `depends-on:` *name* and resolve to this one — but only once this
    service has been loaded; before that, the loader looks for a file
    called *name*.

**consumer-of**=*service*
:   Consume the output of *service*: its stdout/stderr pipe becomes
    this service's stdin. *service* must be a **process**,
    **bgprocess** or **scripted** service with **log-type**=*pipe*,
    and can have only one consumer. Accepts `:` or `=`.

    The pipe belongs to *service* for as long as it is loaded, not to
    one run of it: stopping and starting *service* does not close it,
    so this service keeps reading across its restarts. Unloading
    *service* while this one stays loaded hands the pipe to a
    placeholder, and loading *service* again hands it back, as dinit
    does (since 3.21.0; before, the pipe closed whenever *service*
    stopped, so a consumer such as **cat** read end-of-file and exited,
    and *service* could not be unloaded at all).

## TTY CLUSTER (console services)

For getty-style services that connect to a specific TTY. All knobs
except **tty-path** are no-ops without it. When **tty-path** is
set, slinit opens the device with *O_RDWR|O_NOCTTY*, wires it as
stdin/stdout/stderr, and makes the child session-leader with the
tty on fds 0-2. The tty becomes its controlling terminal only with
**options**=*unmask-intr*; otherwise the child is shielded from
keyboard signals. If the tty cannot be opened (including an
unresolvable **@console**), the service starts with the daemon's own
stdio instead of failing, and the log says so (since 4.24.0). Wins
over **options**=*runs-on-console* / *starts-on-console* when both
are set — a getty configures a specific tty and doesn't want
`/dev/console` instead.

**tty-path**=*path*
:   Absolute path to a TTY device (e.g. `/dev/tty1`, `/dev/ttyS0`),
    or the special sentinel **@console**. When set to **@console**,
    slinit resolves the value at service-start time by reading
    */sys/class/tty/console/active* and picking the last (highest-
    priority) entry — the same tty */dev/console* redirects to and
    where kernel oops messages land. Lets one service description
    boot the right getty across VGA and serial installs of the same
    image without patching per-target. If sysfs is unmounted or the
    file is empty, the tty cannot be resolved and the fallback above
    applies. finit-parity (finit spawns a getty per console
    when multiple are active — slinit resolves to the primary; run
    a second service pointed at the other tty if both are needed).

**tty-columns**=*N*, **tty-rows**=*N*
:   Terminal winsize via *TIOCSWINSZ*. Both must be set together —
    single-axis winsize is ill-defined.

**tty-vhangup**=*yes*|*no*
:   Hang up *tty-path* before the service gets it (**ioctl**(2)
    *TIOCVHANGUP*, as systemd's *TTYVHangup=*): every process still
    holding the terminal — a previous login session, say — loses it.
    The tty is then reopened for the service. It is hung up again each
    time the service stops (since 4.15.0), as systemd does, so what the
    service left behind loses it too. Best-effort: without
    *CAP_SYS_ADMIN* the hangup is skipped and the service still gets
    its tty.

**tty-vt-disallocate**=*yes*|*no*
:   For `/dev/ttyN` (virtual terminals), call
    `ioctl(/dev/tty0, VT_DISALLOCATE, N)` BEFORE open so the
    subsequent open reallocates a fresh VT with clean screen
    buffer / escape mode. Silently skipped on non-VT paths
    (serial ports, ptys, `/dev/console`). Each time the service stops
    (since 4.22.0) the VT is deallocated again, as systemd's
    *TTYVTDisallocate=* does, and what cannot be, the VT on the screen or
    a terminal that is no VT, is cleared with its scrollback, so the next
    user does not read what this one did.

**tty-reset**=*yes*|*no*
:   Write ESC c (RIS — Reset to Initial State) so prior escape
    mode / color state / cursor position doesn't leak in. Since 4.22.0
    this is systemd's *TTYReset=* in full: the line settings (raw mode, no
    echo, special characters) go back to the usual ones and pending input
    is dropped, a VT goes back to text mode and the default keyboard mode,
    and the same is done each time the service stops, so a program killed
    in raw or graphics mode does not leave the terminal unusable. After
    the stop a soft reset is written, which keeps what is on the screen.
    The speed and the other hardware settings of a serial line are not
    touched.

Load-bearing ordering: (1) VT_DISALLOCATE first — frees the VT
number, next open reallocates clean. (2) Open TTY. (3) Hang up
(**tty-vhangup**), then reopen. (4) Reset — after vhangup so it lands on fresh
state. (5) Winsize — after reset (reset would clobber it).

## D-BUS INTEGRATION

**bus-name**=*org.example.MyService*
:   The well-known D-Bus name the service acquires. The service is
    *STARTING* until the name has an owner on the bus, and what depends on
    it waits as long: systemd's **BusName=** with **Type=dbus**. For a
    **type** = *process* service without a **ready-check-command** of its
    own, which goes first.

    Since 4.24.0 **slinit** runs **slinitctl wait-bus-name** for this, one
    process that listens to the bus until the name appears, as the service's
    **run-as** user and with the service's environment. It waits for a bus
    that is not up yet or that is started again, does not start an
    activatable service of that name, and ends with the wait. When the name
    has not appeared within **start-timeout** the start fails; with
    **start-timeout** = *0* the wait has no end. The bus daemon itself needs
    no **bus-name**; its own name, *org.freedesktop.DBus*, has an owner as
    soon as the bus answers.

    On a system with no D-Bus at all the service is started at once, with a
    warning, so one file serves both kinds of system. That is one where, as
    the service starts, no *dbus-daemon*, *dbus-broker* or *dbus-send* is
    installed (in the usual directories or the service's **PATH**), no
    service *dbus*, *dbus-daemon*, *dbus-broker* or *messagebus* is loaded,
    the bus has no socket, and the service's environment has no address of
    it. With any of these the bus is waited for.

    Before 4.24.0, or where **slinitctl** is not installed, cannot be run or
    is of an older version (the log says so), the name is looked up with `dbus-send` every **ready-check-interval** (100 ms
    without one), and nothing is waited for where that is not in
    */usr/bin*, */bin* or */usr/local/bin*.

    The name is only waited for at the start. systemd also takes a
    **Type=dbus** service for ended, and stops it, when it loses the name
    later; slinit does not. A **healthcheck-command** can watch for that.

    A name has at least two elements separated by dots, each of letters,
    digits, *_* and *-* and not beginning with a digit, and at most 255
    characters. Anything else is an error, a unique name (*:1.42*) too.

**bus-name-scope**=*system*|*session*
:   The bus of **bus-name**. *system*, the default, is the one at
    `$DBUS_SYSTEM_BUS_ADDRESS`, without that
    */run/dbus/system_bus_socket*; *session* the one at
    `$DBUS_SESSION_BUS_ADDRESS`, without that `$XDG_RUNTIME_DIR/bus`, or
    */run/user/UID/bus*.

**bus-policy**=*talk*|*see*|*own*
:   Accepted-noop for config-parity. systemd removed **BusPolicy=**
    around v242 alongside the abandoned kdbus effort; the field is
    parsed so legacy unit-file copy-paste doesn't fail, but the
    runtime ignores it.

## CREDENTIALS (systemd-style)

Credentials are made available inside the service as read-only
files under *$CREDENTIALS_DIRECTORY* (a fresh per-service tmpfs
mounted at `/run/credentials/<name>/`).

**load-credential**=*NAME*:*PATH*, **load-credential**=*NAME*[:*CREDENTIAL*]
:   Copy the file at *PATH* into the credentials directory as
    *NAME*. Repeatable via *+=*.

    Without a */* it is not a file but the name of a credential (since
    4.25.0), as in systemd's **LoadCredential=**: *CREDENTIAL*, or *NAME*
    when there is none, is looked up at every start in the places
    **import-credential** searches. One that is nowhere does not keep the
    service from starting: it goes without, or with a **set-credential**
    of the same name written before it, which so gives a default. Before
    4.25.0 *NAME* alone was an error, and a *PATH* without a */* was a
    file in the root directory; write */file* for that.

**set-credential**=*NAME*:*VALUE*
:   Write the literal *VALUE* as *NAME*. No shell escape
    interpretation — use **load-credential** for binary data.

**import-credential**=*GLOB*[:*NEWNAME*]
:   Glob pattern matched in slinit's own credentials
    (`$CREDENTIALS_DIRECTORY`, or for PID 1 the ones the machine was
    started with, see *System credentials* in **slinit**(8)),
    then in the credential stores */etc/credstore*,
    */run/credstore*, */usr/local/lib/credstore* and
    */usr/lib/credstore*, in that order — the stores
    **condition-credential** searches. Each match adds a credential
    named by its file name; the first directory that has a name wins,
    and an import never replaces a **load-credential** or
    **set-credential** of the same name. The *.encrypted* stores are
    not searched: slinit cannot decrypt. *SYSTEM_CREDSTORE*, if set,
    replaces the store list with one directory. Silent on empty match
    sets per systemd's best-effort semantics. The glob is expanded
    when the service is loaded; reload it to pick up new credstore
    files. Before 3.7.0 only */etc/credstore* was searched. In a name, or
    a glob with one trailing *\**, a backslash is part of the name, as in
    systemd (since 4.21.0); in any other glob it escapes what follows.

    A *:NEWNAME* after the pattern (since 4.15.0) renames what it
    imports, as systemd's **ImportCredential=**GLOB:NEWNAME does:
    *import-credential = my.original.cred:my.renamed.cred* makes that one
    credential available as *my.renamed.cred*, and *my.original.\*:my.renamed.*
    makes every *my.original.xxx* available as *my.renamed.xxx*, the
    name replaced up to the trailing *\**. With a rename the pattern must
    be a credential name or a glob with one trailing *\**, as in systemd,
    and *NEWNAME* a credential name; a value that is not, such as
    *a?b:c*, is warned about and left out, and the service loads. Before
    4.15.0 a colon was part of the pattern, which could match only a
    file with a colon in its name; one now reads as a rename. When two
    imports end up with the same name the first is kept.

## OTHER RUNNER-SIDE SETTINGS

**coredump-filter**=*mask*
:   Mask written to `/proc/self/coredump_filter`, read as the kernel
    reads it: *0x33* is hex, *51* decimal (a systemd unit's bare number is
    hex, and the converter writes it with *0x*). A value that is no
    number is a load error (since 4.1.0; it failed each start before);
    inherited across fork+exec so the child sees it.

**timer-slack-nsec**=*N*
:   **prctl**(2) *PR_SET_TIMERSLACK*. 0 = leave untouched (kernel
    default 50µs).

**memory-ksm**=*yes*|*no*
:   Opt this process's anonymous pages into KSM merging via
    **prctl**(2) *PR_SET_MEMORY_MERGE*. Kernel 6.4+ required;
    older kernels fail-close.

**keyring-mode**=*inherit*|*private*|*shared* (since 4.1.0)
:   The service's session keyring (keyrings(7)). *inherit* (the
    default) leaves it the one slinit runs with, shared with every
    other service; *private* gives it a new anonymous one, so keys it
    adds stay its own; *shared* also links its user's keyring into it.
    Made by **slinit-runner** as the service's user, before any
    syscall filter. Best effort, as in systemd: where the kernel has no
    keyrings, a container's syscall filter refuses **keyctl**(2) or the
    user is over its key quota, the service starts with the keyring it
    inherited, and the runner says so. systemd's **KeyringMode=**, whose default for a
    system service is *private*.

**memory-thp**=*madvise*|*never*|*always*
:   Only *never* has an effect (**prctl**(2) *PR_SET_THP_DISABLE*);
    *madvise* and *always* keep the system-wide THP policy.

**ignore-sigpipe**=*yes*|*no*
:   Install *SIG_IGN* for **SIGPIPE** (systemd default). Explicit
    *no* restores the shell/runit default (*SIG_DFL*, terminate
    on write-to-closed-pipe).

**personality**=*x86-64*|*x86_64*|*x86*|*linux32*|*arm*|*arm64*|*aarch64*
:   **personality**(2) domain: the 64-bit names select *PER_LINUX*,
    *x86*, *arm* and *linux32* select *PER_LINUX32*. Numeric values
    are rejected.

**remove-ipc**=*yes*|*no*
:   When the service's process has ended, remove the IPC objects the
    service's UID owns, as systemd's **RemoveIPC=**: System V shared
    memory, semaphores and message queues (listed in
    `/proc/sysvipc/{shm,msg,sem}`), and the files below `/dev/shm` and
    `/dev/mqueue`. Shared memory that a process still has attached is
    left, and so is a file system mounted below `/dev/shm`; at most
    100000 entries of each directory are looked at, and what cannot be
    removed is logged. Up to 4.21.1 the owner was read from the wrong
    column for shared memory and message queues. UID 0 is skipped
    by design (would clobber shared system state). Applies to
    **type**=*process* only.

**utmp-mode**=*init*|*login*|*user*
:   Picks the *ut_type* for the utmp record when **inittab-id**
    is set (INIT_PROCESS / LOGIN_PROCESS / USER_PROCESS).

**guess-main-pid**=*yes*|*no*
:   For **type**=*bgprocess* without a **pid-file**: scan the
    delegated cgroup's *cgroup.procs* and pick the lowest non-
    self pid as the daemon. Uses the service's effective cgroup:
    **cgroup**, else **slice**, else the daemon's **\--cgroup-path**
    default.

**notify-access**=*main*|*all*|*exec*|*none*
:   Who may send sd_notify messages (*ready-notification = sd-notify*).
    *main*: the main process only. *exec* and *all*: the main process
    and its descendants (a script's **slinit-notify**, a worker); slinit
    cannot tell the processes of other exec lines from them, so the two
    are the same here. The sender is read from the kernel's credentials
    on each message; one from anyone else is dropped. *none* turns
    notification off, so a config that carries **ready-notification**
    but wants to opt out need not remove it. The service can change it
    while it runs with *NOTIFYACCESS=*, until its next start (since
    4.14.0). With a pipe (*pipefd:*, *pipevar:*) only a process holding
    the write end can write, whatever this says. See *doc/sd-notify.md*
    for every message and what slinit does with it, *MAINPID=* (a new
    main process) among them.

**open-file**=*PATH*[:*FDNAME*[:*OPTIONS*]]
:   Pre-open a file at *PATH*, pass its fd to the child via the
    same *LISTEN_FDS* + *LISTEN_FDNAMES* range as **socket-listen**
    and fd-store handoffs. *OPTIONS* is a comma-separated subset
    of {*read-only*, *append*, *truncate*, *graceful*}. *graceful*
    falls back to `/dev/null` on open failure so the fd slot
    stays stable. An unknown option fails the start (it is not
    caught at parse time). *PATH* must be absolute, *FDNAME*
    defaults to its basename, and without options the file is opened
    read-write and created (mode 0644) if absent. Repeatable via
    *+=*.

    When a Unix socket is at *PATH*, slinit connects to it and passes
    the connection, as systemd's **OpenFile=** does (since 4.22.0;
    before, the start failed); with *read-only* the connection is shut
    down for writing. slinit does not wait for the other side: a socket
    nobody listens on, or whose queue is full, is a failed open.

## CGROUP (additional settings)

**cpuset-partition**=*root*|*isolated*|*member*
:   Cgroup v2 `cpuset.cpus.partition` value. The kernel takes the write
    also when it cannot make the partition, for one that shares a CPU or
    sits below a cgroup that is no partition itself; since 4.24.0 the
    service's log says so at the start, with the kernel's reason. The
    service runs all the same, on CPUs that are not isolated.

**startup-allowed-cpus**=*LIST*, **startup-allowed-memory-nodes**=*LIST*
:   systemd's **StartupAllowedCPUs=** and **StartupAllowedMemoryNodes=**:
    `cpuset.cpus` / `cpuset.mems` (a list of numbers and ranges, as
    `0-3,5`) while the system boots and shuts down, as
    **startup-cpu-weight** below, retuned in a running service like the
    weights. The steady value is **cgroup-cpuset-cpus** /
    **cgroup-cpuset-mems**, or, without one, the empty set: the parent
    cgroup's CPUs and nodes, as systemd lifts the restriction (in a
    running service, on a kernel that refuses the empty set there,
    every possible CPU, which comes to the same). Like the weights,
    **cpuset.cpus** is changed in a running service when the boot ends
    and when a shutdown begins; **cpuset.mems**, like the memory
    values, only when a service starts (systemd retunes it too, but the
    write moves the service's memory and blocks PID 1 until it is
    done). A service with **cpuset-partition** and no
    **cgroup-cpuset-cpus** keeps its startup CPUs: an empty set would
    make the partition invalid. Until
    4.6.0 the startup value held only until the service itself reached
    STARTED, also for a start long after the boot, and for good with
    no steady value.

**startup-cpu-weight**=*N* (since 4.6.0)
:   systemd's **StartupCPUWeight=**: the `cpu.weight` (1..10000) the
    service's cgroup has while the system boots (until the boot service
    reaches STARTED) and again once a shutdown begins. In between it
    has its **cgroup-cpu-weight**, or the kernel's default (100) when
    it sets none: a service started during the boot gets the startup
    value and is retuned when the boot finishes, a running service is
    retuned when a shutdown begins, and one started after the boot gets
    the steady value from the start. As in systemd, only the weights
    are changed in a running service; the memory values below are
    written only when a service starts (lowering **memory.max** under a
    running service would make the kernel OOM-kill in it), so a service
    started during the boot keeps them until it restarts. Only the
    start of the service's main process (or its start command) gets the
    startup values; a **stop-command** or **reload-command** runs with
    the plain ones. A boot service that fails ends the boot as well. A
    service with a startup weight and no **cgroup-** weight of its own
    gets the kernel's default weight written when it starts after the
    boot and when the boot ends, so a **cgroup** path shared with
    another service gets that default too. Only a cgroup of the service's own
    (**slice** or **cgroup**) is written: in the shared default cgroup
    the startup values are not applied. A weight that **slinitctl
    set-property** changed during the boot is kept when the boot ends
    (only a weight still at its startup value is retuned, so one set
    to exactly the startup value is retuned too), as systemd's
    runtime **CPUWeight=** takes over then; a shutdown writes the
    startup weight over it, as systemd does. A system with no boot
    service (a container) has no boot phase: the values then hold only
    during a shutdown. The same holds for the settings below.

**startup-io-weight**=*N* (since 4.6.0)
:   systemd's **StartupIOWeight=**: `io.weight` (1..10000) as
    **startup-cpu-weight**; steady value **cgroup-io-weight** or 100.

**startup-memory-high**=*V* (since 4.6.0)
:   systemd's **StartupMemoryHigh=**: `memory.high` as
    **startup-cpu-weight**, the value as the cgroup file takes it
    (bytes, `max`); steady value **cgroup-memory-high** or `max`.

**startup-memory-low**=*V* (since 4.6.0)
:   systemd's **StartupMemoryLow=**: `memory.low`; steady value
    **cgroup-memory-low** or 0.

**startup-memory-max**=*V* (since 4.6.0)
:   systemd's **StartupMemoryMax=**: `memory.max`; steady value
    **cgroup-memory-max** or `max`.

**startup-swap-max**=*V* (since 4.6.0)
:   systemd's **StartupMemorySwapMax=**: `memory.swap.max`; steady
    value **cgroup-swap-max** or `max`.

**cache-directory-quota**, **logs-directory-quota**, **state-directory-quota**=*bytes*
:   Filesystem quota bytes on the auto-managed service directories.
    Suffix K/M/G/T (base 1024). Currently RECORDED but not applied
    — the **quotactl**(2) *Q_XSETQLIM* path is deferred pending a
    working xfs/ext4 test environment.

**cache-directory-accounting**, **logs-directory-accounting**, **state-directory-accounting**=*yes*|*no*
:   Enable quota accounting. Recorded (no-op apply, per above).

## EXAMPLE

A long-running web server that depends on the network and ships its
log through a shared logger:

    type = process
    description = nginx HTTP server
    command = /usr/sbin/nginx -g "daemon off;"
    working-dir = /

    depends-on: network
    waits-for:  mysql
    after:      filesystems

    restart = on-failure
    restart-delay = 1
    restart-delay-step = 1s
    restart-delay-cap = 30s
    stop-timeout = 10

    run-as = www-data:www-data
    capabilities = cap_net_bind_service
    options = no-new-privs

    cgroup = /sys/fs/cgroup/web/nginx
    cgroup-memory-high = 1G
    cgroup-cpu-weight = 200

    shared-logger = web-logger

A scripted one-shot that mounts a network share once milestones are
reached:

    type = scripted
    description = mount /srv

    depends-ms: network
    after: filesystems

    command = /usr/bin/mount /srv
    stop-command = /usr/bin/umount /srv

    required-dirs = /srv
    keyword = -docker -lxc

## SEE ALSO

**slinit**(8), **slinitctl**(8), **slinit-check**(8),
**slinit-monitor**(8).

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
