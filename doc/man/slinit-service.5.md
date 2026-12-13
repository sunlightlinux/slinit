% SLINIT-SERVICE(5) slinit | Sunlight Linux
% Ionut Nechita
% 2026-07-20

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
**job-timeout-sec**, **restart-delay-step**, **restart-delay-cap** and
**restart-randomized-delay** accept either.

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
    it runs as root without them.

**finish-command**=[**+**]*program* [*args*...]
:   Runit-style: a program executed *after* **command** exits, before
    a possible restart. It runs as the service's **run-as** user, or as
    root with the **+** prefix (since 4.0.3).

    The exit is acted on — the service restarted, stopped or failed —
    only once it has finished, as systemd does with *ExecStopPost=*. It
    runs outside slinit's scheduling lock (since 4.0.3; before, every
    other service's starts and stops waited for it), and a stop that
    arrives while it runs waits for it too.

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
    falls back to slinit's own credentials (root, under PID 1). That
    goes for a service with a **stop-command** and no start command too
    (before, it started without the look-up, and the stop-command ran as
    slinit's own user when the user had not been there at load).

**supplementary-groups**=*grp1* [*grp2*...]
:   Space-separated list of group names (or numeric GIDs) installed
    as the child's supplementary group set before the **run-as** drop.
    Accepts `+=` to accumulate across lines. Unresolvable names are
    logged and skipped; numeric fallback allows namespace-managed
    GIDs with no `/etc/group` entry. Without **run-as** a service of
    root's, and its hooks, get these groups as well, as in systemd (since
    4.0.7; before, the setting did nothing then). A user's own slinit,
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

    The store lives in slinit's memory — a daemon restart loses
    everything, matching systemd. `0` (default) disables the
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
    service's cgroup either.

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
    (since 4.0.7). **kill-all-on-stop** or **kill-mode** =
    *control-group* ends such processes with the service. While a UID
    is held this way the directories it was given, closed at the stop,
    are still its service's (since 4.0.7): another **dynamic-user**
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
    A mount point inside the directory is not crossed (systemd
    crosses it): what is mounted there, the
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
    inside the directory: one that has a name
    elsewhere may be another service's file linked in, keeps its
    owner, and one warning gives the number of such files.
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
    only the directory's group does not cause a re-own. (since 4.0.7)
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
    whose UID lies in the pool's range). A take-over that cannot be completed fails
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
    a directory that a root service took over. (since 4.0.7)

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
    directory there.

    A re-own and a take-over run in slinit itself, before the
    service's process exists: they last as long as the tree is large,
    **start-timeout** does not bound them, and slinit starts and
    stops no other service meanwhile. They also run, with the same
    outcome on failure, when a stop-command of the
    service is started, since that prepares the directories as the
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
    kept). A stop-command of a running service is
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
    **dynamic-user**. (since 4.0.7)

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

    Versions up to 4.0.6 gave the directory to the dynamic UID. A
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

    Not covered: a configuration directory that a version up to 4.0.6
    gave to a pool UID is restored only by a start of a service that
    names it (to *root* with **dynamic-user**, to the service's own
    user without). One whose service was removed or is never started
    stays a pool UID's (a restore that did not finish leaves a mark
    that is acted on by a **dynamic-user** start only), and one
    that was chowned back to root by hand is not looked into: check
    the tree yourself, `find /etc/`*name*` -uid +61183 -uid -65520`
    lists what the pool's UIDs own. During a restore a process of the
    old UID keeps writing through descriptors it already holds, and
    can create files in a subdirectory of another owner that other
    can write. A service
    with no cgroup of its own (neither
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
    takes over nothing in these cases: a directory closed by a build
    of this line made after 4.0.6 and before 4.0.7 that was not the
    stopping UID's, or for a re-own that did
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
    It cannot be combined with the filesystem sandbox (**private-tmp**,
    **protect-system**, **protect-home**, the **\*-paths** options,
    **protect-proc**, **proc-subset**, **temporary-filesystem**) or with
    **protect-kernel-tunables**, **-modules**, **-logs**,
    **protect-control-groups** and **protect-hostname**: those apply to the host's paths, not the
    jail's, and the service refuses to load. With a sandbox option set,
    the jail is entered by slinit-runner, after its own setup.

**new-session**=*yes*|*no*
:   Place the service in a new POSIX session (`setsid`).

**lock-file**=*path*
:   Acquire an exclusive flock on *path* before exec; fail if held.
    Useful for "only one instance ever" semantics. **type**=*process*
    only; on any other type it is ignored, with a warning at load.
    (since 4.0.7) The file is opened as **logfile** is: never through a
    symbolic link a user other than root (or a user instance's own
    user) could have planted on *path*.

**umask**=*octal*
:   Initial umask for the service. Defaults to slinit's umask.

**term-signal**=*signal*
:   Signal sent on stop. Defaults to *TERM*. Aliases: **termsignal**
    (dinit), **stopsig** (OpenRC).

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
**cron-command**, **health-check-command**, **unhealthy-command**,
**env-generator**, **log-processor**) take no prefix and run as the
service's **run-as** user.

## ENVIRONMENT

**env-file**=*path*
:   Read additional *KEY*=*VALUE* assignments from *path* before
    exec. Same syntax as **slinit**(8)'s **\--env-file**. A file larger
    than 1 MiB is logged and not read.

**env-dir**=*directory*
:   Read environment from `envdir`-style directory (one variable per
    file; filename is the variable name, contents the value). An
    empty file removes the variable. **process** services only. A
    directory with more than 4096 entries, or 1 MiB of names and values,
    is not read, and a value longer than 128 KiB is left out; both are
    logged.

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
    **env-file** variables and **slinitctl setenv** variables (not to
    **env-dir** / **env-generator** output, which is merged
    afterwards). When set, only listed names are forwarded to the
    child. Empty value = drop
    everything. **SLINIT_SERVICENAME** and **SLINIT_SERVICEDSCDIR**
    are always forwarded regardless (dinit-compat query env vars), and
    so is the inherited **PATH**, as systemd's **PassEnvironment=**
    leaves the manager's PATH alone; **unset-environment** can still
    remove it.
    Repeatable via *+=*. Systemd **PassEnvironment=**.

**unset-environment**=*NAME*...
:   Explicit unset list; runs after **pass-environment** so a
    broad allow can be paired with a targeted strip.

**exec-search-path**=*path*
:   Override `PATH=` for the child. Replaces an existing PATH=
    entry rather than appending, so operators don't have to chase
    which duplicate wins.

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

**setenv** is also exposed at runtime via **slinitctl**(8).

The variables **SLINIT_SERVICENAME** and **SLINIT_SERVICEDSCDIR** are
always set in the service environment (see **slinit**(8)).

## DEPENDENCIES

slinit supports seven dependency kinds. These keys take the **:**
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

**stop-when-unneeded**=*yes*|*no*
:   When *yes*, the service stops as soon as no dependent needs it
    anymore. Mirrors systemd's **StopWhenUnneeded=**. Default *no*
    (the service stays up until explicitly stopped or shutdown).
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
    looping on an unknown.

    **normal-exit** still shadows every mode, and
    **restart-force-exit-status** still overrides all of them.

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
    such a service starts, since both would read the console (since 4.0.7;
    before, once the boot service had started).

    A service waiting for its dependencies does not count as busy, nor does
    another in this same wait. One that stays in *STARTING* by design, such
    as a **triggered** service, holds it back for the whole five seconds.
    The wait is a timer in *STARTING*, as for **start-delay**, and comes
    before it; a stop arriving during it cancels the start.

**hook-timeout**=*duration*
:   (since 3.0.5) How long each hook of a `type = process`
    service may run: **pre-start-command**, **post-start-command**,
    **finish-command**, **pre-stop-hook** and **control-command-**\*,
    and the **env-generator**. Default five seconds. It does not bound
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
:   Delay before a restart attempt. Default *0.2* seconds; *0*
    restarts at once (since 3.20.0; before, an explicit *0* was ignored).

**restart-delay-step**=*duration*
:   If non-zero, delay grows by this step on each consecutive failure.

**restart-delay-cap**=*duration*
:   Upper bound on the restart delay.

**restart-limit-interval**=*duration*, **restart-limit-count**=*N*
:   Rate-limit: more than *N* failures inside this window puts the
    service into the *failed* state. Defaults are *10* seconds and *3*
    failures; a count of *0* means no limit. Each one keeps its default
    when only the other is given (since 3.20.0; before, giving only the
    interval set the count to *0*, so restarts were unlimited). A
    service with restart-limit-count *N* thus runs *N*+1 times inside
    the window (from 3.14.0 through 4.0.4 each failure was counted twice,
    so *N* allowed only *N*/2 restarts, rounded up).

**start-limit-action**=*none*|*reboot*|*poweroff*|*halt*|*exit*
:   System-level action when the restart limit is exhausted. *none*
    (default) leaves the service *failed* without touching the rest
    of the system; the other values route through the same shutdown
    machinery as **failure-action** (see SYSTEM ACTIONS). Distinct
    from **failure-action** — start-limit-action fires only on
    restart-loop exhaustion, not on the first failure. Mirrors
    systemd's **StartLimitAction=**.

**job-timeout-sec**=*duration*
:   Hard cap on how long a start or stop transition may take before
    the transition is aborted and the service is forced into the
    corresponding failure state. Distinct from **start-timeout** /
    **stop-timeout**, which time out only the child process; this
    covers the entire dependency-resolution + child-lifecycle window
    (e.g. dependencies stuck in STARTING, ready-notification never
    received). `0` (default) disables. Mirrors systemd's
    **JobTimeoutSec=**.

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
    start. **runtime-max-sec** requires a unit (*30s*, *5m*);
    **runtime-randomized-extra** takes decimal seconds. **runtime-randomized-extra** adds fleet jitter so a
    thousand identical services don't all hit the runtime cap at
    the same wallclock instant.

**restart-force-exit-status**=*STATUS*...
:   Exit codes that FORCE a restart even when **restart** = *no* or
    **on-failure** would normally suppress it. Complements
    **normal-exit** (which suppresses restart). Signal tokens are
    not accepted here — signals go through the autoRestart /
    RestartAlways path. Repeatable via *+=*.

**restart-mode**=*normal*|*direct*
:   *direct* skips the dependent-restart cascade — dependents keep
    running through the parent's restart cycle. Useful for helper
    services whose consumers can tolerate a brief unavailability
    without being recycled themselves. *normal* (default) preserves
    the historical cascade.

**restart-kill-signal**=*SIGNAL*
:   Signal used when the current stop is part of a restart cycle
    (vs a plain stop). Falls back to **term-signal** when unset.

**kill-mode**=*process*|*control-group*|*mixed*|*none*
:   Which processes get signalled on stop.

    - *process* (default, matches slinit's historical behaviour):
      signal only the main pid.
    - *control-group*: signal every process in the cgroup +
      escalation. Equivalent to *options=kill-all-on-stop*.
    - *mixed*: primary signal to the main pid, final-signal to the
      whole cgroup at escalation.
    - *none*: skip the primary signal entirely. The service is
      expected to notice the stop request through some other
      channel; the stop-timeout still fires to escalate.

**final-kill-signal**=*SIGNAL*
:   Signal used at the final escalation stage (default *SIGKILL*).

**survive-final-kill-signal**=*yes*|*no*
:   Opts out of the final SIGKILL escalation entirely. Rare;
    documented for specialised containers where the operator
    manages hard-stop through some other mechanism.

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
    Overrides **timeout-abort-sec** when set to *abort* or *kill*.

**exit-type**=*main*|*cgroup*
:   With *cgroup* the service is not considered stopped when the
    main pid exits — slinit polls *cgroup.events* every 200ms and
    only transitions to STOPPED when the delegated cgroup drains
    (30s cap). Useful when the entry-point fork-exec's a real
    worker and returns immediately.

## SYSTEM ACTIONS (appliance basics)

When a service reaches STOPPED, slinit can optionally trigger a
system-level transition depending on whether the stop was a failure
or a clean finish. Operator-issued stops (**slinitctl stop**) never
trigger either action.

**failure-action**=*none*|*reboot*|*poweroff*|*halt*|*exit*
:   Action when the service ends in a failure state: start failed,
    process exited non-zero / on a non-administrative signal, the
    restart limit was exhausted, or a start-time timeout fired.

**success-action**=*none*|*reboot*|*poweroff*|*halt*|*exit*
:   Action when the service finishes cleanly: the process exited 0
    after reaching *started*, and no auto-restart is configured.
    Mostly useful for oneshot scripted services that drive a state
    transition the operator wants the whole system to follow.

**reboot-argument**=*string*
:   Argument forwarded to **reboot**(2) when the chosen action is
    *reboot*. Currently parsed and logged; kernel handoff via
    LINUX_REBOOT_CMD_RESTART2 is a follow-up.

**runtime-max-sec**=*duration*
:   Hard cap on the total time the service may stay in STARTED.
    When the timer fires the service is asked to stop via the same
    path an operator stop uses (so **stop-command** runs and
    **stop-timeout** / SIGKILL escalation still apply). Useful for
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
    PID walk as fallback.

    The watcher samples **<cgroup>/memory.events** once per second
    while the service is STARTED; *continue* is a no-op and arms no
    watcher. Requires a cgroup — **cgroup** (alias **run-in-cgroup**),
    **slice**, or the daemon's **\--cgroup-path** default; otherwise
    the policy is parsed and stored but cannot fire.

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
    **log-type=file** when not set explicitly. (since 4.0.7) The file,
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
    (*root:foo 0770*, a sticky */tmp*); in one only root can write it
    opens. So is a symbolic link of root's with more than one hard
    link in a group- or other-writable directory, which that user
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

**log-type**=*none*|*file*|*buffer*|*pipe*|*command*
:   *none*: drop output; *file*: append to **logfile**; *buffer*:
    keep an in-memory ring buffer (queryable via **slinitctl
    catlog**); *pipe*: pipe to a service declaring **consumer-of** this one, or
    to **shared-logger** when that is set; *command*: pipe to
    **output-logger** / **error-logger**.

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
    a configured **logfile**.

**log-rate-limit-interval**=*duration*, **log-rate-limit-burst**=*N*
:   Token-bucket rate limit for the log pipeline. At most *N* lines
    are kept per *duration* window; excess lines are dropped and a
    single notice is emitted when the limit first engages. Both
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
    **log-type=command**.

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
    timer. If no keepalive arrives within *duration*, slinit declares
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

No symbolic link is followed below the directory's root (*/run*,
*/var/lib* and the others; a link in the root itself, such as a
*/var/log* on another disk, is followed), except one root made directly
in the root, for a directory that is not the leaf (*/var/lib/foo* ->
*/data/foo* with **state-directory** = *foo/bar*), as systemd follows
it. Any other link there fails the start, and a **runtime-directory**
behind one is not removed at stop; until 4.0.6 such a link was followed
when only root could write its directory, so a link a service left in
its own directory had slinit create, chown or remove a directory
elsewhere.

**runtime-directory**=*name*...
:   Created under */run*. **Removed when the service stops** (subject
    to **runtime-directory-preserve**). A file system mounted inside it
    is left as it is, and the directories above it with it, which is
    logged (earlier releases emptied it). A bind mount from the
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
:   Mode for the corresponding directories (default *0755*).

**runtime-directory-preserve**=*no*|*yes*|*restart*
:   *no* (default) removes **runtime-directory** every time the service
    stops; *restart* keeps it across a restart but removes it on a full
    stop; *yes* never removes it.

## FILESYSTEM SANDBOX (Linux)

systemd-style declarative filesystem isolation. Any stanza below implies
a private mount namespace — slinit auto-OR's *CLONE_NEWNS* into the
clone flags and **slinit-runner** sets up the requested mounts there
before exec'ing the service. The host filesystem is untouched.

**Where the paths may lie** (since 4.0.7). The paths of
**temporary-filesystem**, **bind-paths** and **bind-read-only-paths**
(source and destination), **read-write-paths**, **read-only-paths** and
**inaccessible-paths** are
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
removed again. Before 4.0.7 the kernel followed every link, so a
service with a **run-as** user and a mount target below a directory of
that user's could, by putting a link there, have its next start mount
an empty tmpfs or a directory of its own over */etc* in its namespace,
or create directories anywhere as root. The service's user can still
make the start fail that way: keep mount targets out of directories
the service's user can write where you can.

The settings of this section need */proc* mounted where the service
starts (the mounts are made through */proc/self/fd*, and the mount
table is read from */proc/self/mountinfo*). Without it the start fails
(since 4.0.7); no setting is skipped. The service's own settings may
hide */proc* (**inaccessible-paths** = */proc*, a
**temporary-filesystem** or a bind on it): the runner keeps what it
needs open from before, and the order of the entries does not matter.
For a mount the runner steps into its */proc/self/fd* and back. If
the directory it was started in cannot be opened or entered again (root
is refused in a user's FUSE mount), the service starts in */*, as it
does when that directory is hidden by the sandbox, and a relative
**working-dir** fails the start instead of being taken from */*.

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
    mounts. */run* is read-only too (as in systemd 263; until
    4.0.6 it was excepted, and a strict service could write the host's
    */run*). Under any level the service's own **runtime-directory**,
    **state-directory**, **cache-directory** and **logs-directory** stay
    writable, as systemd keeps them; **configuration-directory** does
    not. **slinit-runner** makes each of them a mount point
    of its own before anything is made read-only, opening it by
    descriptor and following no symbolic link below its root (*/var/lib*
    and the others; a link in the root itself, such as a */var/log* on
    another disk, is followed), except one root made directly in the
    root, for a directory that is not the leaf (*/var/lib/foo* ->
    */data/foo* with **state-directory** = *foo/bar*), as systemd
    follows it; PID 1 creates and removes them by the same rule: any
    other link there fails the start, so a link the
    service left in its own directory cannot make another path writable
    at its next start. The mounts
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
    `+=`. A path that does not exist is skipped. */* is refused (since
    4.0.7): an empty mount on the root directory hides nothing, since
    every absolute path passes under it.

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
    if missing. Repeatable with `+=`. A *dst* of */* is refused (since
    4.0.7), here and for **bind-read-only-paths** and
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
    0755 unless *options* says otherwise, as systemd's is (until
    4.0.6 it had the kernel's default, 1777, writable by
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

**system-call-filter**=*item*...
:   Each *item* is one of: a syscall name (e.g. *openat*; every x86_64
    syscall is known), a group token (e.g. *@system-service*), or a
    leading **~** prefix *only on the first item* to switch from
    allowlist (default) to denylist mode. The list is composable with
    `+=` across multiple lines. Unknown syscall names or groups are
    rejected at parse time. Equivalent to systemd's
    **SystemCallFilter=**.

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
    *arm*. Syscalls issued from any other architecture take the kill
    action, mirroring systemd's **SystemCallArchitectures=**. Unlike
    systemd, which filters each listed architecture with that
    architecture's own syscall numbers, slinit filters only the native
    one: a call through another listed architecture (*x86* on an x86-64
    host) is refused with the **system-call-error-number** action,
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
through a foreign ABI (a 32-bit or, since 4.0.3, an x32 call on x86-64)
is still killed.
**system-call-error-number** does not apply to these filters. slinit
knows syscall numbers on x86-64 only: on another architecture a knob
that installs a seccomp filter fails the start rather than run the
service unprotected (since 4.0.3; before, the filter refused nothing).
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
    **ProtectClock=** also makes the RTC devices read-only through the
    device cgroup controller, which slinit does not do.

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

**restrict-namespaces**=*yes*|*no*
:   Deny **unshare**(2) / **setns**(2) / **clone**(2) when the flags
    include any *CLONE_NEW\** bit, and **setns**(2) with an *nstype*
    of 0, which joins whatever namespace the descriptor names.
    **clone3**(2) keeps its flags behind a user pointer, so it fails
    with *ENOSYS*: glibc and others then fall back to **clone**(2),
    which is checked, so threads still work. Equivalent to systemd's
    **RestrictNamespaces=** (yes/no form; per-namespace allow-list
    not shipped).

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
    *AF_* optional); before 4.0.7 only ten were, and a service naming
    another, such as *AF_QIPCRTR* or *AF_ALG*, did not start. Use numbers
    for any other family. An unknown name is not caught at parse time —
    it fails the start.

**memory-deny-write-execute**=*yes*|*no*
:   **prctl**(2) *PR_SET_MDWE* with *PR_MDWE_REFUSE_EXEC_GAIN*.
    Kernel 6.3+ required; older kernels return *EINVAL* and slinit
    fail-closes to match the operator's stated intent. Since 4.0.7 a
    seccomp filter also refuses **shmat**(2) with *SHM_EXEC* (*EPERM*),
    which the kernel check does not cover; it applies on x86-64 only,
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
:   Create the corresponding new namespace before exec.

    With **namespace-user** a path of the sandbox settings
    (**read-write-paths**, **bind-paths** and the others) may go through
    a symbolic link only where the map has root of slinit's own
    namespace as the owner of the link and of its directory. All other
    owners show alike there, and one of them may be a user who made the
    link to lead the sandbox elsewhere; the start fails and names the
    link. Where slinit runs in a container whose root file system belongs
    to a user outside it, that includes the system's own links: write
    */run* for */var/run*. (Since 4.0.7; before, such links were
    followed.)

**namespace-uid-map**=*inside*:*outside*:*count*, **namespace-gid-map**=*inside*:*outside*:*count*
:   ID mappings written into */proc/PID/uid_map* and */proc/PID/gid_map*
    when **namespace-user=yes**; *count* must be positive. Several
    mappings may be given with `+=`; a plain `=` replaces the list.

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
    directories stay the pool UID's. A map without the ID the service is
    to run as fails the start. A hook, which runs outside the namespace,
    is the host's user of the **run-as** number. (Since 4.0.7; before, a
    service without **run-as** whose map left slinit's user out kept
    running as it on the host, and the files went to the host's user of
    the **run-as** number.)

## CGROUPS (cgroup v2)

**cgroup**=*path* (alias **run-in-cgroup**)
:   Absolute cgroup v2 directory the service is moved into before
    exec; it must lie under */sys/fs/cgroup* and is created if
    missing. A path outside it is not rejected at load: the start
    logs a warning and the service runs without the cgroup. When
    neither **cgroup** nor **slice** is set, the daemon's
    **\--cgroup-path** is used.

**slice**=*name*
:   Hierarchical parent, systemd-style. With no **cgroup** of its own the
    service runs in */sys/fs/cgroup/*\<slice\>*/*\<service\>, so a family
    of services can be capped together by setting limits on the slice
    without editing any of them. Nested slices are written as a path
    (`system.slice/database.slice`), where systemd encodes nesting in the
    name with dashes; **slinit-systemd-convert**(8) and the direct unit
    loader translate `Slice=user-1000.slice` into
    `user.slice/user-1000.slice` for you.

**delegate**=*yes*|*no*|*controller* [*controller*...] (since 2.6.0)
:   Hand this service's own cgroup subtree to the service, so a payload
    that manages cgroups itself — a container runtime, a worker pool that
    caps its workers, a nested service manager — can create and configure
    children inside it. Default *no*. A controller list is the narrower
    and usually better answer: `delegate = memory pids` says what the
    payload may do, where *yes* grants whatever the parent happens to
    offer and so changes meaning when the parent does.

    What slinit does: creates the cgroup, enables the named controllers in
    the **parent's** *cgroup.subtree_control* so they are available inside
    the service's cgroup, and — when the service runs unprivileged
    (**run-as**) — chowns the cgroup directory, *cgroup.procs*,
    *cgroup.subtree_control* and *cgroup.threads* to that user. Nothing
    else is chowned, so the payload can manage its subtree without being
    able to rewrite the limits set on it.

    What the payload must do: move its own processes into a child cgroup
    before enabling controllers in its *cgroup.subtree_control*. The
    kernel refuses that write while the cgroup holds processes, and the
    service's main process is in it, so slinit cannot do this on the
    payload's behalf. This is cgroup v2's "no inner processes" rule and
    delegation is the point at which it becomes the payload's problem.

    The service's user can freeze the cgroups he makes in the delegated
    one. A process of another service that starts in such a cgroup (an
    explicit **cgroup** inside one another user controls) therefore
    begins in slinit's own cgroup, in **slinit-runner**, and is moved
    before it runs the command: a freeze holds that process and not
    slinit. Without **slinit-runner** it is moved only after it has
    started. A cgroup namespace cannot be made there, and such a service
    is refused.

    On stop, a delegated cgroup is reclaimed together with the children
    the payload left behind, deepest first. Each removal is still an
    *rmdir*, so anything that still holds processes is left exactly as it
    was. Without this a payload that exits untidily would leak one set of
    directories per restart, since an *rmdir* of the parent can never
    succeed again.

    Processes that outlive the main one keep a stop from removing the
    cgroup. The next start does it first, when nothing runs there any more.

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
    service drop to **SCHED_OTHER**. Default *yes*. Only set *no* if
    you have a specific reason — e.g. a service that uses worker
    threads via a privileged thread pool you want to keep at RT
    priority. Note: Linux applies the reset *only across fork*, not
    across **execve**(2).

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
    Every mode except *local* and *default* requires **numa-nodes**.

**numa-nodes**=*list*
:   Comma- or hyphen-spec like *0-3* or *0,2,4*. Required for every
    mempolicy except *local* and *default*, which reject it.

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

    A capability outside the bounding set is not passed on to the
    service either: it leaves the inheritable and ambient sets too,
    with a warning when **capabilities** had named it (until 4.0.6 a
    service without **run-as** kept it). What slinit itself has in its
    inheritable set, as in some containers, is limited to the bounding
    set too. The capabilities that **protect-kernel-modules**,
    **protect-kernel-logs** and **protect-clock** take out of the
    bounding set are treated the same way.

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
      the main process.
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
    * **export-service-name** — export *SERVICE* (legacy alias for *SLINIT_SERVICENAME*).
    * **sub-vars** — variable substitution in command args (always on; accepted for parity).

## SOCKET ACTIVATION

**socket-listen**=*path*|*tcp*[*4*|*6*]**:**\ *host*:*port*|*udp*[*4*|*6*]**:**\ *host*:*port*
:   Listen on *path* (Unix socket) or, with a *tcp:* / *udp:* prefix, on
    a host and port — e.g. *tcp:0.0.0.0:8080*, *udp6:[::1]:9000*. The
    listening fd is passed to the service via the **LISTEN_FDS** /
    **LISTEN_PID** convention. Use `+=` for multiple sockets, which
    yields *LISTEN_FDS=N* in declaration order.
    (since 4.0.7) The directory of a socket *path* is resolved, and a
    stale socket in it removed, without following a symbolic link owned
    by a user other than root (or a user instance's own user), or one
    pointing out of such a user's directory, so a service user cannot
    have root remove and replace a socket of the same name elsewhere;
    such a link fails the start with an error naming it. After the bind,
    the start also fails, the socket closed and nothing removed or given
    a mode or owner, unless the file at *path* is the one the socket was
    bound to (as the kernel's unix_diag reports it, or, without it,
    owned by slinit's user) and has a single link: a directory on the
    path replaced by a link during the bind. The socket then left in
    that link's target is not removed, as reaching it means following
    the link; remove it by hand.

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

    **Requires a stream socket-listen.** A *udp:* listener has no accept
    call, so the combination is a load error instead of a directive that
    could never fire.

    Combines with the security directives in the expected order:
    **slinit-runner**(8) wraps the helper, so seccomp filters, the
    capability bounding set, namespaces and **run-as** are inherited by
    every per-connection instance.

    Each instance's stderr is the client's socket, which is inetd
    behaviour and worth knowing before using this on a chatty program.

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
    service listens again the same way. **slinitctl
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
    serving one client per launch survives a burst of clients. From
    there **restart** applies as to any failure.

    Socket activation applies to **type**=*process* only.

**socket-permissions**=*octal*, **socket-uid**=*N*, **socket-gid**=*N*
:   Mode and ownership of the listening socket. Unix sockets only; both
    ids default to *-1*, meaning slinit leaves ownership alone.

## PATH-BASED ACTIVATION

slinit can start a service when a filesystem condition is met, in the
spirit of systemd path units. The four stanzas are **mutually
exclusive** — at most one may appear per service. Each path must be
absolute. Activation is one-shot: after the trigger fires the watch is
re-armed only when the service returns to **STOPPED**.

If the configured path (or its parent, for **start-on-path-exists**)
does not exist at load time, slinit logs a warning and skips the
watch; the service remains startable via `slinitctl start`.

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
    error rather than a trigger that could never match.

    It is a **transition**, not a one-shot: an unmount followed by a
    remount fires it again. If the path is already mounted when the
    service loads, it fires then — "start when /mnt/data is mounted" is
    a statement about the state the service needs, and waiting for an
    unmount-remount cycle that may never come would be useless.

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
    service starts immediately; otherwise slinit watches the parent
    directory for *basename* to appear (via **IN_CREATE** /
    **IN_MOVED_TO**).

**start-on-path-changed**=*path*
:   Fire when *path* is written and closed (file) or has entries
    created/removed/renamed (directory). Uses **IN_CLOSE_WRITE** plus
    directory mutation events. A file's parent directory is also
    watched for the file's name, so replacing it by renaming another
    file over it, or removing it, also fires, and the trigger keeps
    working on the replacement.

**start-on-path-modified**=*path*
:   Like **start-on-path-changed** but also fires on every write
    (**IN_MODIFY**), not only on close.

**start-on-directory-not-empty**=*path*
:   *path* must be an existing directory. Fires when it contains at
    least one entry; if already non-empty at load, fires immediately.

## HEALTH CHECKS

**healthcheck-command**=*program* [*args*...]
:   Run *program* every **healthcheck-interval** after
    **healthcheck-delay**; each run is killed after one interval.
    After **healthcheck-max-failures** consecutive non-zero exits the
    process is stopped as having failed, exactly as when
    **watchdog-timeout** expires: hard dependents stop with it, and the
    **restart** policy decides whether it comes back (and its
    dependents with it). After a restart, checking starts over.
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
      `Mon..Fri 09:00`.
    - **Date pattern:** `YYYY-MM-DD`, or `MM-DD` with the year omitted
      (since 2.4.8), e.g. `*-*-1 00:00` (first of every month).
    - **Every field takes the same forms** (since 2.4.8 for the date
      fields, which previously accepted only `*` or a single number):
      `*` for any, a single value, a list `01,07`, an inclusive range
      `01..07`, a range with a step `08..18/2`, or a step from a start
      `01/7`. So `*-*-01..07 09:00` is 9am on the first week of every
      month, and `*:0/15` is every 15 minutes.
    - **Day counted from the end of the month** (since 2.4.8): `~1` is
      the last day, `~3..~1` the last three. `*-*-~01 23:00` runs at
      11pm on the 30th, 31st or 28th as the month requires — which is
      why it cannot be written as a fixed day.
    - **Timezone** (since 2.4.8): a trailing `UTC` or IANA zone name,
      as in `Mon..Fri 09:00 Europe/Bucharest`. Without one the
      expression is read in the daemon's local time. The zone database
      is compiled into slinit, so a name resolves even before
      `/usr/share/zoneinfo` is mounted.
    - **Omitted time** (since 2.4.8): a weekday-only or date-only
      expression means midnight. `Mon` is `Mon *-*-* 00:00:00`.

    **The year is a real constraint** (since 2.4.8). It used to be
    parsed and discarded, so `2027-01-01 00:00` fired every January 1st
    for ever; it now fires once and then has no next match.

    **Daylight saving.** When an expression names a zone, a fire time
    that does not exist there — the hour the clocks skip forward over —
    is passed over rather than substituted, so `03:30 Europe/Bucharest`
    simply does not run on the spring-forward day. In the repeated hour
    at the other transition it runs on the first occurrence only.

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
    normal schedule. Mirrors systemd's **Persistent=**.

    The last-run instant is written to `/var/lib/slinit/cron/`*service*
    after every run, atomically, so **catch-up survives a reboot** —
    which is the whole point, and which the documentation up to 2.4.7
    wrongly denied ("the persistence store is currently in-memory
    only"). It has been on disk since the directive shipped. In user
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
**mlockall**, **numa-mempolicy**, **memory-thp**, **debug**,
**coredump-filter**, **timer-slack-nsec**, **memory-ksm**,
**personality** and **ignore-sigpipe**.

If slinit cannot find the runner — it is looked for beside the slinit
binary, then on *PATH*, then in */usr/sbin*, */sbin* and
*/usr/local/sbin* — then **since 2.7.0**:

* a service asking for any **confinement** (seccomp, hardening, sandbox,
  LSM label, bounding caps, securebits, no-new-privs) **fails to start**, naming what
  is missing. A service whose configuration says it is confined and is not
  is a hole nobody sees; a service that does not start is an error somebody
  fixes.
* the rest — **mlockall**, **numa-mempolicy**, **memory-thp**, **debug**,
  **coredump-filter**, **timer-slack-nsec**, **memory-ksm**,
  **personality** and **ignore-sigpipe** — are **skipped with a message on the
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

Recognised predicates (each has both a `condition-` and an `assert-`
form):

**\*-path-exists**=*path*
:   *path* exists (any file type, symlinks followed).

**\*-path-exists-glob**=*pattern*
:   *pattern* matches at least one filesystem entry.

**\*-path-is-directory**=*path*
:   *path* exists and is a directory.

**\*-path-is-mount-point**=*path*
:   *path* is a filesystem mount point (its device id differs from its
    parent's).

**\*-file-not-empty**=*path*
:   *path* is a regular file with non-zero size.

**\*-directory-not-empty**=*path*
:   *path* is a directory with at least one entry.

**\*-kernel-command-line**=*token*
:   `/proc/cmdline` contains *token*. *token* may be a bare key
    (`quiet`) or a `key=value` pair.

**\*-virtualization**=[*kind*|`yes`|`no`]
:   Detect the running virtualization. Probe order: the `$container`
    env var (value used verbatim), `/proc/1/cgroup` (`docker`, `lxc`,
    `kubernetes`, `podman`), the cpuinfo `hypervisor` flag refined by
    DMI (`qemu`, `vmware`, `virtualbox`, `microsoft`, `xen`,
    `google`, else `vm`), then the WSL fingerprint (`wsl`). A KVM
    guest reports `qemu`; `kvm` is never returned. `yes` / empty
    matches any virtualization; `no` matches bare metal.

**\*-first-boot**[=`yes`|`no`]
:   `/etc/machine-id` is missing or `uninitialized`. Defaults to `yes`.

**\*-host**=*hostname*
:   System hostname matches *hostname* (case-insensitive).

**\*-security**=*lsm*
:   Named LSM or feature is active. Recognised: `selinux`, `apparmor`,
    `tomoyo`, `smack`, `ima`, `audit`, `measured-os` (a non-empty TPM
    measurement log) and `measured-uki` (the same, plus the sd-stub
    *StubPcrKernelImage* EFI variable).

**\*-needs-update**[=`yes`|`no`]
:   `/run/systemd/update-on-next-boot` or `/run/needs-update` exists.

**\*-ac-power**[=`yes`|`no`]
:   Reads `/sys/class/power_supply` to detect AC vs battery. With no
    power-supply class entries (server / VM) the system is assumed to
    be on AC.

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

**\*-fraction**=*TAG*:*PERCENT*
:   Staged rollout. An FNV-1a hash of the machine-id and *TAG* gives a
    bucket from 0.00 to 99.99; the predicate holds when the bucket is
    below *PERCENT* (decimals allowed). The same *(TAG, machine)* pair
    always produces the same decision. Fails when */etc/machine-id* is
    missing.

**\*-architecture**=*x86_64*|*x86*|*arm64*|*arm*|*ppc64-le*|...
:   Runtime CPU architecture, in systemd's spelling: `x86_64`, not
    `amd64`; `x86`, not `386`; `ppc64-le` and `mips64-le` for the
    little-endian 64-bit variants.

**\*-cpu-feature**=[*ARCH*.]*avx2*|*sha_ni*|...
:   Named cpuinfo flag present in `/proc/cpuinfo`. An *ARCH*`.`
    prefix (`x86_64.avx2`) restricts the check to that architecture;
    on any other it fails.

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
:   Module `name` appears in `/proc/modules`.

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
    service's), or in a system credential store: *credstore* and then
    *credstore.encrypted* under */etc*, */run*, */usr/local/lib* and
    */usr/lib*. Only existence is checked; a symlink counts without
    being followed, and a store the caller cannot read counts as not
    having it. Matches systemd's **ConditionCredential=** since v263;
    before 3.6.0 slinit looked in `$CREDENTIALS_DIRECTORY` only.

**\*-control-group-controller**=*memory*|*cpu*|*io*|...
:   Named cgroup v2 controller enabled in
    `/sys/fs/cgroup/cgroup.controllers`.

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

    For a **process** service it runs outside slinit's scheduling lock
    (since 4.0.3), with the service in *STARTING*, and so do the other
    predicates checked with it; before, every other service's starts
    and stops, and every **slinitctl** request, waited for it, for up
    to its 10 seconds. A stop that arrives meanwhile ends it, killing
    its process group, and the start ends there; a **reload** of the
    service is refused until it is done. The outcome is the same as
    before: skipped, failed or started. For the other service types it
    still runs inside the lock.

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
    assert-virtualization = qemu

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
stdio instead of failing. Wins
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
    The tty is then reopened for the service. Best-effort: without
    *CAP_SYS_ADMIN* the hangup is skipped and the service still gets
    its tty.

**tty-vt-disallocate**=*yes*|*no*
:   For `/dev/ttyN` (virtual terminals), call
    `ioctl(/dev/tty0, VT_DISALLOCATE, N)` BEFORE open so the
    subsequent open reallocates a fresh VT with clean screen
    buffer / escape mode. Silently skipped on non-VT paths
    (serial ports, ptys, `/dev/console`).

**tty-reset**=*yes*|*no*
:   Write ESC c (RIS — Reset to Initial State) so prior escape
    mode / color state / cursor position doesn't leak in.

Load-bearing ordering: (1) VT_DISALLOCATE first — frees the VT
number, next open reallocates clean. (2) Open TTY. (3) Hang up
(**tty-vhangup**), then reopen. (4) Reset — after vhangup so it lands on fresh
state. (5) Winsize — after reset (reset would clobber it).

## D-BUS INTEGRATION (dbus-optional)

**bus-name**=*org.example.MyService*
:   Well-known D-Bus name the service acquires. When set AND no
    explicit **ready-check-command** is configured AND `dbus-send`
    is found in */usr/bin*, */bin* or */usr/local/bin* at load time
    (**type**=*process* only), slinit auto-installs a shell one-
    liner that polls *NameHasOwner* via `dbus-send` (every 100 ms)
    as the readiness gate. On hosts without `dbus-send`, **bus-name**
    stays informational — one config file ports between "no
    D-Bus" appliance hosts and GNOME/KDE workstations without
    editing. slinit itself ships ZERO D-Bus client dependency.

**bus-name-scope**=*system*|*session*
:   Picks system bus (default, what GNOME/KDE/dbus-broker expose
    on `/run/dbus/system_bus_socket`) vs session bus
    (`$DBUS_SESSION_BUS_ADDRESS`).

**bus-policy**=*talk*|*see*|*own*
:   Accepted-noop for config-parity. systemd removed **BusPolicy=**
    around v242 alongside the abandoned kdbus effort; the field is
    parsed so legacy unit-file copy-paste doesn't fail, but the
    runtime ignores it.

## CREDENTIALS (systemd-style)

Credentials are made available inside the service as read-only
files under *$CREDENTIALS_DIRECTORY* (a fresh per-service tmpfs
mounted at `/run/credentials/<name>/`).

**load-credential**=*NAME*:*PATH*
:   Copy the file at *PATH* into the credentials directory as
    *NAME*. Repeatable via *+=*.

**set-credential**=*NAME*:*VALUE*
:   Write the literal *VALUE* as *NAME*. No shell escape
    interpretation — use **load-credential** for binary data.

**import-credential**=*GLOB*
:   Glob pattern matched in slinit's own `$CREDENTIALS_DIRECTORY`,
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
    files. Before 3.7.0 only */etc/credstore* was searched.

## OTHER RUNNER-SIDE SETTINGS

**coredump-filter**=*mask*
:   Hex or decimal mask written to `/proc/self/coredump_filter`;
    inherited across fork+exec so the child sees it.

**timer-slack-nsec**=*N*
:   **prctl**(2) *PR_SET_TIMERSLACK*. 0 = leave untouched (kernel
    default 50µs).

**memory-ksm**=*yes*|*no*
:   Opt this process's anonymous pages into KSM merging via
    **prctl**(2) *PR_SET_MEMORY_MERGE*. Kernel 6.4+ required;
    older kernels fail-close.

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
:   At stop, sweep POSIX shm under `/dev/shm/`, POSIX message
    queues under `/dev/mqueue/` and SysV IPC
    (parsed via `/proc/sysvipc/{shm,msg,sem}`) for objects owned
    by the service UID and release them via **shmctl**(2) /
    **msgctl**(2) / **semctl**(2) *IPC_RMID*. A shared memory segment
    another process still has attached is left alone. UID 0 is skipped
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
:   Restricts who can post to the readiness pipe. slinit's pipe-
    based notification (vs systemd's socket + SO_PEERCRED) makes
    *main/exec/all* intrinsically equivalent — only the child
    that inherited the write-end fd can post. *none* disables
    the pipe entirely so a config that carries
    **ready-notification** = ... but wants to opt out doesn't
    have to remove the other directive.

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

## CGROUP (additional settings)

**cpuset-partition**=*root*|*isolated*|*member*
:   Cgroup v2 `cpuset.cpus.partition` value.

**startup-allowed-cpus**=*SPEC*, **startup-allowed-memory-nodes**=*SPEC*
:   Cpuset used at cgroup creation. When set alongside the
    steady-state **cgroup-cpuset-cpus** / **cgroup-cpuset-mems**,
    slinit retunes the cgroup to the steady value after the
    service reaches STARTED. Without the steady-state counterpart,
    the startup value stays for the service's lifetime.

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
