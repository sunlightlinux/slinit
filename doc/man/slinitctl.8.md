% SLINITCTL 8 "2026-07-20" "slinit" "Sunlight Linux"

## NAME

slinitctl - control client for the slinit service manager

## SYNOPSIS

**slinitctl** [*global-options*] *command* [*command-options*] [*service-name*]

## DESCRIPTION

**slinitctl** is the command-line client for **slinit**(8). It connects to
the slinit control socket and issues a single command per invocation
(start, stop, query, configure, …). Replies are printed to stdout; errors
to stderr with a non-zero exit status.

A few commands (currently **enable**, **disable**) accept the **\--offline**
flag and operate directly on service files without contacting a running
daemon, which is useful at install time or in initramfs.

### dinit daemons

**slinitctl** can also control a **dinit** daemon. It recognises dinit at
connection time and speaks dinit's own control protocol for the commands the
two share — the whole of dinit's command set: **list**, **status**,
**start**, **stop**, **wake**, **release**, **restart**, **unpin**,
**unload**, **reload**, **enable**, **disable**, **trigger**, **untrigger**,
**signal**, **catlog**, **add-dep**, **rm-dep**, **setenv-global**,
**getallenv-global**, **shutdown**, and the queries behind **service-dirs**
and **load-mech**. **enable** and **disable** create and remove the
**waits-for.d** symlink on disk as **dinitctl**(8) does. Commands that are
slinit's own (**boot-time**, **pause**, **show**, **profiles**, the journal
commands, and the rest) report that a dinit daemon does not support them.
dinit's environment is global, so **setenv** and **getallenv** with a
service name are refused; use the **-global** forms.

## GLOBAL OPTIONS

Global options go before the command. Parsing stops at the first word
that is not one of them, and that word is the command; anything after it
is the command's own arguments, so a global option placed there is
rejected. The lifecycle flags are the exception:
**start**, **stop**, **restart**, **wake** and **release** also take
**\--no-wait**, **\--pin**, **\--force**/**-f** and
**\--ignore-unstarted** after the command, so `slinitctl stop --force db`
is `slinitctl --force stop db` (see *Service lifecycle*).

After the command, an argument that starts with **-** and is not one of
that command's options is a usage error (exit 2) that names the command
and the option, reported before the daemon is contacted (since 4.15.0;
before, it was taken as a service name, as in `status -x web`, or
ignored, as in `list --yaml`). **\--** ends the command's options: what
follows it is an argument even when it starts with **-** (a service
name may, as in dinit), and no flag is taken from it: `stop -- --pin`
stops a service called *\--pin*. A command whose own options are read
from all its arguments refuses a name after **\--** spelled as one of
them (`status -- -l`). A lone **-** is an argument, not an option.
**run**'s options also end at its command, whose own options follow.

systemctl's options that only shape its output are accepted after any
command but **run** (since 4.15.0) and before any command (since
4.21.0), and do nothing: **\--no-pager**, **\--no-legend**,
**\--plain**, **\--no-ask-password**, **\--no-reload**, **\--no-warn**,
**\--no-wall** (the last three since 4.25.0; the wall message is PID 1's,
and **slinit \--no-wall** turns it off), **-l** and **\--full** (where the
command has no option of that name); and, after the command only, **-a** and
**\--all** after the listing commands (**list**, **list-timers**,
**list-sockets**, **list-paths**, **list-unit-files**, **list5**), which
show every loaded service or file already, and **\--system** when the
instance spoken to is, or may be, the system one (a socket named by
**-p** or the environment); after the command it chooses nothing, so
with **-u**, or as a user without **-s**, it is refused. *command*
**\--help** lists them. **list-unit-files** has a **\--no-legend** of
its own, which leaves out its header and count (since 4.15.0). Options
that choose what systemctl acts on stay usage errors where slinitctl
has no meaning for them, with a word on what to type. **-q** and
**\--quiet** are taken after every command but **run** (since 4.25.0), as
before it: what reports a success is left out. **\--now**,
**\--failed**, **\--state**, **\--type** (**-t**), **\--property** and
**\--value** are taken before the command too (since 4.25.0), where
systemctl users put them, and passed to it; with no command,
**\--failed**, **\--state** and **\--type** list. **-p** before the
command names the socket. The refusals: **\--type**
(except after **list** and **list-unit-files**, which take it and
**\--state** since 4.15.0), **\--user** (before the command),
**\--no-block** after a command that waits for nothing (before the
command it is taken with any, since 4.21.0).

The commands that start or stop (**start**, **stop**, **restart**,
**wake**, **release**) also take **-q**/**\--quiet** and
**\--no-block** (**\--no-wait**) after the command, and the systemctl
verbs that restart (**try-restart**, **condrestart**,
**reload-or-restart**, **try-reload-or-restart**) also take
**\--no-wait**, **\--pin** and **\--force**/**-f** (since 4.15.0).

*command* **\--help**, *command* **-h**
:   Print the command's synopsis, what it does and its own options, and
    exit 0 (since 4.15.0). The shell completions offer the same options.

**-p** *path*, **\--socket-path** *path*, **\--socket-path=***path*
:   Path to the slinit control socket. Without it, *$DINIT_SOCKET_PATH*
    is used, then *$SLINIT_SOCKET_PATH*; failing both, the default is
    */run/slinit.socket* in system mode and *$XDG_RUNTIME_DIR/slinitctl*
    (or *$HOME/.slinitctl* when *XDG_RUNTIME_DIR* is unset) in user
    mode.

**-s**, **\--system**
:   Connect to the system service manager.

**-u**, **\--user**
:   Connect to the user service manager. This is the default for
    non-root users; root gets the system manager unless **-u** is
    given.

**-q**, **\--quiet**
:   Suppress informational output.

**\--no-wait**, **\--no-block**
:   For **start**, **stop** and **restart**, return as soon as the daemon
    has accepted the request instead of waiting for the service to reach
    **STARTED** or **STOPPED**, or fail. Also implies **\--quiet**.
    **\--no-block** is systemctl's name for it (before the command since
    4.21.0), as udev rules and hook scripts write it.

**-w** *SEC*, **\--wait** *SEC*, **\--wait=***SEC*
:   Fail with a timeout error if the daemon does not reply within
    *SEC* seconds. 0 (default) disables the CLI-side cap — the
    daemon's own start/stop/reload timeouts still apply. Mirrors
    **sv**(8) `-w SEC`: useful when scripting bulk operations against
    a daemon that might be pathologically slow, so the script can
    move on rather than block indefinitely. Note that a timeout only
    stops the CLI from waiting; the underlying operation may still
    complete server-side. For **wait-bus-name** it bounds the whole wait.

**\--pin**
:   For **start** and **stop**: pin the service in the requested state
    so that automatic restart / dependency-driven stop cannot move it.
    For **restart**, the pin is applied by the start half. Use
    **unpin** to clear.

**-f**, **\--force**
:   For **stop** and **restart**: stop the service even when it
    declares **refuse-manual-stop**, or is pinned started. Dependents
    are force-stopped along with it. The daemon refuses a forced stop of
    a pinned service, as **dinit**(8) does, so **dinitctl**(8) and the
    protocol are unchanged; **slinitctl** then removes the pin (as
    **unpin** does, persisted intent included), says so, and stops the
    service (since 4.14.0; before, the forced stop was accepted, did
    nothing, and **slinitctl** waited for good). A pin carried down from
    a pinned dependent is that dependent's and is not removed: the stop
    is refused, naming it; unpin the dependent.

**\--ignore-unstarted**
:   Accepted for **dinitctl**(8) compatibility. It changes nothing:
    **stop** and **restart** already succeed (exit 0, with an
    "already stopped" note unless **\--quiet**) when the service is
    not running.

**-o**, **\--offline**
:   For **enable** / **disable**: work directly on the service files
    without talking to a daemon. Only the link is made or removed:
    nothing is started or stopped, and **\--now** is refused.

**-d** *dir*, **\--services-dir** *dir*, **\--services-dir=***dir*
:   Service directory used by **\--offline** mode. Defaults to
    */etc/slinit.d* with **\--system**, and otherwise — root included —
    to *$XDG_CONFIG_HOME/slinit.d* or *$HOME/.config/slinit.d*. A
    relative path is resolved against the current directory. Without
    **\--offline**, **enable** and **disable** act on the daemon, and
    are refused when it does not load from *dir* (since 4.25.0).

**\--from** *service*, **\--from=***service*
:   For **enable** / **disable**: name of the *source* service the
    **waits-for** edge hangs from. Without it, the daemon uses the
    target's **@meta enable-via**, then the boot service (**boot**
    with **\--offline**).

**\--use-passed-cfd**
:   Take the control-socket file descriptor from the environment
    variable *SLINIT_CS_FD* instead of opening one. slinit sets it
    (and *DINIT_CS_FD*) for services declaring **options = pass-cs-fd**.

**\--dinit-compat**
:   For **disable**: use the dinit-compatible request (remove the
    dependency, then delete the symlink client-side) instead of the
    slinit-native single request, against a slinit daemon. It is not how
    **slinitctl** talks to a **dinit** daemon: that is detected when it
    connects, and dinit's own wire format is used then (see **dinit
    daemons** above, since 3.17.0).

**-h**, **\--help**
:   Show usage and exit.

**\--version**
:   Show version and exit.

## COMMANDS

### Service lifecycle

**start**, **stop**, **restart**, **wake** and **release** act on every
service named, in order, as **systemctl** does, and exit non-zero if any
of them failed; each name is still tried after an earlier one failed.
Their flags (**\--no-wait**, **\--pin**, **\--force**/**-f**,
**\--ignore-unstarted**) may come before the command or after it:
`slinitctl start --no-wait foo` is `slinitctl --no-wait start foo`.

**start** *service*...
:   Activate *service*. Starts dependencies as needed.

    Waits until *service* reaches a terminal state and exits non-zero
    if it did not come up, so `slinitctl start foo && ...` is safe to
    write. Pass **\--no-wait** to return as soon as the daemon has
    accepted the request.

    A **triggered** service is the one case where waiting is usually
    wrong: it stays in STARTING by design until **trigger** fires, so
    `slinitctl start` on one blocks until something else triggers it.
    Use **\--no-wait** there.

**wake** *service*...
:   Start *service* without marking it explicitly active, on behalf of
    its dependents: it succeeds only if at least one service that
    depends on it is started or starting, and the service then stays up
    only as long as such a dependent needs it. Refused for a
    stop-pinned service, and for a **manual** service that has not been
    started explicitly. Used to "rejoin" a previously released service.

**stop** *service*...
:   Stop *service*. Services with a hard dependency on it are stopped
    too; **waits-for** dependents lose the link and keep running.
    Refused for a service pinned started or declaring
    **refuse-manual-stop**, unless **\--force** is given.

    Waits until *service* has stopped (since 3.11.0), which can take its
    whole **stop-timeout**, and exits non-zero if the stop was cancelled
    by a start. Pass **\--no-wait** to return as soon as the daemon has
    accepted the request: a script run by the service itself must, as it
    would otherwise wait for its own end.

    The services stopped with it, those that were running and depended
    on it directly or through another, follow the *Service 'db' stopped.*
    line as *Also stopped: web, api* (since 4.15.0; not with
    **\--no-wait** or **\--quiet**, and not from a dinit daemon).

**release** *service*...
:   Remove explicit activation from *service*. Stops it iff no other
    active service still requires it.

**restart** *service*...
:   Stop *service*, wait until it has stopped, start it, and wait for the
    outcome (since 3.11.0), exiting non-zero if it did not come back up.
    **\--no-wait** sends the two requests back to back without waiting
    for either, as restart always did before. The services that depend
    on it and were up are stopped first and started again after it,
    and the services it depends on stay up (since 4.22.0). Dependents
    that wait for it to start go on waiting (since 4.23.0). A
    **restart-delay** does not apply to *service*; that of a dependent
    does to the dependent.

**try-restart** *service*..., **condrestart** *service*...
:   Restart *service* if it is started, and do nothing (exit 0) if it is
    not, as **systemctl try-restart** does (since 4.6.0). A package
    upgrade's hook wants this: it restarts what was running and leaves
    stopped what the administrator stopped, where **restart** would start
    it.

**reload-or-restart** *service*, **try-reload-or-restart** *service*, **force-reload** *service*
:   As **systemctl** (since 4.6.0): reload *service* — its
    **reload-signal** or **reload-command**, waited for as
    **reload-signal** waits — when it has one, otherwise restart it.
    **reload-or-restart** starts a service that is not started;
    **try-reload-or-restart** (and its old name **force-reload**) leaves
    it alone. Both take **-q** and **\--no-block** after the verb.

**set-environment** *KEY=VALUE*..., **unset-environment** *KEY*...
:   **setenv-global** and **unsetenv-global** for several variables at
    once, as **systemctl** spells them (since 4.6.0).

**import-environment** [*VAR*...]
:   Set the named variables of **slinitctl**'s own environment in the
    daemon's global environment, as **systemctl import-environment** does
    (since 4.14.0):
    how a desktop session hands *DISPLAY*, *WAYLAND\_DISPLAY*,
    *XDG\_CURRENT\_DESKTOP* and the like to the user instance before it
    starts the session's services. A *VAR* may be a shell glob
    (*XDG\_\**); one not set here is skipped. With no *VAR* the whole
    environment is imported, with a warning, as systemctl still does.
    Silent on success.

systemctl's **daemon-reload**, **show-environment**, **hibernate**,
**hybrid-sleep** and **kill** [**-s** *SIG* | **\--signal**=*SIG*] *service* are taken as
**reload-all**, **getallenv-global**, **suspend disk**, **suspend hybrid**
and **signal** *SIG* *service* (SIGTERM by default, with **signal**'s
**\--kill-whom**, also spelled *\--kill-whom main* and *\--kill-who*
since 4.15.0) (since 4.6.0). systemctl's **check** is
**is-active**, and **condreload** and **reload-or-try-restart** are
**try-reload-or-restart**, as systemctl maps them (since 4.15.0).

**signal** [**-l** | **\--list**] [**\--kill-whom**=*main*|*all*] *signal* *service*...
:   Send *signal* to the service's main process and the rest of its
    process group (only the main process with **options =
    signal-process-only**). **\--kill-whom**=*main* sends it to the main
    process alone (since 4.23.0), as **systemctl kill \--kill-whom=main**
    does, which is what a log rotation's HUP wants where a worker would
    die of it; *all* is the default. *control* is refused: slinitctl
    cannot single out a hook. A **control-command-**\**SIGNAL* of the
    service runs in place of the signal in both cases. A service that
    **remain-after-exit** keeps started without its process has the
    signal sent to what is left in its cgroup (since 4.25.0). *signal*
    may be a
    name (`HUP`, `TERM`, `USR1`, …) or a number. **-l** lists the
    accepted signal names. Each *service* named is signalled (since
    4.15.0; extra names used to be ignored), and the exit status is 1
    if any of them could not be.

**pause** *service*...
:   Send SIGSTOP to the service's process group (only the main process
    with **options = signal-process-only**), or run its
    **control-command-STOP** if it has one. The service remains in the
    *running* state from slinit's point of view. Only a service that is
    started or starting can be paused: one that is stopping is refused
    (a stop continues a paused process as it begins, with every
    **kill-mode**, and a pause after that would hold the stop until
    **stop-timeout**). Its **watchdog-timeout** and its
    **healthcheck-command** do not run while it is paused (since 4.22.0;
    before, they ended it).

**continue** *service*... (alias **cont**)
:   Counterpart to **pause**: send SIGCONT.

**freeze** *service*...
:   Freeze every process in the service's cgroup via the cgroup v2
    *cgroup.freeze* interface. Unlike **pause** (which sends
    SIGSTOP and can be observed / bypassed by the target), a
    frozen cgroup is opaque to the frozen processes — they are
    suspended by the kernel and cannot receive signals other than
    SIGKILL. Requires a configured **cgroup** for the service and
    cgroup v2. The service stays in *running* from slinit's
    perspective. Stopping it thaws it first, and a service that is
    stopping is not frozen (since 4.22.0), nor one whose cgroup slinit
    itself is in (since 4.25.0). Its **watchdog-timeout**
    does not run while it is frozen, and starts over at the thaw, and
    its **healthcheck-command** is not run (since 4.22.0; before, they
    ended it). Until it is thawed no
    command is started in its cgroup, so **reload-signal** fails for a
    service with a **reload-command**.

**thaw** *service*...
:   Counterpart to **freeze**: clear *cgroup.freeze*.

**once** *service*...
:   Like **start**, but for one run: the service is not restarted when
    it exits, whatever its restart policy. The next ordinary **start**
    goes by the policy again. Since 4.22.0 it is refused where **start**
    is: a service pinned stopped, masked, or with
    **refuse-manual-start**.

**unpin** *service*...
:   Clear a previous **\--pin** on *service*.

**run** [*flags*] **\--** *COMMAND* [*ARGS*...]
:   Spawn a transient one-shot service without writing a service
    file (systemd-run analogue). The description is written to the
    daemon's runtime service directory — */run/slinit.d* for a system
    instance, *$XDG_RUNTIME_DIR/slinit.d* for a user one, both tmpfs
    and emptied at reboot or logout — and the service is loaded and
    started via the standard code path.

    Flags:

    - **\--unit** *NAME*, **-u** *NAME* — transient unit name (default
      *run-\<rand-hex\>*). The name of another service, or of an earlier
      transient one that has not stopped, is refused (since 4.24.0).
    - **\--description** *STR*
    - **\--type** *process*|*scripted* (default *process*)
    - **\--service-type** *TYPE* (since 4.15.0, as are **-u**, **-E**,
      **-G**, **-q** and **-r**) — systemd-run's: *simple* and *exec*
      are *process*, *oneshot* is *scripted*. *forking* is refused (a
      **bgprocess** service needs a pid-file, which **run** does not
      set up), and so are *notify*, *notify-reload*, *dbus* and *idle*.
      Unlike a systemd *oneshot*, a scripted service stays started once
      its command has finished.
    - **-r**, **\--remain-after-exit** — keep the service started once
      its command has ended without a failure, until it is stopped
      (**remain-after-exit** = *yes*; since 4.25.0, before, refused). With
      **\--slice** what the command leaves running goes on until then
      too. A scripted service stays started anyway.
    - **-q**, **\--quiet** — print nothing but errors.
    - **\--slice** *NAME* — cgroup slice.
    - **\--nice** *N* — nice value (int).
    - **\--run-as** *USER*[:*GROUP*] — credential drop via
      **run-as =**.
    - **\--on-active** *DURATION* — one-shot timer form: sleep
      *DURATION* before exec'ing the target. Wraps the argv in
      */bin/sh -c 'sleep N && exec …'*. Accepts *5s* / *200ms* /
      *1h* / bare-integer-seconds. systemd-run's
      **\--on-active**.
    - **\--on-calendar** *SPEC* (since 4.14.0, as are the three
      below) — systemd-run's timer form: nothing
      runs now; the description gets **start-on-calendar =** *SPEC*
      and is only loaded, which arms it, and the command runs at each
      time *SPEC* names (the next one is printed). *SPEC* is checked
      with the daemon's own parser first. Cannot be combined with
      **\--on-active**, **\--wait** or **\--collect**.
    - **\--on-boot** *DURATION*, **\--on-startup** *DURATION*,
      **\--on-unit-active** *DURATION*, **\--on-unit-inactive**
      *DURATION*, **\--on-clock-change**, **\--on-timezone-change**,
      **\--timer-property** *KEY*=*VAL* (all since 4.25.0) —
      systemd-run's other timer options: the description is only loaded,
      with **start-on-boot-sec** and the like, as a *.timer* unit with
      those lines gives them. They go together, and with
      **\--on-calendar**, which **\--timer-property**
      (*RandomizedDelaySec=10min*, *Persistent=yes*) applies to as well. Not
      with **\--on-active**, whose timer form is
      **\--timer-property=OnActiveSec=***DURATION*.
    - **\--path-property** *KEY*=*VAL* (since 4.25.0) — systemd-run's:
      the command runs when a path does something, as with a *.path* unit
      of that line (*PathChanged=/etc/foo*, *PathExistsGlob=/run/jobs/\**);
      repeatable. With **\--service-type=oneshot** a changed path runs it
      again each time.
    - **\--working-directory** *DIR* — **working-dir =** *DIR*; *DIR*
      must be absolute. **\--same-dir**, **-d**: the directory
      **slinitctl** runs in, as systemd-run's.
    - **\--uid** *USER*, **\--gid** *GROUP* — systemd-run's spelling of
      **\--run-as** *USER*[:*GROUP*]; **\--gid** needs **\--uid**, and
      giving **\--run-as** too is a usage error.
    - **\--setenv** *VAR*[=*VAL*], **-E** *VAR*[=*VAL*] — repeatable; written to a
      companion *\<name\>.env* file and referenced via
      **env-file =**. A *VAR* with no *=VAL* takes the caller's value,
      the empty string when the caller has none, as systemd-run's
      (since 4.15.0).
    - **-p**, **\--property** *KEY*=*VAL* — repeatable. A
      kebab-case *KEY* is a slinit setting, passed through; a
      CamelCase one is a systemd [Service] property, as
      **systemd-run -p** takes it (*MemoryMax=500M*,
      *NoExecPaths=/*), mapped by the .service loader with its notes
      (since 4.6.0). An unknown one is refused, as systemd-run refuses
      it; one that sets a cgroup limit puts the service in
      *system.slice* unless **\--slice** names another, as
      systemd-run does, since a limit needs a cgroup of its own.
      A specifier for the unit's name or a path made of it (*%n*, *%i*,
      *%d*) is literal in a value, as it is for systemd-run.
    - **\--wait** — block until STARTED (or STOPPED for scripted).
      60s cap. Not systemd-run's **\--wait**, which waits for the
      service to end and reports how it did.
    - **\--collect**, **-G** — block until STOPPED, then unload + remove
      the transient description + .env sidecar. A scripted unit,
      which stays STARTED after its command has finished, is stopped
      at that point (since 4.0.3; before, it was waited for for ever).
      A *process* one with **-r** is not: it is there to be kept, so
      **\--collect** waits until something stops it.
      No cap; Ctrl-C is the escape hatch. systemd-run's **\--collect**
      only unloads the unit once it has stopped, even after a failure,
      and does not wait.

    The directory is taken from what the daemon reports it searches
    (**service-dirs**), so the file always lands where the daemon will
    find it. If the daemon searches neither — it was started with its
    own **\--services-dir**, or this client's *XDG_RUNTIME_DIR* differs
    from the daemon's — **run** refuses and lists the directories it
    does search.

    The service receives *COMMAND* and *ARGS* exactly as given: a
    **$** or backslash in them is escaped in the description file,
    not expanded (since 4.0.3 — before, *'HOME=$HOME'* arrived
    expanded and *'a\\b'* as *ab*). An argument containing a newline
    is refused, since the file cannot hold one. So is an option value
    with a line break (since 4.21.0): what followed it used to be read
    as a setting, or a variable, of its own.

    The transient service is started without waiting; **\--wait**
    and **\--collect** then poll its state. A failed start removes
    the description again.

### Status & queries

**list** (alias **ls**, **list-units**) [**\--failed**] [**\--tree**] [**\--state**=*STATE*[,...]] [**-t** *TYPE*[,...]] [**\--json**=*MODE* | **-j**] [*PATTERN*...]
:   List all loaded services and their state (started / stopped /
    starting / stopping / failed), by name (letters without their case). **\--failed** lists only the
    services that show a failure, each with its stop reason (since 4.6.0),
    as **systemctl \--failed** does.

    **\--tree** draws the list as trees: each service's line, and below
    it the services it depends on, by name at every level. The trees
    start at the services that no other loaded service depends on; with
    a *PATTERN*, at the services it matches. The edges are those of
    **list-dependencies**: *before* and *after* only order two starts
    and are left out. A service is drawn in full once; where it comes
    again, **(\*)** after its name says that what it depends on is
    drawn further up. **\--tree** takes patterns only: with
    **\--failed**, **\--state**, **-t** or **\--json** it is a usage
    error.

    As **systemctl list-units** (since 4.15.0): a *PATTERN* lists only
    the services whose name it matches, a shell glob (*web\**,
    *getty@tty?*; *NAME.service* matches *NAME*), several patterns
    any of them. **\--state** lists only the services in one of the
    states named, which are **show**'s *ActiveState*, *SubState* and
    *LoadState* words (*active*, *inactive*, *failed*, *activating*,
    *deactivating*; *running*, *exited*, *dead*, *start*, *stop*;
    *loaded*); a word no service has lists nothing, as in systemctl.
    With **\--state**, **\--failed** adds *failed* to the states and the
    list keeps its usual form. **-t**/**\--type** *service* lists every
    service, as every slinit unit is one; a list of only other systemd
    unit types (*socket*, *timer*, ...) lists nothing, and exits 0; a
    systemd load state is taken as **\--state**, as systemctl takes it;
    any other word is a usage error. They apply to **\--json** too.
    **-t** *help* and **\--state**=*help* print the words each takes,
    one per line, and exit 0, as systemctl's do (for
    **list-unit-files**, its STATE words); **-t** or **\--state** with
    no value is a usage error.

    **\--json**=*MODE* (or **\--json** *MODE*) prints one JSON array
    instead, one object per service (since 4.15.0): *MODE* is *pretty*,
    *short* (one line) or *off*; **-j** is *pretty* on a terminal and
    *short* otherwise, as in **slinit-loginctl**(1) and
    **slinit-hostnamectl**(1). With **\--failed**, only the failed ones.
    The keys, in lower case: *name*; *state*, the word **is-active**
    prints (*active*, *inactive*, *failed*, *activating*,
    *deactivating*); *slinit_state* (*started*, *stopped*, *starting*,
    *stopping*); *target* (*start* or *stop*); *type*; *pid*, while it
    has one; *marked_active* (*true* for the **[ ]** of the text,
    *false* for **{ }**); *has_console*; *stop_reason*, for a stopped
    service that did not stop normally (the name **\--failed** prints).
    A key with no value is left out, never *null*. Keys are not removed
    or renamed; new ones may appear (see **STABILITY.md**).

    **list \--json** is the form for scripts; the text is for people.

**list-timers** [*PATTERN*...] (since 4.1.0)
:   The loaded services with **start-on-calendar**, by the time each
    next runs: *NEXT*, *LEFT* (with "+ up to" a
    **start-on-calendar-randomized-delay**), *LAST* (the last calendar
    start, known for a **start-on-calendar-persistent** service),
    *SERVICE* and *CALENDAR*. The next time is reckoned by
    **slinitctl** from the expression, in its own time zone. Since
    4.14.0 it is moved by the service's
    **start-on-calendar-randomized-offset** (*CALENDAR* shows "+" the
    offset) and, with **start-on-calendar-fixed-random-delay**, by that
    delay, both as slinit computed them (read from **show**); a service
    with **start-on-clock-change** or **start-on-timezone-change** is
    listed too, with no time of its own for those. For the monotonic
    timers (**start-on-boot-sec**, **start-on-unit-active-sec**,
    **start-on-active-sec**, **start-on-unit-inactive-sec**) *NEXT* is
    the time slinit has armed, its delay in, and *LAST* the last start
    one of them made, both read from **show**
    (*MonotonicNextElapseTimestamp*, *MonotonicLastTriggerTimestamp*);
    a daemon that does not print them leaves **start-on-active-sec**
    with no *NEXT* and the monotonic timers with no *LAST*. A start whose
    calendar time has gone by and that waits for its randomized delay is
    shown with the time it is made, which **show** has as
    *OnCalendarPendingTimestamp* (since 4.22.0; before, *NEXT* was already
    the time after it).
    **systemctl list-timers** for slinit's calendar activation. Human
    oriented, like **status**. A *PATTERN* lists only the services whose
    name matches it, as for **list** (since 4.15.0; patterns used to be
    ignored), and so for **list-sockets** and **list-paths**.

**list-sockets** [*PATTERN*...]
:   The **socket-listen** listeners of the loaded services (since
    4.14.0), one line
    each, by address: *LISTEN* (the path, or the **tcp:**/**udp:** form
    as written), *TYPE*, the *SERVICE* the descriptor is passed to, and
    that service's *STATE*. **systemctl list-sockets**, where a socket
    unit and the service it activates are one slinit service. Read from
    **show**'s *SocketPath*/*SocketPaths*, so a path with a space in it
    is listed in pieces. Human oriented, like **status**.

**list-paths** [*PATTERN*...]
:   The **start-on-path-\*** watches of the loaded services (since
    4.14.0), one line each, by path: *PATH*, the *CONDITION* that starts
    the service in systemd's names (*PathExists*, *PathChanged*,
    *PathModified*, *DirectoryNotEmpty*), the *SERVICE* and its *STATE*.
    **systemctl list-paths**, where a *.path* unit and the service it
    starts are one slinit service. Read from **show**; a path holding
    " /" is listed in pieces. Human oriented, like **status**.

**whoami** [*pid*...]
:   The service each process belongs to, a name per line (since
    4.14.0); with no *pid*, slinitctl's own, so a script can ask which
    service runs it. **systemctl whoami**. A service with a cgroup of its
    own (*ControlGroup* in **show**) owns every process in it, the
    deepest such cgroup winning; a process outside them belongs to the
    service whose main process it is or descends from, if that service
    has no cgroup of its own (one that has keeps its processes there; a
    descendant moved out, as an sshd session's shell, is not its). A *pid* that
    belongs to no service is an error (exit 1), after the names of the
    others.

**status** [**-l** | **\--long** | **\--full**] [**\--json**=*MODE* | **-j**] [**-n** *N*] [*service*...]
:   With no *service*, the system's overview, as **systemctl status**
    begins: the state **is-system-running** answers, the services that
    make it *degraded*, how many services are loaded and started, and
    how long the boot service took to start. With several, each one's
    block in turn, a blank line apart (only the first was shown before).

    Print a multi-line status block for *service*. Human-oriented: the
    wording, colours and alignment are free to change between releases.
    Use **show** for anything a script reads. **-l** appends a
    *Details:* block with the service's full configuration. A running
    service that reported a status line with sd_notify's `STATUS=` has
    it printed as *Status:*, and an `ERRNO=` or `BUSERROR=` as *Error:*
    (since 4.6.0; **show** has them as *StatusText=*, *StatusErrno=* and
    *StatusBusError=*). A service the managed-oom monitor killed (see
    **slinit-service**(5), "Managed OOM kills") has an *OOM:* line with
    the last kill's time and reason and the number of kills, while it
    runs again or after it failed (since 4.14.0; **show** has them as
    *ManagedOOMKills=*, *ManagedOOMLastKillTimestamp=* and
    *ManagedOOMLastKillReason=*).

    **\--json**=*MODE* or **-j** (as for **list**) prints a JSON array
    with an object per *service* named, made from what the text is made
    from (since 4.15.0): *name*, *file* and *file_modified*,
    *description*, *author*, *version*, *usage*, *state*,
    *slinit_state*, *target* and *type* as **list \--json** has them,
    *since* (RFC 3339, UTC, to the second, the timestamp **show** has),
    *stop_reason* and *reason* (the *Reason:* line), *pid*,
    *status_text*, *status_errno*, *status_bus_error*, *oom_kills*,
    *oom_last_kill*, *oom_last_kill_reason*, *exit_status*,
    *bundle_members* (objects with *name* and *slinit_state*), *skipped*
    and *skip_reason*. Absent keys are left out, never *null*. The
    services that exist are printed even when another does not, and the
    exit status is then 1. It needs at least one *service*, and is not
    combined with **-l** (**show** prints every field). Over the
    read-only socket, for a user (since 4.17.0), it has only what that
    socket gives: *name*, *description*, *state*, *slinit_state*,
    *target*, *type*, *stop_reason* and *reason*; the other keys,
    *skipped* among them, are left out, and so is *type* when the
    service is asked for by an alias (that socket does not tell it
    then). The process list and log lines are text only.

    *Since:* is when the service entered its state, and how long ago:
    started, stopped, or asked to start while it is starting (since
    4.15.0; **show** has them as *ActiveEnterTimestamp=*,
    *InactiveEnterTimestamp=* and *StartRequestTimestamp=*). A stopped
    service that did not stop normally has a *Reason:* line saying why
    in words: its command could not be run (with the stage and errno),
    it failed to start or exited after it had started (with its exit
    status or signal), it timed out, or a dependency failed or
    restarted (since 4.15.0; **list \--failed** and **status5** print
    the reason's name). *Exit:* is printed only for a non-zero exit
    status; before 4.15.0 a service that never exited, or was killed by
    a signal, printed *Exit: -1*.

    A running service's processes follow, as **systemctl status**
    lists its cgroup: with a cgroup of its own (**show**'s
    *ControlGroup*), every process in it, a daemon that double-forked
    out of the main process's tree included; without one, the main
    process and its descendants, since the cgroup it runs in is shared
    (the daemon's, or for a user instance the login session's, which was
    listed whole before). Then the service's last journal lines, read
    with **slinit-journalctl**; when that has nothing, the last lines of
    its **log-type = buffer** output (**catlog** prints it all), with
    control characters shown as *?* so an escape sequence in a
    service's output does not act on the terminal.

    **-n** *N* / **\--lines**=*N* (since 4.15.0) shows the last *N* of
    those lines instead of 10; **-n 0** shows none, and asks for none. A
    process, bgprocess or scripted service that keeps no log status can
    read (no journal lines, and no **log-type = buffer** or **file**)
    has a *Log:* line saying so, as **catlog** does, rather than
    nothing (since 4.15.0).

**show** [**-l**] [**-p** *NAME*[,*NAME*]] [**\--value**] [**-P** *NAME*] *service*...
:   Dump the service's full configuration and live state as
    *Key=Value* lines, one per line, in the manner of **systemctl
    show**. Fields are grouped semantically — identity, state,
    timestamps, restart, kill, cgroup, security, dependencies, exec —
    rather than alphabetically, so a naked **show** reads top to
    bottom like a unit dump. Unset optional fields are omitted. With
    several services, each is shown, a blank line between them, as
    systemctl does (since 4.15.0; only the first used to be); the exit
    status is 1 if any of them could not be.

    The keys systemctl's scripts read come last (since 4.15.0), after
    every key slinit had before, in systemd's vocabulary:
    *NRestarts* (automatic restarts since slinit started),
    *NConsecutiveRestarts* (since 4.24.0; those since the service was
    last stable, see **stability-sec** in **slinit-service**(5)) and,
    where the service sets **stability-sec** or
    **restart-max-consecutive**, *StabilityUSec* (what is in force) and
    *RestartMaxConsecutive*; then
    *ActiveState* — always the word **is-active** prints, from the same
    function — and *SubState*: *running* (started, with a process),
    *exited* (started, with none: a scripted service whose command
    finished, an internal one), *start*, *stop*, *failed* or *dead*;
    *LoadState*, always *loaded* (a masked service, or one that does not
    parse, is never loaded); *Result*: *success*, or for a failed
    service *exit-code*, *signal*, *core-dump* (how the process ended),
    *timeout*, *resources* (its process could not be set up or run),
    *dependency* or *protocol* (failed with no exit status saying how,
    as under **failure-conditions**). *dependency* is slinit's own value,
    not one of systemd's service results: the service failed because a
    service it needs did, where systemd would leave the unit inactive
    with *Result=success* and give *dependency* only as its start job's
    result. *MainPID* (0 when no process runs), *ExecMainCode*
    and *ExecMainStatus* (how the main process last ended: si_code 1
    exited, 2 killed, 3 dumped, and the exit status or signal; 0 and 0
    while one runs or when none ran), *UnitFileState* (the word
    **is-enabled** prints, from the same directories, so **-d** chooses
    them; left out when it has none), *Names* (the service's name) and
    *NeedDaemonReload* (since 4.23.0): *yes* when **reload** would read
    something else: a file the service was loaded from (the description,
    its includes, overlays and override; or the unit, its socket, timer
    and path units and the drop-ins of each) was changed, removed or
    masked since, or there is a new one. Links in a *waits-for.d* or
    *.wants* directory do not count. It is left out when slinit cannot
    tell, as when a directory cannot be read. *FreezerState* (since 4.23.0), after *NRestarts*, is
    *frozen* or *running*, as the service's cgroup has it.
    *NRestarts* and *FreezerState* come from the daemon, so an older one
    does not print them; the others from the status replies, which a dinit daemon does
    not give.

    Known differences from systemd's values: a run that slinit itself
    killed (watchdog, **runtime-max-sec**, managed-oom) reads
    *Result=signal* where systemd says *watchdog* or *oom-kill*, and a
    service stopped by its restart limit reads *exit-code* (or how its
    last run ended) where systemd says *start-limit-hit*, as no flag
    tells the client either. During a restart delay a service that
    failed reads *ActiveState=failed* and *SubState=failed*, as
    **is-active** says, where systemd says *activating* and
    *auto-restart*. A service whose start was skipped for an unmet
    condition reads *active* and *exited* where systemd says *inactive*
    and *dead*.

    **-p**/**\--property** keeps the named keys, **\--value** prints
    the values alone and **-P** *NAME* is both, as **systemctl show** has
    them (since 4.6.0): `slinitctl show -P MainPID sshd`.

    This is the machine-readable surface: parse it with `awk -F=` or
    `grep '^Key='`, by key and never by line number. Keys are not
    removed or renamed within a major version, and new ones may
    appear — see **STABILITY.md**.

    **-l** / **\--long** is accepted and does nothing, since **show**
    already renders every field. It warns on stderr rather than
    swallowing the flag silently, so a scripter reaching for it out of
    **systemctl** habit notices and drops it.

**clean** [**\--what**=*kind*[,*kind*...]] *service*... (since 4.1.0)
:   Remove what a stopped service keeps between runs, as **systemctl
    clean**: the directories of its **runtime-directory**,
    **state-directory**, **cache-directory**, **logs-directory** and
    **configuration-directory** settings, and the descriptors in its fd
    store. *kind* is **runtime**, **state**, **cache**, **logs**,
    **configuration**, **fdstore** or **all**; **\--what** repeats and
    adds up, and an empty **\--what=** returns to the default,
    **runtime**,**cache**,**fdstore**: what the next start rebuilds.
    State, logs and configuration go only when named. A service that is
    not stopped, or waits out a **restart-delay**, is refused, since
    its process may hold them. Prints each path removed, or *nothing to
    clean*; exits non-zero if a service was refused or a removal failed.

        slinitctl clean --what=state,cache dnsmasq

**rusage** **self**|**children**|*service* (since 3.1.6)
:   Report resource usage as *Key=Value* lines, the same
    machine-readable shape as **show**. This is **launchctl
    getrusage**, with one scope launchd does not have.

    **self** is slinit's own usage, **getrusage(RUSAGE_SELF)**.

    **children** is **getrusage(RUSAGE_CHILDREN)**: the aggregate of
    every child slinit has reaped *and waited for*. Read that twice
    before using it. As PID 1 slinit reaps the whole system's orphans,
    so the total includes processes it never started and cannot name;
    and a service running right now has not been waited for, so it
    contributes nothing. For one service, ask for that service.

    *service* reads **/proc** for the service's main process. launchd
    has no equivalent — **getrusage** can only report a process's own
    usage or that of children already reaped, and slinit is neither of
    those for a service still running. The figures therefore cover
    **that one process, not the processes it forked**: a forking
    daemon's workers and a scripted service's grandchildren are
    outside them. Use the cgroup totals that **show** prints for a
    subtree figure. A service with no running process is an error, not
    a row of zeros.

    **Seven fields are missing on purpose.** The Linux kernel does not
    maintain *ru_ixrss*, *ru_idrss*, *ru_isrss*, *ru_nswap*,
    *ru_msgsnd*, *ru_msgrcv* or *ru_nsignals* — they are always zero.
    launchd prints all sixteen; slinit omits these and names them in a
    trailing comment, because a zero beside "swaps" or "signals
    received" is indistinguishable from a measurement and there would
    be no way to tell it from a real zero.

    An **Unavailable=** line names any remaining field this particular
    source could not supply, which is again not the same as zero:
    block-I/O counts have no per-live-task source, so a *service*
    query declares them rather than reporting none.

    *MaxRSSKiB* is kibibytes, as the kernel reports *ru_maxrss*; the
    two time fields are seconds. A service named **self** or
    **children** cannot be reached through this verb — the keywords
    win.

**is-started** *service*
:   Print the service's state and exit 0 iff it is **STARTED**, 1
    otherwise. The state is printed even with **\--quiet**; redirect
    stdout when only the exit status matters.

**is-active** *service*... (since 4.6.0)
:   **systemctl is-active**: for each service print *active*,
    *activating*, *deactivating*, *failed* or *inactive* (also for a
    service that does not exist), and exit 0 when at least one is active,
    3 otherwise. **\--quiet** prints nothing.

**is-enabled** *service*
:   Print *enabled* and exit 0 if *service* is enabled to start with
    the service it is enabled from — **boot**, its **enable-via**, or
    **\--from** — that is, if the link **enable** makes is in that
    service's *waits-for.d*; print *disabled* and exit 1 otherwise, and
    exit 4 when there is no such service, as **systemctl is-enabled**
    does (since 4.6.0), and also when the service's file does not parse
    or the service it is enabled from cannot be found. It reads the service directories (**-d**, else
    the ones the system daemon loads, */etc/slinit.d*, */run/slinit.d*,
    */usr/local/lib/slinit.d*, */lib/slinit.d*, in that order, or the
    user's) and never contacts the daemon, so it works before slinit
    runs, in a chroot or an image build. **-p** does not change where it
    looks: for a daemon started with **-d**, give the same **-d** (the
    daemon's own list is what **service-dirs** prints). A service found
    in none of them is reported with every directory searched (since
    4.15.0; only the last one was named before).

**is-system-running** [**\--wait**]
:   Print the system's state in one word, as **systemctl
    is-system-running** does (since 4.6.0): *starting* while the boot
    service has not reached **STARTED**, *running* once it has and no
    service shows a failure, *degraded* when one does (the failed
    services are named on stderr unless **\--quiet**), *stopping* during
    a shutdown. Exit 0 for *running* only. A boot service that failed to
    start is *degraded*, not *starting*. **\--wait** waits while the
    answer is *starting*, which is how a script or a CI job waits for the
    boot to finish, for at most **-w** *SECS* when given. Only the word
    goes to stdout.

    These systemctl-compatible verbs (**is-active**, **is-started**,
    **is-failed**, **is-enabled**, **try-restart**,
    **is-system-running**) also take **-q**/**\--quiet** and
    **\--no-block** after the verb, where systemctl users put them; with
    **\--quiet**, **is-active**, **is-enabled** and
    **is-system-running** print nothing and answer by exit status alone.

    A service may be named with systemd's **.service** suffix wherever
    the daemon looks it up: *NAME*.service is the service *NAME*, native
    or read from a systemd unit, as **systemctl** takes both names for
    the one unit. (Until then *NAME*.service of a systemd unit was
    loaded as a second service beside *NAME*, with its own copy of the
    daemon, and a native service did not answer to it.) A native
    description whose file really is called *NAME*.service keeps that
    name, and so does an init.d script: where a native *NAME* and such a
    *NAME*.service both exist they are two services. A native *NAME*
    beside a systemd unit *NAME*.service is the one service *NAME*, and
    the native description is the one loaded, under either name. The
    argument of a native template is not touched: where a description
    *tp* exists, *tp@x*.service is *tp* with the argument *x*.service,
    as it always was, and another instance than *tp@x*. With no native
    template of that name the instance is named as systemd names it
    (*getty@tty1*.service is *getty@tty1*). A second suffix is not
    taken off (*NAME*.service.service is not *NAME*). **status** prints the
    service's own name. The commands that read the directories
    themselves - **mask**, **unmask**, **is-enabled**, and **enable**
    and **disable** with **-o** - take the name the same way. A mask,
    an enable link or a pin made under *NAME*.service by an earlier
    release is honoured for the service *NAME*, and **unmask**,
    **disable** and **unpin** remove it under either name. So a link
    *NAME*.service to /dev/null in a service directory, which did
    nothing for *NAME* before 4.19.0, masks it. Where *NAME* and
    *NAME*.service are two services, each has its own mask, enable link
    and pin. Which of the two it is depends on the whole search path.
    Given **-d** *DIR*, **slinitctl** asks the daemon for its
    directories; where none that loads from *DIR* answers, and always
    with **-o**, **mask**, **unmask**, **enable** and **disable** change
    only the link of the name as typed, and **is-enabled** reads a link
    *NAME*.service as the service's. (Since 4.19.0.)

**is-failed** *service*
:   Exit 0 iff *service* failed: its last start failed, or it is
    stopped for a failure — a dependency that failed, a timeout, a
    process that could not be launched, or a process that ended after
    starting other than by exiting with 0. The service's
    **failure-conditions** can change the last of those (see
    slinit-service(5)). A service stopped on request has not failed.
    Prints *FAILED* in that case and the state otherwise, even with
    **\--quiet**.

    Before 3.8.0 the rule was "stopped with a non-zero exit status",
    read from a field that holds -1 for any process that did not exit
    by itself, so every service stopped on request was reported
    *FAILED*.

**reset-failed** [*service*... | **\--all**]
:   Clear the internal *start failed* mark, which **is-failed** and
    **status** report. The restart-limit counter is not touched. With
    **\--all**, or with no argument at all (since 4.15.0; it used to be
    a usage error), clears the mark on every loaded service, as
    **systemctl reset-failed** does. Every *service* named is cleared
    (since 4.15.0; extra names used to be ignored). Mirrors
    systemd's **reset-failed** subcommand.

**dependents** *service*
:   Print the services that have a dependency of any type on
    *service*.

**list-unit-files** [**\--state**=*STATE*[,...]] [**-t** *TYPE*[,...]] [**\--no-legend** | **\--legend**=*BOOL*] [*PATTERN*...]
:   The service descriptions the daemon's search path holds, the first
    copy of a name winning, each with its state as **is-enabled** tells
    it: *enabled*, *disabled*, *masked*, or *bad* for one that does not
    parse (since 4.6.0). Needs no daemon, and reads the directories as
    **is-enabled** does: **-d**, else the default ones, whatever **-p**
    names. **list-units** is **list**.

    Since 4.15.0, as **systemctl list-unit-files**: a *PATTERN* lists
    only the names it matches, as for **list**; **\--state** only the
    files whose *STATE* is one of those named; **-t** as for **list**.
    **\--no-legend**, or **\--legend**=*no*, leaves out the header line
    and the count, so each line is a file (it used to be accepted and
    change nothing); **\--legend**=*yes* keeps them.

**preset** [**\--preset-mode**=*MODE*] *service*..., **preset-all** [**\--preset-mode**=*MODE*]
:   Enable or disable services as systemd's preset files say (since
    4.25.0): */etc*, */run*, */usr/local/lib* and
    */usr/lib/systemd/system-preset/\*.preset* (*user-preset* with
    **\--user**), read in the order of their names, a file in an earlier
    directory in place of one of its name in a later. The first
    **enable**, **disable** or **ignore** line whose pattern matches
    *NAME.service* counts; without one the service is enabled, as in
    systemd. Only the link in the boot service's **waits-for.d** directory
    changes, so nothing starts or stops before the next boot, and no
    daemon is needed. A unit without an **[Install]** section has nothing
    to enable; one that a timer or path unit starts is enabled by that
    unit's preset (**preset** *logrotate.timer*). Another name of a unit
    (an alias) stands for the unit, whose own rule applies, where
    **systemctl preset** skips an alias (since 4.25.0). Of a template the
    instances the line names are enabled, or the unit's
    **DefaultInstance=**. **preset-all** goes through the systemd units
    alone, not slinit's own descriptions or units they stand in for, and
    fails where there is no preset file. **\--preset-mode** is
    *enable-only*, *disable-only* or *full*, the default. The units that
    **Also=** of an enabled one names are enabled with it, as by
    **enable**, whatever the rules say of them; those of a disabled one
    are not disabled. **Alias=** is not followed.

**mask** [**\--now**] *service*..., **unmask** *service*...
:   Refuse every start of a service — by hand, as a dependency, at boot —
    until it is unmasked, as **systemctl mask** does (since 4.6.0). The
    mask is a link to */dev/null* under the service's name in the first
    service directory (*/etc/slinit.d*), which the loader finds before
    any other copy and before a systemd unit of that name; **unmask**
    removes it, and nothing else. A real description in that directory
    is not masked over: in slinit it is the service itself (set
    **manual** and **refuse-manual-start** in it instead). No daemon is
    needed. **is-enabled** reports *masked*. **mask \--now** (since
    4.25.0) masks and then stops the service if the daemon has it loaded,
    as **systemctl mask \--now** does. Where no daemon is running at
    the default socket (a chroot, a package build) the mask is made, a
    note says that nothing was stopped, and the exit status is 0; a
    socket named with **-p** or in the environment that cannot be
    reached is an error. With **-d** *dir* naming a directory the daemon
    does not load from, the running services are not that directory's:
    the mask is made, nothing is stopped, and a note says so. With
    **-o** it is refused. **unmask** takes no **\--now**.
    A **waits-for**, **after** or **before** naming a masked service is
    left out, as systemd ignores *Wants=*, *After=* and *Before=* of a
    masked unit; a **depends-on** on one fails. The mask acts when the
    service is loaded: one already loaded keeps running, keeps the edges
    it has, and gains no new ones; **reload-all** unloads it once it is
    stopped and no other service names it, after which a start is
    refused. Until then **slinitctl unload** it (or reboot) for the mask
    to hold; a mask never stops a running service. An instance
    (*getty@tty3*) can be masked on its own.

**set-property** [**\--runtime**] *service* *PROPERTY*=*VALUE*...
:   Change a running service's resource limits now, as **systemctl
    set-property \--runtime** does (since 4.6.0): systemd's names
    (*MemoryMax=1G*, *CPUQuota=50%*, *TasksMax=100*,
    *IOReadBandwidthMax=/dev/sda 10M*) or slinit's **cgroup-\*** keys,
    written into the service's cgroup. An empty *CPUWeight=*, *IOWeight=*,
    *AllowedCPUs=* or *AllowedMemoryNodes=* puts the default back, and a
    weight ends *CPUWeight=idle* (both since 4.24.0). Only for a service with a cgroup
    of its own (**slice** or **cgroup**): the daemon-wide one is shared,
    and a limit there would cap every service in it. Nothing is saved —
    the next start applies the description again, which is where a
    lasting change goes (before 4.24.0 a **reload-command** or a
    **stop-command** applied it too). A property that is not a cgroup setting is
    refused, and so is one whose controller the service's cgroup was not
    given: a setting of that kind in the description (*cgroup-memory-max*
    for memory) enables it at the next start. **show** reports the cgroup
    as *ControlGroup*.

**list-dependencies** [**\--reverse**] [**\--depth** *N*] *service*
:   Draw *service* and what it needs as a tree, as **systemctl
    list-dependencies** does (since 4.6.0): each line marked with the
    service's state, **●** started (green, yellow while starting or
    stopping), **○** stopped, **×** failed (red). The edges that require
    something are followed — **depends-on**, **depends-ms**,
    **waits-for**, **wants** and **prepared-by** —, not
    **before**/**after**, which only order two starts. A service already
    on the path is shown but not expanded again, so a cycle ends.
    **\--reverse** (**-r**) draws what depends on *service* instead,
    by the same requiring edges (an ordering-only **before**/**after**
    does not count);
    **\--depth** *N* (**\--level**) stops *N* levels down.

**query-name** *service*
:   Load *service* and print the canonical name the daemon knows it
    under — for example the name a **provides** alias resolves to.

**service-dirs**
:   Print the list of service directories the daemon is searching.

**query-load-mech** (alias **load-mech**)
:   Print the daemon's load mechanism (which is currently always
    *file*; reserved for future load backends).

**log-level** [*LEVEL*]
:   With no argument, print the daemon's log level: *debug*, *info*,
    *notice*, *warn* or *error*, followed by the main log's level in
    parentheses when the two differ. With *LEVEL* (*warning* and *err*
    are accepted too), set the console and the main log to it at once,
    silently on success, as **systemctl log-level** does (since 4.14.0;
    an older daemon refuses the request). This is how to
    get debug output from a running PID 1, where restarting it with
    **\--log-level=debug** means a reboot; the change itself is logged at
    *notice*, and lasts until the next change or until the daemon
    restarts. An unknown name is a usage error (2), refused before
    anything is sent.

**boot-time** (alias **analyze** [*subcommand*])
:   Print boot-time analysis: kernel→userspace handoff, slinit
    startup, per-service start times, slow services. As **analyze** it
    takes an optional subcommand:

    - *time* / *blame* / omitted — the analysis described here.
    - *critical-chain* [*service*] — the slowest dependency sequence
      leading to *service* (or to the boot target), which is the one
      worth attacking when a boot is slow.
    - *dot* — the dependency graph as Graphviz DOT, identical to
      **graph**; pipe it through `dot -Tsvg`.
    - *plot* (since 2.4.8) — the boot as an SVG timeline on stdout, one
      lane per service, the equivalent of `systemd-analyze plot`:
      `slinitctl analyze plot > boot.svg`. A lane runs from the moment
      the service was asked to start to the moment it reported started,
      so time spent *waiting on a dependency* is part of the bar — the
      same span **blame** reports as a single number. A service still
      starting gets a dashed open-ended bar, which is what makes the
      plot worth taking during a boot that is hanging.

      Only the boot window is plotted. A service whose start was
      requested after the boot target came up is an operator action or
      a restart, not part of the boot, and on a machine with weeks of
      uptime it would stretch the axis until the boot was one pixel
      wide; those are counted in the header instead. While the boot is
      still in progress there is no such cutoff and everything is
      drawn. The kernel gets a lane of its own when its figure adjoins
      slinit's start and is in proportion to it — not after a soft
      reboot, where the figure is carried from an older boot, and not
      under **\--user**, where it is the machine's uptime. In those
      cases the number moves to the header and the timeline starts
      where slinit did.
    - *calendar* *expression*... [**\--iterations** *N*]
      [**\--base-time** *TIME*] (since 4.15.0) — checks a
      **start-on-calendar** expression before it goes into a service
      file, with the parser slinit reads that setting with, as
      `systemd-analyze calendar` does: the normalized form (every field
      written out, steps as the values they select), the next elapse in
      local time and in UTC, and how far off it is. **\--iterations**
      shows the next *N*; **\--base-time** counts from *TIME* (RFC 3339,
      *YYYY-MM-DD*[ *HH:MM*[*:SS*]] in local time, or *@SECONDS*)
      rather than from now. An expression that never elapses again says
      *never*. Needs no daemon.
    - *timespan* *span*... (since 4.15.0) — reads a time span as a
      systemd unit's setting is read when slinit loads the unit
      (*90*, *1h 30s*, *250ms*), and prints it in microseconds, in
      systemd's units, and in the seconds slinit's own settings
      (**start-timeout** and the like) are written in. Needs no daemon.
    - *security* [*service*...] [**\--json** *MODE*|**-j**]
      [**\--threshold** *N*] (since 4.15.0) — how exposed a service
      is, from the hardening settings in its description on disk, as
      `systemd-analyze security` does. Needs no daemon: the description
      is found as **is-enabled** finds it (**-d** *DIR*, else the
      instance's directories, then its systemd unit and init.d
      fallbacks), with its conf.d overlays applied; a systemd unit is
      scored as slinit converts it. With no *service*, one line for every
      service in the directories searched, by name: SERVICE, EXPOSURE,
      LEVEL; a service of **type** *internal* or *triggered* runs no
      process of its own and is left out. With *service*s, each one's
      checks: a mark (✓ or ✗; **+** or **-** when the locale is not
      UTF-8; none for a check that does not apply), CHECK (systemd's
      name for it), SETTING (the slinit settings that satisfy it),
      DESCRIPTION, and EXPOSURE, the check's share of the total; then
      `→ Overall exposure level for NAME: X.Y LEVEL`.

      The checks, their weights and the arithmetic are systemd's (81
      checks; exposure 0.0 to 10.0), and so are the levels: 0.0
      PERFECT, below 1.0 SAFE, below 5.0 OK, below 7.5 MEDIUM, below 9.0
      EXPOSED, below 10.0 UNSAFE, 10.0 DANGEROUS. A check is credited
      only for what slinit enforces; a systemd check slinit has no
      setting for stays in the table, scored exposed. Where the numbers
      stop being comparable: systemd 257 credits **PrivateMounts=** to
      every unit that does not turn it off and **KeyringMode=** to every
      system service by default; slinit credits them only for
      **namespace-mount** and **keyring-mode** = *private*, so the same
      unit typically scores 0.3 to 0.6 higher here. slinit credits
      **NoNewPrivileges=** and **SystemCallArchitectures=** where its
      seccomp and hardening settings imply them, which systemd does
      not. systemd leaves **PrivateTmp=**, **ProtectHome=**,
      **ProtectSystem=** and **RootDirectory=** out of a unit with
      *DefaultDependencies=no*; slinit has no such notion and scores
      them. **PrivateDevices=** implies a closed device policy in
      systemd and not in slinit. A unit the converter refuses (an empty
      *CapabilityBoundingSet=*, for one) is an error, not a score.
      **umask** is scored as written, 022 when unset; a daemon started
      with **\--umask** changes it for the services it runs.

      **\--json** prints one array, one object per service: *name*,
      *path*, *exposure* (a number: 9.8), *level*, and when services are
      named, *checks*: *id*, *settings*, *description*, *ok*, *weight*,
      *badness*, *range*, *exposure*; *ok*, *badness* and *exposure*
      are left out of a check that does not apply. **\--threshold** *N*
      is systemd's: tenths, 0 to 100 (default 100); a service whose
      exposure is above it is named on stderr and the exit status is 1.
      A service that cannot be found or read is also a failure (1); the
      others are still shown.
    - *restart-delays* *service*... [**\--json** *MODE*|**-j**] (since
      4.24.0) — what the restart settings of a service come to, as
      `systemd-analyze restart-delays` shows them: for a service that
      fails at once each time, how long each automatic restart waits
      (from one start to the next), the time since the first start, and
      which restart is refused, by **restart-limit-count** or
      **restart-max-consecutive**. Needs no daemon; the description is
      found as *security* finds it. **\--json** gives *name*, *path*,
      *restarts* (*restart*, *delayUSec*, *totalUSec*) up to where the
      delay stops changing, *furtherDelayUSec*, *randomizedDelayUSec*,
      *limit*, *limitRestart* and *limitUSec*, and *note*. A service that runs
      longer before it fails is restarted sooner after its end, or meets
      **restart-limit-count** later; one that gets ready before it fails
      may be stable (**stability-sec**) and so start over. Only for
      **type** *process* and *bgprocess*. No delay is kept for a
      *bgprocess* without **smooth-recovery**: that is said, in *note*
      with **\--json**, and *restarts* is empty.
    - *verify* — prints a pointer to **slinit-check**(8), the offline
      checker, and exits 2: its checks live in that program and are
      not callable from slinitctl.

    An expression or span the parser refuses ends the command with its
    message and exit status 2.

    After a soft reboot the kernel figure is the one from the original
    boot, carried forward in the soft-reboot snapshot — the kernel did
    not restart, so this generation cannot measure it. An extra line
    reports which generation this is and how far into the machine's
    uptime it started. A snapshot written by a slinit older than 2.3.9
    carries no kernel figure, and the output says so rather than
    substituting the uptime.

    Run by a user other than root (since 4.12.0), **boot-time** and
    **analyze** *time*, *blame* and *plot* report the system's boot, as
    `systemd-analyze time` does, not the user's own instance; **\--user** asks for that one. The system manager's
    control socket is root's alone, so they ask over its read-only
    socket, */run/slinit-ro.socket*, which answers this report and
    nothing else, with the PIDs left out. A system manager too old to
    have that socket leaves the report to the user's instance, as
    before. *critical-chain* and *dot* need the dependency graph as well,
    which that socket does not give, and stay with the user's instance.
    The same socket answers **\--system list**, **list \--failed**,
    **status** with no service, and **is-system-running** without
    **\--wait** for such a user (since 4.14.0): names, states and how
    each service last stopped, no PIDs, and **list \--json** and
    **status** *service* **\--json** from the same (since 4.17.0); a
    system manager older than 4.14.0 answers only the boot report
    there, and slinitctl says so and suggests running it as root.
    Without **\--system** these
    still ask the user's own instance. **status** *service* (one or two
    services, since 4.14.0) is answered there too: a loaded service's
    state, target, how it last stopped and its description, no PID,
    command, file or log; a service not loaded is not loaded for a
    user. **status -l** and the rest need the control socket.

**catlog** [**\--clear**] *service*
:   Print *service*'s in-memory log buffer. **\--clear** truncates the
    buffer after printing. The reply is one protocol packet, so at most
    the newest 65530 bytes are printed — of the buffer, or of the log
    file for a service with **log-type** = *file*.

**graph**
:   Print the dependency graph of every loaded service as Graphviz DOT.
    Arguments are ignored: the full graph is always printed.

**list5**, **status5** *service*
:   Same output as **list** / **status** but using the v5 wire
    protocol, which adds *stop_reason*, *exec_stage* and *si_code* /
    *si_status* fields. Useful for debugging service exits.

    How to read the exit fields. *Exit* is the process's own code, and
    **0 is printed** — its absence means no exit has been recorded
    (running, or killed by a signal, in which case *si_status* names the
    signal). *Exec-stage* and *Exec-errno* appear instead of *si_code* /
    *si_status* when the process never ran. The daemon now says so in the
    status flags (since 2.7.2) instead of leaving the client to guess
    from the stage number — stage 0 is a real stage, so a failure while
    arranging file descriptors used to print its errno as though it were
    an si_code. A stop reason of *exec-failed* is accepted as the same
    signal, which is how dinit reports it, so an older daemon still reads
    correctly.

**attach** *service*
:   Connect the terminal to the service's virtual TTY (a service with
    **vtty = yes**), screen-style: output is shown and keystrokes are
    forwarded. Press **Ctrl+]** to detach; the service keeps running.
    Works without the control socket: it connects to
    *vtty-*\ *service*\ *.sock* in */run/slinit* for the system
    instance, or in *$XDG_RUNTIME_DIR/slinit* (*$HOME/.slinit* when
    *XDG_RUNTIME_DIR* is unset) for a user instance — the same
    directories slinit creates the sockets in. The instance is chosen
    as for the control socket: **\--system** / **\--user**, otherwise
    root means the system instance.

### Configuration & environment

**reload** *service*...
:   Re-read *service*'s description from disk. This is not
    **systemctl reload**, which tells the running daemon to re-read its
    own configuration: here the process is not told anything. That is
    **reload-signal** (the service's **reload-signal** or
    **reload-command**), or **reload-or-restart**, which restarts a
    service with neither. Every *service* named is reloaded (since
    4.15.0; extra names used to be ignored). Refused while the
    service is **STARTING** or **STOPPING**. A **STOPPED** service is
    replaced outright, type changes included. A **STARTED** service is
    updated in place — the running process is not touched, and a new
    command or similar takes effect on the next start (so does a new
    **cgroup** or **slice**, since 4.23.0: a process relaunched by
    **smooth-recovery** stays in the old one) — and the reload
    is refused if it would change the type, the console flags, the log
    type or (for **bgprocess**) the pid-file, or add a hard dependency
    that is not already **STARTED**. Since 4.22.0 it is also refused if
    it would change or remove the **consumer-of** of a service that is
    not **STOPPED**, if it would leave a service that another one
    consumes without its output pipe, and if it would change the type of
    a service that is waiting for its **restart-delay**. A refused reload
    changes nothing.

    Either way the service ends up configured exactly as a fresh load
    of the new file would configure it: a setting removed from the file
    goes back to its default (since 3.20.0). Before, a removed **run-as**,
    **supplementary-groups**, capability, rlimit, seccomp or sandbox
    setting, among others, stayed in force until slinit restarted.
    Variables set with **setenv** are kept; **reset-env** clears them.

**reload-all**
:   Re-read every loaded service description from disk in one round
    trip. One that is **STARTING** or **STOPPING**, or has a hook
    running, is tried again for a second; if it is not done by then it
    is not reloaded, which is printed and logged but is no failure
    (since 4.24.0; before, a service in transition was skipped without
    a word, and a running hook was a failure). Prints a summary like "Reloaded 12 service(s)." on success or
    "Reloaded 11 service(s); 1 failed (see daemon log)." with a
    non-zero exit when one or more reloads were rejected. The
    per-service rules of **reload** apply. Typical use:
    ops applied a config update across many service files and want
    them all picked up without scripting a `for` loop.

**start-all**
:   Start every loaded service that is not already **STARTED**, in one
    round trip. A recovery command: after processes have been killed out
    from under the daemon, or a batch of services was stopped by hand,
    it brings the set back up without scripting a loop over
    **slinitctl ls**.

    Prints a summary like "Starting 7 service(s); 35 already running or
    skipped". It says *starting*, not *started*: the requests are
    issued, not awaited, so a service can still fail afterwards — check
    **slinitctl ls** or the log. There is deliberately no failure count,
    since a synchronous one would always read zero.

    Four kinds of service are passed over rather than started:
    those in a transitional state (**STARTING** / **STOPPING**, same
    reasoning as **reload-all**); those declaring **manual = yes**,
    which is documented as refusing every activation path except an
    explicit **slinitctl start** of that service, and a bulk sweep is
    not that; those declaring **refuse-manual-start**, since the bulk
    path has no business being more permissive than the per-service one;
    and stop-pinned services, because a pin is recorded operator intent
    and outranks a sweep.

    slinit-native — dinit has no bulk-start equivalent. To bring a
    machine all the way back to its post-boot state instead, including
    the dependency-only activation markers that **start-all** cannot
    reproduce (it marks what it starts active), use
    **slinitctl shutdown softreboot**.

**activate-profile** *name* | **-**
:   Swap the active profile (runit *runsvchdir* analogue).
    Services declaring **profile = *name*** (see
    **slinit-service**(5)) that are not currently in the outgoing
    profile are started; services in the outgoing profile that
    are not in the incoming one are stopped. Services with no
    profile tag ("global") are always kept. Reports the
    started / stopped / kept service lists on success. Passing
    **-** as the name deactivates the filter without stopping
    anything — every service becomes eligible again on the next
    load or boot pass. Rejected with a NAK if no loaded service
    declares the requested name, so a typo does not silently
    stop every profile-tagged service.

**active-profile**
:   Prints the name of the currently active profile. Prints
    "(no active profile)" and exits 0 when the daemon started
    without **\--active-profile** and no runtime activation
    has occurred.

**list-profiles**
:   Enumerates every profile tag declared by any currently
    loaded service, sorted alphabetically. Empty output means
    no loaded service uses the **profile** stanza.

**reload-signal** *service*...
:   Send the signal declared in *service*'s **reload-signal** stanza
    (see **slinit-service**(5)) to its main running process. This is
    the "tell the daemon to re-read its own config" idiom — typical
    for nginx, sshd, syslog and similar services. With a
    **reload-command** (since 4.1.0) that command runs first, and this
    waits for it and fails if it does; the signal, if one is set too,
    follows. For a service with **reload-notify** (since 4.6.0) it then
    waits until the service reports the reload done (`RELOADING=1`, then
    `READY=1`), as **systemctl reload** waits for a *Type=notify-reload*
    unit: at most 90 seconds, or **-w** seconds, and **--no-wait** skips
    it. Rejects the request when *service* has neither configured
    (with an explicit error rather than silently no-op'ing) or when
    the service has no running process. Different from **reload**
    above, which re-reads the slinit-side service description and
    does not touch the running process.

**unload** *service*...
:   Drop each *service* from the in-memory set (several since 4.15.0). Only allowed when the
    service is stopped and no loaded service depends on it other than
    through **before**/**after** ordering. A service whose log output
    another loaded service consumes (**consumer-of**) may be unloaded
    (since 3.21.0): a placeholder keeps its output pipe, so the consumer
    goes on reading, and loading the service again takes it back. The
    placeholder is not listed.
    Also refused while another client — **slinit-monitor**(8), say —
    holds the service open, as **dinitctl**(8) is (since 4.0.3), and
    while a **socket-post-stop-command** of the service still runs, which
    slinit's log says. As one that looks at every service, such as
    **slinitctl graph** or **list-timers**, holds it for a moment only,
    **unload** asks again for a second (since 4.24.0). A client that has
    ended does not count, also when slinit has yet to see its connection
    end (since 4.24.0; before, an unload right after another **slinitctl**
    command was refused now and then).

**add-dep** *from* *kind* *to*, **add-dep** *kind* *from* *to*
:   Add a dependency edge of *kind* (`depends-on`/`regular`,
    `waits-for`/`soft`, `wants` (since 4.21.0), `depends-ms`/`milestone`,
    `prepared-by`, `before`, `after`) from *from* to *to*. `prepared-by` behaves as
    a hard dependency that also cascades a restart from *from* back to
    *to* — see **slinit-service**(5). A hard kind (`depends-on`,
    `prepared-by`) from a service that is not stopped to one that is not
    started is refused, as **dinitctl**(8) refuses it: start *to* first.

    **Both argument orders work** (since 3.0.0). slinitctl has always
    taken *from* *kind* *to*; **dinitctl**(8) takes *kind* *from* *to*,
    and this page documented dinit's order while the implementation used
    its own. Rather than break whichever set of scripts was following the
    other, the type names are a closed set, so whichever position holds
    one of them is the *kind*. A service named after a dependency type is
    the one ambiguous case: the middle position wins, which is the order
    this command has always implemented.

**rm-dep** *from* *kind* *to*, **rm-dep** *kind* *from* *to*
:   Remove a dependency edge of *kind*. Both orders, as for **add-dep**.

[**\--from** *src*] **enable** [**\--now**] *service*...
:   Add a **waits-for** edge from *src* (default: the service's
    **@meta enable-via**, else the boot service) to *service*, persist
    it as a symlink, and start *service* through that edge, if *src* is
    up. The symlink goes into the first
    **waits-for.d** directory *src* declares, resolved against *src*'s
    service directory; when *src* declares none, into
    *waits-for.d/* beside *src*'s file, which the loader does not
    scan, so the edge then lasts only until the daemon restarts.

    Since 3.14.0 it waits for the start, as **start** does, and fails if
    the service fails to start, the symlink staying in place; **\--no-wait**
    returns at once. It starts nothing when *src* is not up, or when the
    edge is already there, so a service enabled and then stopped on purpose
    stays stopped; **start** starts it, and so does **\--now** (since
    4.15.0, as **systemctl enable \--now**): a service the enable left
    stopped is then started, as **start** would. Every *service* named is
    enabled (since 4.15.0; extra names used to be ignored), online and
    offline.

    For a systemd unit, the units that **Also=** in its **[Install]**
    section names are enabled too, and those they name in turn (since
    4.25.0), as by **systemctl enable**: the ones a target of the boot
    wants (*multi-user.target*, *sockets.target*, *timers.target* and the
    like), or a unit enabled with them. One that something else wants,
    such as *network-online.target* or *reboot.target*, is left out with a
    warning, since a service enabled in slinit starts at boot. A **.timer**
    or **.path** stands for a service that nothing else starts. A unit that
    is missing, masked or does not start is a warning, not an error.
    **\--now** and **\--offline** do not follow **Also=**, nor does a
    service with a slinit description of its own. No link is made for
    **Alias=**; slinit follows one that is there.

    With **\--offline**, nothing is started: the service files in *dir*
    are read to find the same directory, and the symlink is written
    there. Since the daemon's fallback directory would never be read,
    an offline **enable** of a *src* that declares no **waits-for.d**
    is refused with an error instead.

    Offline, *service* and *src* must be valid service names with no
    **..** path element, instance argument included, as the daemon
    requires online (since 4.0.3): the name becomes the symlink's path,
    and an offline **disable ../../file** used to delete *file* outside
    *dir*.

[**\--from** *src*] **disable** [**\--now**] *service*...
:   Inverse of **enable**: remove the edge and the symlink. With
    **\--now** (since 4.15.0), a service still up afterwards is then
    stopped, as **stop** would. That stops
    *service* if the edge was all that held it. If it was also started
    explicitly with **start**, or something else requires it, it stays
    up, with a note, and **stop** is what stops it, along with whatever
    depends on it. Since 3.14.0 it waits for the stop, and no longer
    ends an explicit start or takes down what depends on *service*.
    The units that **Also=** of a systemd unit names, and that are
    enabled, are disabled with it (since 4.25.0), as by **systemctl
    disable**, also where another unit named them too.
    **\--no-wait** returns at once. With **\--offline**, only the
    symlink is removed, from the directory **enable** would use (a
    missing link is reported, not an error).

**setenv** *service* *KEY*=*VALUE*...
:   Set an environment variable on *service*; it applies from the
    service's next start. An empty *VALUE* sets it to the empty string
    (since 4.22.0; a daemon or **slinitctl** older than that removes the
    variable).

**unsetenv** *service* *KEY*...
:   Remove a variable previously set with **setenv**.

**getallenv** *service*
:   Print the variables set on *service* at runtime (one *KEY*=*VALUE*
    per line). Since 4.24.0 a value with a newline or another control
    character (tab apart), or one that is not UTF-8 or begins with **$'**,
    is written as **$'**...**'** with C escapes, as **systemctl
    show-environment** writes one, so each line is one variable. Other
    values are written as they are; systemctl also quotes spaces and what
    a shell reads. **getallenv-global** prints the same way.

**reset-env** *service*...
:   Clear all runtime **setenv** mutations on *service*. After reset,
    the next start sees only the daemon's global environment plus the
    service's *env-file* — i.e. the defaults the service was loaded
    with. Mirrors upstart's *initctl reset-env JOB*. Operates on the
    in-memory state only and does not touch files on disk.

**setenv-global** / **unsetenv-global** / **getallenv-global**
:   Same as the **setenv** family but operate on the global
    environment (handle 0): the values are inherited by every service
    rather than installed on a single one.

**trigger** *service*...
:   Set the trigger on each *type = triggered* service named (several
    since 4.15.0). It does not start
    the service: a triggered service that is started waits in
    **STARTING** until the trigger is set, and then reaches
    **STARTED**. Rejected for services of other types.

**untrigger** *service*...
:   Clear the trigger. A service already **STARTED** stays started;
    the next start waits for a new **trigger**.

### Shutdown

**shutdown** *kind* [*time*] [**\--fast** | **\--superfast**]
:   Initiate shutdown. *kind* is one of **halt**, **poweroff**,
    **reboot**, **kexec**, **softreboot** / **soft-reboot**. Same
    semantics as the **slinit-shutdown**(8) tool but routed through
    the control socket.

    *time* is **+**\ *N* minutes or *HH:MM* to schedule one, or **now**.
    A scheduled shutdown warns every terminal and, in its last five
    minutes, refuses new logins through */run/nologin*, removed again
    if it is cancelled (since 3.20.0). The **shutdown** command takes
    the same *time*.
    How much of a hurry slinit is in comes in three steps:

    **shutdown** *kind*
    :   Stop every service properly: **SIGTERM**, then its
        **stop-timeout**, then **SIGKILL** for whatever is left.
        Then sync, unmount and the syscall.

    **shutdown** *kind* **now**
    :   Do not wait: services are **SIGKILL**ed as soon as the
        teardown starts, so a service with a long **stop-timeout**
        cannot hold the machine up. Filesystems are still synced and
        unmounted.

        A **stop-command** that is already running is the one thing
        not killed on the spot: it gets one second first. For a
        service whose daemon is detached — anything built on
        **slinit-start-stop-daemon**(8) or
        **slinit-supervise-daemon**(8) — that script is the only
        thing that will ever stop the daemon, and killing it
        mid-flight leaves the daemon running with its pidfile intact,
        which makes the *next* boot fail to start it. One second is
        far more than such a script needs and far less than the
        **stop-timeout** it stands in for, so the promise above is
        unaffected.

    **shutdown** *kind* **\--fast**
    :   Skip the teardown altogether — sync and the syscall, nothing
        else, which is what **reboot**(8) **-f** does. Services get no
        stop-command and filesystems are not unmounted, so use it when
        the box has to go down now and the state on disk is expendable
        or already safe. Cannot be combined with a scheduled *time*.

        Both this and **\--superfast** below describe work skipped on
        the way to the kernel, so they only differ from **now** when the
        kernel is where the request ends. A **softreboot** re-executes
        slinit in place and is not a **reboot**(2) operation at all, and
        in container mode there is no syscall to make either; in both
        cases the flags behave as **now**, hurrying the teardown, which
        is the only part there is.

    **shutdown** *kind* **\--superfast**
    :   The syscall alone. Everything **\--fast** still did — the
        filesystem sync, the utmp/wtmp record, the saved clock
        timestamp — is skipped as well, which is **reboot**(8) **-ff**.
        Use it when the machine must go down this instant and you
        accept the consequence: anything written but not yet flushed is
        lost, and the next boot finds an unclean filesystem. Like
        **\--fast**, it cannot be scheduled, and in container mode it
        behaves as **now**.

    Further options:

    **-c**, **\--cancel**
    :   Cancel a scheduled shutdown.

    **\--status**
    :   Print the pending scheduled shutdown, if any.

    **-k**, **\--warn**
    :   Broadcast the wall message only; nothing is scheduled. Without
        **-m**, a default maintenance notice is sent.

    **-m**, **\--message** *TEXT*
    :   Wall message to broadcast. Words after *kind* and *time* are
        also joined into the message, as with SysV **shutdown**. Those
        words need the *time* before them: a word in its place that is
        not a time is a usage error, not the message of an immediate
        shutdown (since 4.0.4). With **-k** no *time* is needed. An
        immediate shutdown sends it ahead as a warning of its own (since
        4.23.0; it was dropped before), except with **\--fast** and
        **\--superfast**.

    **-i**, **\--interactive**
    :   Ask for the host name and refuse to proceed unless it matches,
        before anything is sent to the daemon.

**halt** | **poweroff** | **reboot** | **kexec** | **softreboot**
:   Top-level shortcuts equivalent to **shutdown** with the same
    *kind*. Provided so **slinitctl reboot** works as muscle-memory
    from other init systems without having to type the *kind*
    argument.

    From a user who is not root, **halt**, **poweroff**, **reboot** and
    **kexec**, as commands or as the *kind* of **shutdown**, with a time
    or without, are the machine's, as **systemctl reboot** is: they ask
    the login manager on the system bus (**slinit-logind**(8), or
    elogind), which decides by its polkit actions. The user of an active
    local session is allowed; anyone else is asked for an administrator's
    password by the session's polkit agent, or refused where there is
    none, as over ssh. The refusal is final and is printed in the login
    manager's words. Before, they reached the user's own slinit and
    stopped it, and the machine stayed up; **\--user** still names that
    one, and so does a **shutdown** without a *kind*, **softreboot**,
    **\--fast**, **\--superfast** and **-k**,
    and any call that names a socket. Where no login manager answers, the
    request goes on to the user's own slinit as before. **-c** from such a
    user cancels the shutdown that the login manager scheduled this way,
    as **shutdown -c** of **slinit-shutdown**(8) does; when it has none,
    the user's own slinit is asked, as before. **\--status** shows that
    shutdown in the same way: the login manager's first, then the user's
    own slinit. Root's request goes to slinit itself.

**reboot** [**\--firmware-setup**] [**\--boot-loader-menu=**_SEC_] [**\--boot-loader-entry=**_NAME_|**help**] [**\--reboot-argument=**_ARG_]
:   Say where the next boot goes, as **systemctl reboot** does (since
    4.6.0): into the firmware's setup screen, into the boot loader's menu
    for *SEC* seconds (or a Go duration), into one boot loader entry
    (**help** lists them), or with *ARG* handed to the kernel for the boot
    loader. Each is asked of **slinit-logind**(8) before the reboot, which
    keeps it (EFI variables, */run/systemd/reboot-param*) and decides who
    may; the reboot does not happen if one is refused. The menu and entry
    need systemd-boot. Also accepted by **shutdown reboot**, with a time.

**suspend** [**\--no-coordination** [**\--using**=*PROGRAM*]...] [**-i**] [*STATE*]
:   Put the system to sleep. **-i**/**\--ignore-inhibitors** (since 4.6.0)
    asks the login manager to go past block locks, which since 4.6.0
    bind root too (systemd 257's rule). Default *STATE* is **mem**
    (suspend-to-RAM, ACPI S3). Other kernel values: **freeze**
    (suspend-to-idle, s2idle), **standby** (power-on suspend, S1),
    **disk** (hibernate, S4 — successful hibernate does not return),
    and **hybrid** (since 4.6.0: hibernate with */sys/power/disk* set to
    *suspend* for the duration, so the image is written and the machine
    then suspends to RAM; it wakes from RAM, or from the image if power
    was lost). The state is validated against the kernel-advertised list in
    */sys/power/state* so an unsupported target produces a clear
    error rather than an opaque EINVAL. Blocks until wake
    (freeze/standby/mem). finit-parity (`initctl suspend`). Refused
    while a shutdown is stopping the services (since 4.23.0).

    Since 2.5.1 the request goes through **slinit-logind**(8) by
    default, which is what emits *PrepareForSleep* and so what makes
    the screen lock before the machine sleeps. A *block* inhibitor
    refuses the request and the error names its holder.

    **\--no-coordination** writes the kernel state through PID 1
    directly, which is what this command always used to do. The sleep
    hook still runs either side, but no signal is emitted and no
    inhibitor is consulted, so **nothing locks the screen**. Use it to
    test a sleep hook, or on a system with no logind at all.

    **\--using**=*PROGRAM* (since 4.14.0, with **\--no-coordination**
    only; repeatable) is elogind's **SuspendByUsing**= for this one
    sleep: PID 1 runs the hooks as usual, and between them runs each
    *PROGRAM* in turn, with no arguments, instead of writing the state,
    until one exits 0; when none does, it writes the state after all.
    *PROGRAM* must be an absolute path, and PID 1 runs it only if it is
    owned by root and writable by no one else, and so is every directory
    on the way to it, through every symbolic link (a sticky one may be
    writable by others), and every link followed is root's, none of it
    through procfs and the program not on a FUSE or nosuid filesystem
    (where owners are what a user wrote); it runs the
    program by the name given, as elogind does (pm-suspend, a link to
    pm-action, reads its own name). Each runs in a
    process group of its own. One still running after 5 minutes awake
    (time suspended does not count) is killed with everything it
    started, and the sleep fails with nothing written, since it may
    already have slept. A PID 1 older than this option does not know the
    request: for *mem*, *freeze* or *standby* the command says so on
    stderr and writes the state without the programs; for *disk* and
    *hybrid* it refuses, since the programs are there where the kernel's
    hibernation may not work. **slinit-logind**(8)
    passes sleep.conf's **SuspendByUsing**= and **HibernateByUsing**=
    this way.

    *freeze* and *standby* have no *org.freedesktop.login1* method, so
    they always take the direct path; the command says so on stderr
    rather than locking silently failing. The same fallback applies
    when there is no system bus or no daemon on the name — a container
    or an initramfs can still suspend.

**edit** [**\--overlay** | **\--drop-in** | **\--full**] *NAME*
:   Edit the service description for *NAME* in **$VISUAL** (falls back
    to **$EDITOR**, then **vi**; the value may carry arguments, as in
    *code \--wait*), then reload the service. finit's `initctl edit`.

    The editor works on a copy (since 4.14.0; before, it wrote the file
    itself), named as the file is, so the editor picks its syntax. When
    it exits successfully, the copy is parsed as the daemon parses a
    description, and a systemd *NAME*.service unit as the loader reads
    one, through the unit translation with the unit's drop-ins; one that
    does not parse
    is not installed, so a typo cannot reach the file PID 1 loads next
    boot. On a terminal the editor is offered again (*Edit again?
    [Y/n]*); otherwise **edit** fails (1) with the parser's message. An
    unchanged copy installs and reloads nothing. A changed one replaces
    the file atomically (written beside it and renamed over it, keeping
    its mode) before the reload. A failing editor changes nothing. A
    description that is a symlink (to a packaged file, say) is edited
    through it: the file it names is replaced and the link stays.

    By default (**\--full**) the description file itself is edited.
    **\--overlay** (or **\--drop-in**, systemctl edit's default form)
    edits */etc/slinit.conf.d/NAME* instead (for **\--user**,
    *$XDG_CONFIG_HOME/slinit.conf.d/NAME*, since 4.14.0), an overlay applied on top
    of the description (see **slinit-service**(5)), created on first use:
    a packaged description stays as shipped, and **revert** undoes the
    edit. The overlay is checked on top of the description as it is on
    disk. A systemd unit takes no overlay (the loader applies them to
    slinit descriptions only): **\--overlay** refuses one and points at
    a drop-in, *NAME*.service.d/override.conf, or editing the unit. A daemon started with its own **\--conf-dir** applies other
    directories, as **cat** notes.

**revert** *NAME*
:   Remove the overlay **edit \--overlay** wrote (since 4.14.0),
    */etc/slinit.conf.d/NAME*, and reload *NAME*: systemctl revert.
    The description file and a sibling *NAME*.override are left alone,
    as they may be the only copy. Without an overlay it does nothing
    and says so.

**cat** *NAME*
:   Print the files the service was loaded from, each under a `# path`
    header, as **systemctl cat** does (since 4.1.0): the description,
    then what applies on top of it. For a slinit description, its
    sibling *NAME*`.override` and */etc/slinit.conf.d/NAME*, when they
    exist. For a systemd unit loaded directly, its drop-ins in the order
    they are applied, then the slinit description the unit reads as,
    with the conversion's notes and warnings as comments, which a live
    load only writes to the log. The drop-ins and the translation are
    worked out from the default unit directories and the unit's own;
    the daemon searches only those that existed when it started, so a
    drop-in directory created later can show here before it applies.
    For a user instance those are the user unit directories, and the
    unit reads as **slinit -u** reads it, with the user's specifiers
    (since 4.14.0).

**switch-root** *NEWROOT* [*INIT*]
:   Transition from an initramfs to the real root filesystem.
    Only meaningful when slinit is running as PID 1 inside an
    initramfs — the operator has mounted the decrypted / LVM /
    NBD / iSCSI real root at *NEWROOT* and now hands off to
    slinit-in-newroot (or any other init at *INIT*, defaulting
    to */sbin/init*). slinit stops every service, kills
    remaining processes except root's whose *argv[0]* starts with
    **@** (storage daemons the new root needs; since 4.22.0), moves */dev*, */proc*, */sys*, */run*
    into *NEWROOT*, *mount --move NEWROOT /*, **chroot**(2)s
    into it, deletes the initramfs contents (when */* was
    ramfs / tmpfs), and **execve**(2)s *INIT* with PID 1 preserved.
    A *NEWROOT* that is not a mount point, or an *INIT* that is
    not an executable file in it, is refused with the reason before
    anything is stopped; symbolic links to *INIT* are followed inside
    *NEWROOT*. So is a request while another switch or a shutdown is
    under way.
    If the switch fails later, with everything stopped, slinit logs
    why and starts a shell on */dev/console*; leaving it reboots.
    On success the CLI never sees the resulting state — the
    kernel now runs the new *INIT*. finit-parity (`initctl
    switch_root`).

### Misc

**action** *service* *action-name*
:   Run the custom action *action-name* defined on *service* by an
    **extra-command** or **extra-started-command** directive (see
    **slinit-service**(5)). Extra arguments are not passed through.

**list-actions** *service*
:   Print the custom actions defined on *service*.

**is-newer-than** *path1* *path2* / **is-older-than** *path1* *path2*
:   Compare the modification times of two paths, as OpenRC's helpers of
    the same name do. Exit 0 if the relation holds, 1 if it does not or
    a path does not exist, 2 if a path cannot be examined for another
    reason. Needs no running daemon.

**wait-bus-name** *name*
:   Wait until the D-Bus name *name* has an owner and exit 0 (since
    4.24.0). It talks to the bus alone, no daemon is needed: the system bus,
    or with **\--user** before the command, and for a user other than root
    without **\--system**, the user's session bus (`$DBUS_SESSION_BUS_ADDRESS`,
    else `$XDG_RUNTIME_DIR/bus`). A bus that is not up yet, or goes away, is
    waited for, and an activatable service of that name is not started. With
    **-w** *SEC* it gives up after *SEC* seconds and exits 1; without it the
    wait has no end. A name that is not a well-known bus name is a usage
    error. **slinit** runs it for a service with **bus-name**, see
    **slinit-service**(5).

**platform**
:   Detect and print the virtualisation or container platform. Needs no
    running daemon.

**completion** [**bash** | **zsh** | **fish**]
:   Print a shell completion script; the default is **bash**. Needs no
    running daemon.

**help** [*command*] (since 4.15.0)
:   Print the command list, as **\--help** does, or with *command* that
    command's help, as *command* **\--help**. Needs no running daemon.
    **systemctl help** *UNIT* shows a unit's documentation instead;
    slinit services carry none (**cat** shows a service's files), so a
    name that is not a command is a usage error.

## ENVIRONMENT

**NO_COLOR**, **TERM**
:   On a terminal, **list**, **status** and **list \--failed** colour the
    state (since 4.6.0): green for started, yellow while starting or
    stopping, and the names **list \--failed** prints red. With **NO_COLOR** set to anything, or
    **TERM**=*dumb*, or when standard output is not a terminal (a pipe, a
    file, a script's command substitution), nothing is coloured and the
    output is byte for byte what it was.

## EXIT STATUS

**0**
:   Command succeeded (or, for predicates, the queried condition was
    true).

**1**
:   Command failed: transport error, daemon-side rejection, unknown
    service, predicate false. The message on stderr says which.

**2**
:   Usage error: an unknown command or global option value, a missing
    or malformed argument (no service name, an unknown signal,
    dependency type or shutdown kind, *KEY* without *=VALUE*, …), an
    option the command does not take (since 4.15.0), or no
    command at all (the usage text is printed). **is-newer-than** and
    **is-older-than** also exit 2 when a path cannot be examined for a
    reason other than not existing.

**3**, **4**
:   Only from the systemctl-compatible verbs, with systemctl's meaning
    (since 4.6.0): **is-active** exits 3 when no listed service is
    active, **is-enabled** exits 4 when there is no such service, or when its
    file, or the service it is enabled from (**boot** or its
    **enable-via**), cannot be read.

An unknown command, a bad global option, an option the command does
not take and a wrong number of arguments to a command are reported
without contacting the daemon. The argument
values themselves (a signal name, a dependency type, a shutdown kind,
*KEY=VALUE*, …) are checked once it is connected, so with no daemon
running a command with the right count but a bad value fails with the
connection error (1) first.

## EXAMPLES

Bring a service up and print its buffered log:

    slinitctl start nginx
    slinitctl catlog nginx

Stop a service pinned started, removing the pin (**\--force**), or
unpin it first:

    slinitctl --force stop database
    slinitctl unpin database && slinitctl stop database

Reboot the machine:

    slinitctl shutdown reboot

Enable a service to start at boot:

    slinitctl enable nginx                  # daemon running
    slinitctl --offline -d /etc/slinit.d enable nginx   # install time

The offline form needs *boot* to declare its **waits-for.d**
(e.g. `waits-for.d: boot.d`); the link lands in that directory.

Inspect the dependency graph as DOT:

    slinitctl graph | dot -Tsvg > graph.svg

## SEE ALSO

**slinit**(8), **slinit-service**(5), **slinit-monitor**(8),
**slinit-shutdown**(8).

## AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
