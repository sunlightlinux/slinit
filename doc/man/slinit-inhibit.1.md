% SLINIT-INHIBIT 1 "2026-11-29" "slinit" "Sunlight Linux"

# NAME

slinit-inhibit - run a command while holding an inhibitor lock
(systemd-inhibit compatible)

# SYNOPSIS

**slinit-inhibit** [*OPTIONS*] *COMMAND* [*ARG*...]

**slinit-inhibit** [*OPTIONS*] **--signal=***SIGNAL*
:   With **--mode=delay** (since 4.6.0): when **slinit-logind** announces
    one of the inhibited operations (*PrepareForSleep* or
    *PrepareForShutdown*), send *SIGNAL* to the command — a name, with or
    without *SIG*, or a number. The command's exit releases the lock and
    the operation goes ahead; it should finish within
    *InhibitDelayMaxSec*. An operation that comes again (a suspend, later
    a shutdown) sends the signal again while the command runs. Example:
    `slinit-inhibit --what=sleep --mode=delay --signal=TERM backup.sh`
    stops a backup cleanly before the machine sleeps.

**--list**

# DESCRIPTION

**slinit-inhibit** takes an inhibitor lock from the login manager,
runs *COMMAND* and releases the lock when it exits, so the machine does
not shut down, sleep or go idle under it (since 4.6.0). It is the
counterpart of **systemd-inhibit**(1) on a system without systemd.

```
slinit-inhibit --what=sleep --why="nightly backup" rsync -a /home /mnt/backup
```

The lock is the file descriptor that
*org.freedesktop.login1.Manager.Inhibit* returns over the system bus:
it lasts while the descriptor is open. **slinit-inhibit** holds it and
*COMMAND* does not inherit it, so a daemon *COMMAND* leaves running
does not keep the lock. The login manager is **slinit-logind**(8);
elogind and systemd-logind answer the same calls.

Options are read up to the first argument that is not one; that
argument and every one after it are *COMMAND*.

# OPTIONS

**--what=***WHAT*
:   A colon-separated list of what to inhibit: **shutdown**, **sleep**,
    **idle**, **handle-power-key**, **handle-suspend-key**,
    **handle-hibernate-key**, **handle-lid-switch**,
    **handle-reboot-key**. The default is **idle:sleep:shutdown**,
    or **sleep:shutdown** with **--mode=delay** (since 4.22.0). The
    login manager refuses a name it does not know.

**--who=***STRING*
:   Who takes the lock, as **--list** shows it. The default is the
    command line.

**--why=***STRING*
:   Why the lock is taken. The default is "Unknown reason".

**--mode=block**|**block-weak**|**delay**
:   **block** (the default) refuses the operation while the lock is
    held. **block-weak** (since 4.6.0, as systemd 257) refuses it too,
    but not to the lock holder's own user, nor to root unless root asks
    for inhibitors to be checked. **delay** postpones it until the lock
    is released, for at most *InhibitDelayMaxSec* (see
    **slinit-logind**(8)).

**--list**
:   List the locks held, with who holds them, as a table: *WHO*,
    *UID*, *USER*, *PID*, *COMM*, *WHAT*, *WHY*, *MODE*. Since 4.15.0
    the rows are sorted by *UID*, then *WHO*, *WHAT* and *WHY*
    (bytewise), as **systemd-inhibit --list** sorts them, and
    **--what**, **--who**, **--why** and **--mode** given with it
    filter the list as there: **--what** keeps a lock whose *WHAT* has
    every colon-separated word given (*sleep* does not match a
    *handle-sleep-key*, nor *shut* a *shutdown*); **--who** and
    **--mode** must be equal; **--why** is a shell pattern (*\**, *?*,
    *[...]*) matched against the whole reason, case ignored, as glibc's
    **fnmatch**(3) with *FNM_CASEFOLD* matches it (range ends fold too;
    a class such as *[[:upper:]]* does not; a trailing backslash or an
    unknown class matches nothing). Only the
    options given filter; their defaults for taking a lock do not. The
    count and **--json** cover the rows left. Since 4.15.0 the table
    writes control characters, tab and newline among them, and bytes
    that are not UTF-8 as *\\xHH*: *WHO* and *WHY* are whatever the
    lock's taker sent, and are not to act on the terminal of whoever
    lists the locks. **systemd-inhibit** prints them as they are;
    **--json** escapes them as JSON does.

**--no-legend**
:   Leave out the header and the count of **--list**.

**--json=**_pretty_|_short_|_off_ (since 4.15.0)
:   Print **--list** as a JSON array instead of a table, as
    **systemd-inhibit --json** does: one object per lock, keyed by the
    lower-cased column names (*who*, *uid*, *user*, *pid*, *comm*,
    *what*, *why*, *mode*), *uid* and *pid* as numbers, without the
    header and count. As there, no locks print nothing, not an empty
    array. Without **--list** it has no effect.

**--no-ask-password**
:   Do not let polkit's agent ask for a password where taking the lock
    needs one; the call is refused instead. By default it may ask, as
    systemd-inhibit lets it.

**--no-pager**
:   Accepted for compatibility; nothing is paged.

**-h**, **--help**, **--version**

A user other than root needs a local session to take a **block** lock
on **shutdown** or **sleep**, or any **handle-*** lock; a **delay** lock
on **shutdown** or **sleep** and a **block** on **idle** anyone may
take.

# SIGNALS

**SIGTERM** and **SIGHUP** are passed on to *COMMAND*, and **SIGINT**
too unless **slinit-inhibit** runs in the foreground of a terminal, whose
Ctrl+C reaches *COMMAND* directly.
**SIGHUP** and **SIGINT** that were ignored when **slinit-inhibit**
started (**nohup**(1), **&** in a script) stay ignored in *COMMAND*.

# EXIT STATUS

The exit status of *COMMAND*, or 128 plus the signal number when a
signal killed it. 1 when the bus cannot be reached, the lock is refused
(the reason is printed on one line), *COMMAND* cannot be run, or an
argument is invalid. With **--list**, 0 unless the bus call fails.

A login manager, or a bus daemon, that does not answer within 25 seconds
is an error (since 4.22.0; before, the command waited without end, and
*COMMAND* never started). Taking a lock without **--no-ask-password** is
waited for: somebody may be typing a password.

# SEE ALSO

**slinit-logind**(8), **slinit-loginctl**(1), **systemd-inhibit**(1)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
