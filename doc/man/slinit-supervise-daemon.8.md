% SLINIT-SUPERVISE-DAEMON 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-supervise-daemon - start a non-forking daemon and restart it if
it crashes (OpenRC-compatible)

# SYNOPSIS

**slinit-supervise-daemon** *SVCNAME* [*OPTIONS*] {**--start** |
**--stop** | **--signal** *SIG*} [**--** *ARGS*...]

# DESCRIPTION

**slinit-supervise-daemon** is a drop-in replacement for OpenRC's
**supervise-daemon**(8): it starts a daemon that MUST NOT fork, keeps
it alive across crashes via a configurable respawn policy, and
forwards **--signal** / **--stop** to the running daemon.

The tool is standalone. It performs no coordination with the running
**slinit** daemon and adds no service description; it exists so ported
**/etc/init.d** scripts (which often hard-code
`supervise-daemon svcname --start --exec …`) keep working under
**slinit**. For production services managed by slinit natively, define
a real service description under **/etc/slinit.d** instead — that
provides supervision, dependencies, and hardening as first-class
citizens.

The first positional argument is the service name; it is recorded in
diagnostic output and used to disambiguate multiple supervisors sharing
a directory. Every argument after **--** is passed straight to the
daemon.

# MODES

**-S**, **--start**  *(default)*
:   Fork off a detached supervisor that owns the daemon's lifecycle,
    then wait until the supervisor writes **--pidfile** before
    returning. If *PIDFILE* names a running supervisor, **--start**
    exits 1; a pid that now runs anything else is a stale pidfile and
    does not block the start. The daemon PID is recorded alongside the
    supervisor pidfile as *PIDFILE***.daemon**. The daemon runs in a
    session of its own (since 4.24.0). The supervisor is this same
    program re-executed with a private first argument; no environment
    variable marks it, so nothing the daemon starts inherits the
    switch, and a **--stop** or **--signal** run from under a
    supervised daemon behaves as it does anywhere else. The
    **SLINIT_SSD_SUPERVISOR** variable older versions used is ignored
    and removed from the daemon's environment.

**-K**, **--stop**
:   Read the supervisor pidfile, deliver **SIGTERM**, and wait for
    the supervisor to stop the daemon with the stop schedule (see
    **--retry**) and exit. **--stop** waits as long as the schedule
    can take plus two seconds (at least 30 seconds when **--stop** is
    given no **--retry**; without end only when the schedule ends in
    **forever**). A supervisor still alive then is taken as hung: it is
    sent **SIGKILL**, and so is its daemon, identified beforehand as
    the supervisor's child, and the pidfiles are removed. **--stop**
    fails (exit 4) if the daemon outlives the stop, for instance when
    the schedule sends no **SIGKILL**. Sending **SIGHUP** to the supervisor
    forwards it to the daemon; while it waits out a respawn delay there
    is no daemon, and **SIGHUP** is ignored.

**-s**, **--signal** *SIG*
:   Deliver *SIG* directly to the supervised daemon (via
    *PIDFILE***.daemon**), but only while *PIDFILE* names a running
    supervisor and the daemon pid is that supervisor's child; a
    daemon pidfile left behind names nothing that may be signalled
    once its pid is reused, and is reported as stale. Bypasses the
    supervisor so a **SIGHUP**
    reload does not race with the respawn logic. Caveat: sending
    **SIGTERM** or **SIGKILL** this way will be treated as a crash by
    the supervisor and trigger a respawn — use **--stop** for
    permanent shutdown.

# PROCESS ATTRIBUTES

**-x**, **--exec** *PATH*
:   Binary to run under supervision. Required for **--start**, unless
    the binary is the argument after the options, as **openrc-run**
    passes it: `svcname --start --pidfile F /usr/bin/foo -- ARGS`
    (since 4.22.0).

**-p**, **--pidfile** *PATH*
:   Path to the supervisor pidfile. Required for **--start**,
    **--stop**, and **--signal**. The daemon PID is written to
    *PATH***.daemon**. A pidfile naming PID 1, this process or its
    parent is treated as malformed and never signalled. Both files are
    written by the supervisor, so before signalling what they name
    **--stop** and **--signal** refuse one that is a symlink, is
    world-writable, or is owned (or group-writable) by anyone but root
    or the caller. **--stop** also signals the supervisor pid only
    when it runs this same executable; a live pid that does not is
    treated as a stale pidfile.

**-u**, **--user** *USER*[**:***GROUP*]
:   Drop credentials before **exec**(2). The optional group shorthand
    replaces the value **--group** would supply. The daemon's
    supplementary groups are *USER*'s, plus its primary group, as
    **initgroups**(3) sets them (an unknown numeric uid gets only the
    primary group).

**-g**, **--group** *GROUP*
:   Daemon primary group. Given without **--user**, only the group
    changes; the supplementary groups are kept.

**-d**, **--chdir** *DIR*
:   **chdir**(2) before exec.

**-r**, **--chroot** *DIR*
:   **chroot**(2) before exec.

**-N**, **--nicelevel** *N*
:   **setpriority**(2) applied post-fork.

**--oom-score-adj** *N*
:   Write to /proc/*PID*/oom_score_adj. Range **-1000** to **1000**.

**-k**, **--umask** *OCT*
:   Octal umask. Default **022** as in OpenRC, plus what the
    caller's umask takes away beyond that: one of **077** stays (since
    4.24.0; before, that of the caller).

**-I**, **--ionice** *CLASS*[**:***LEVEL*]
:   **ioprio_set**(2). *CLASS* is **rt**/**realtime** (1),
    **be**/**best-effort** (2), **idle** (3) or **none** (0, since
    4.24.0). *LEVEL* 0-7.

**-e**, **--env** *KEY*=*VAL*
:   Append an environment entry. Repeatable.

    The rest of the daemon's environment is the caller's, as OpenRC
    passes it on (since 4.24.0): without **RC_\***, **SSD_\***,
    **EINFO_\*** and **SVCNAME**, and with the **HOME** and **USER** of
    the user given with **--user**.

**-0**, **--stdin** *FILE*
:   Redirect the daemon's stdin from *FILE*.

**-1**, **--stdout** *FILE*
:   Redirect stdout to *FILE* (append).

**-2**, **--stderr** *FILE*
:   Redirect stderr to *FILE* (append).

**--stdout-logger** *CMD*
:   Pipe stdout to *CMD*'s stdin. A *CMD* with quotes or anything else
    that is special to a shell is run by **/bin/sh -c** (since 4.24.0;
    before, it was always split at blanks).

**--stderr-logger** *CMD*
:   Same for stderr.

# RESPAWN POLICY

**-D**, **--respawn-delay** *DURATION*
:   Fixed delay before restarting a crashed daemon. Default **0**.

**-P**, **--respawn-period** *DURATION*
:   Rolling window used to count crashes. Default **120sec**, as
    OpenRC's since its commit ae3f7ad7a8 (it was **12sec**, which a
    daemon that took over a second to crash never filled). **--start**
    warns when **--respawn-delay** times **--respawn-max** is longer
    than the period, since the maximum can then never be reached.

**-m**, **--respawn-max** *N*
:   Maximum number of respawns allowed within one period; the
    supervisor gives up when exceeded. **0** = unlimited. Default
    **10**.

**--respawn-delay-step** *DURATION*
:   Additional backoff added per respawn (linear step). Default
    **128ms**. The step count starts over after a daemon that stayed
    up for at least **--respawn-period** (120 seconds if that is 0),
    so occasional crashes do not build up to the cap.

**--respawn-delay-cap** *DURATION*
:   Ceiling for the stepped backoff. Default **30sec**.

Durations accept OpenRC forms (**ms**, **sec**, **min**, **hour**) or
Go's **time.ParseDuration** style (**500ms**, **2h**).

# STOP ESCALATION

**-R**, **--retry** *SPEC*
:   The schedule the supervisor uses to stop the daemon when it is
    told to shut down. Given with **--start**, it is the supervisor's
    own; given with **--stop**, it replaces that one for this stop.
    The supervisor publishes its schedule in *PIDFILE***.retry**, and
    **--stop** hands a replacement over through the same file, which
    is held to the same ownership checks as the pidfiles. Forms:

    - Integer seconds: **--retry 5** is shorthand for
      **--retry TERM/5/KILL/5**.
    - Slash-separated: **--retry TERM/30/KILL/5**. A signal is a
      name with or without **SIG**, or a number, optionally with one
      leading **-** (**-TERM/30/-KILL/5**, as **start-stop-daemon**(8)
      writes it). A number without **-** is a timeout in seconds. A
      signal followed directly by another signal is sent without
      waiting. A trailing signal is sent and the process given one
      second, after which the schedule has failed (as in OpenRC and
      Debian); a timeout of **0** checks once.
    - **forever** (at most once) repeats the items after it until the
      process is gone: **TERM/30/forever/KILL/5** sends **SIGKILL**
      every five seconds after the first thirty. A trailing
      **forever** just waits.

    Default: **TERM/5/KILL/5**.

# HARDENING (RUNNER-WRAPPED)

Same shape as **slinit-start-stop-daemon**(8): the following are
applied inside the child, via **slinit-runner**(8), before **exec**(2).

**--capabilities** *LIST*
:   Ambient+bounding capability set. **^name** (**cap_iab**(3)) is
    raised in the ambient set only (since 4.24.0).

**--secbits** *BITS*
:   **PR_SET_SECUREBITS** bitmask.

**--no-new-privs**
:   Set **PR_SET_NO_NEW_PRIVS**(2).

# ACCEPTED, NOT IMPLEMENTED

These flags parse successfully so ported init.d scripts do not crash,
but the behaviour is either owned by the calling script or intentionally
skipped:

- **-a**, **--healthcheck-timer** *DURATION* — OpenRC would call a
  shell **healthcheck()** function. slinit does not own that hook.
- **-A**, **--healthcheck-delay** *DURATION* — as above.
- **--notify readiness=...** — supervise-daemon is the reader in
  OpenRC's model, not the writer; the supervisor is considered ready
  as soon as the daemon exec's.

# COMMON OPTIONS

**-v**, **--verbose**
:   Extra diagnostics on stderr; those of the supervisor go to
    **/run/slinit/supervise-daemon.err**.

Why the supervisor gave up on its daemon, or could not start or stop it,
goes to the system log as **supervise-daemon**, facility **daemon**, level
**err**, also without **--verbose** (since 4.24.0). Where there is no
system log, **--start** prints it on stderr if the supervisor ends before
**--start** returns.

**-h**, **--help**
:   This help.

**-V**, **--version**
:   Version string.

# EXIT STATUS

- **0**: success. **--stop** also returns 0 when there is no
  supervisor pidfile.
- **1**: already running (**--start**), or no supervisor or daemon
  pidfile (**--signal**)
- **2**: syntax / bad usage
- **4**: the supervisor could not be started or did not write its
  pidfile in time, a signal could not be delivered, the supervisor or
  its daemon survived **--stop**, or a pidfile was refused as insecure
- **5**: stale pidfile: the supervisor (**--stop**, **--signal**) it
  names is gone or is not a supervisor, or the daemon (**--signal**)
  is not the supervisor's child. **--stop** removes the stale
  pidfiles.

# EXAMPLES

Start nginx under a supervisor with 3-per-minute respawn budget:

```
slinit-supervise-daemon nginx --start \\
    --pidfile /run/nginx.supervisor.pid \\
    --exec /usr/sbin/nginx \\
    --respawn-max 3 --respawn-period 60 \\
    -- -g "daemon off;"
```

Reload nginx (**SIGHUP** to the daemon, not the supervisor):

```
slinit-supervise-daemon nginx --signal HUP \\
    --pidfile /run/nginx.supervisor.pid
```

Stop the supervisor (and the nginx it manages):

```
slinit-supervise-daemon nginx --stop \\
    --pidfile /run/nginx.supervisor.pid \\
    --retry TERM/10/KILL/5
```

# SEE ALSO

**slinit**(8), **slinit-service**(5), **slinit-start-stop-daemon**(8),
**supervise-daemon**(8) (OpenRC).

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
