% SLINIT-SHUTDOWN 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-shutdown - issue a shutdown, halt, reboot, or soft-reboot to slinit

# SYNOPSIS

**slinit-shutdown** [**-r** | **-h** | **-p** | **-s** | **-k**]
[**-f**] [**-n**] [**-d**] [**-w**] [**--no-wall**] [**-i**]
[**--system**] [**--use-passed-cfd**] [**--grace=***DURATION*]

**slinit-reboot** [*options*]

**slinit-halt** [*options*]

**slinit-poweroff** [*options*]

**slinit-soft-reboot** [*options*]

# DESCRIPTION

**slinit-shutdown** is the standalone shutdown utility for **slinit**(8).
By default it connects to the running daemon over the control socket
and asks it to perform an orderly shutdown — services are stopped in
reverse dependency order, filesystems are synced and unmounted, and
the kernel is reset. **slinit-shutdown** exits once the daemon has
acknowledged the request, as **systemctl reboot** does, and does not
wait for the shutdown (since 4.23.0).

The action is selected by either an option flag or by the name the
binary was invoked under (so the conventional **halt**, **reboot**,
**poweroff**, **soft-reboot** wrappers all map onto the same code path).
When invoked under a name ending in **reboot**, **--poweroff** is
ignored, matching systemd.

A user who is not root cannot open the control socket. For such a user
**poweroff**, **reboot**, **halt** and **-k** (kexec), now or at a
**shutdown** *time*, and **shutdown -c**, ask the login manager on the
system bus (*org.freedesktop.login1*: **slinit-logind**(8), or elogind),
as systemd's commands of these names do. It decides by its polkit
actions (*org.freedesktop.login1.reboot*, *.power-off*, *.halt* and
their *-multiple-sessions* and *-ignore-inhibit* forms): by default the
user of an active local session is allowed, and anyone else is asked for
an administrator's password by the polkit agent of the session, or
refused where there is none, as over ssh. An inhibitor lock that blocks
the shutdown refuses it too. The login manager's refusal is final and is
printed in its words; only where no login manager answers is the socket
tried, with its *permission denied*. Root's request goes to slinit
itself, as do **-f**, **\--system**, **\--use-passed-cfd**, **-s** and
**shutdown -k**, whoever runs them.

Most operators should prefer **slinitctl shutdown** — it does the same
thing through the same protocol. **slinit-shutdown** exists for the
narrower class of contexts where slinitctl is unavailable: minimal
recovery shells, install media, and container images shipping only a
pinned shutdown helper.

# ACTIONS

**-r**, **--reboot**
:   Reboot. Default when invoked as **slinit-reboot**.

**-h**, **--halt**
:   Halt the system (CPU stopped, no power-off). Default when invoked
    as **slinit-halt**.

**-p**, **--poweroff**
:   Power off. Default action when invoked as **slinit-shutdown** or
    **slinit-poweroff**.

**-s**
:   Soft-reboot — re-exec **slinit** in place with the same arguments,
    keeping the kernel running. Default when invoked as
    **slinit-soft-reboot**. Combined with **--system**, this performs
    only the userspace teardown (kill-all, when run as PID 1, and a
    sync) and then exits, so the parent slinit can re-exec itself.

**-k**
:   Kexec into a previously loaded kernel (via **kexec_load**(2) /
    **kexec --load**). The action sequence matches **-r** until the
    final reset call, which boots the new kernel instead.

# OPTIONS

**-f**, **--force**
:   Minimal path to the kernel: sync, then the reset call. Services are
    not stopped and filesystems are not unmounted, which matches
    **reboot**(8) **-f**. Use it when the machine has to go down now and
    the state on disk is either expendable or already safe. Combined
    with **-n** it is **reboot**(8) **-ff** — the syscall and nothing
    else. Note that **-s** is not a kernel operation, so a forced
    soft-reboot halts instead; use **slinitctl shutdown softreboot
    --fast** for a soft reboot in a hurry.

**-n**, **--no-sync**
:   Skip the filesystem sync. Anything written but not yet flushed is
    lost and the next boot finds an unclean filesystem.

**-d**, **--no-wtmp**
:   Do not write a shutdown record to utmp/wtmp.

**-w**, **--wtmp-only**
:   Write the utmp/wtmp shutdown record and exit. Nothing else happens
    — the init system is not contacted and no reset call is made. Same
    contract as systemd's flag of the same name.

**--no-wall**
:   Do not broadcast the shutdown wall message to logged-in users.

**-i**, **--interactive**
:   Require the operator to type the machine's short hostname before
    proceeding. Applies to every path — forced, **--system** and the
    normal daemon route alike — so it is an equally good guard against
    rebooting the wrong SSH session whichever one is in play.

**--system**
:   Skip the daemon and perform the shutdown sequence directly:
    unmount, disable swap and sync filesystems, then issue the kernel
    reset for the chosen action. Every process is killed first (TERM,
    the kill-grace period, KILL) only when **slinit-shutdown** itself
    runs as PID 1; started from a shell it leaves the processes alone,
    and a file system one of them keeps busy is remounted read-only and
    detached.
    Meant for a system with no running slinit (a recovery shell, for
    example) — invoking it on a running system bypasses every
    dependency and timeout the daemon would otherwise honour and can
    cause data loss.

**--use-passed-cfd**
:   Use the file descriptor exported in **$SLINIT_CS_FD** as the
    control-socket connection instead of dialing
    */run/slinit.socket*. Used when slinit hands off the socket
    directly to the shutdown helper to avoid relying on filesystem
    state during late shutdown.

**--grace=***DURATION*
:   Override the SIGTERM-to-SIGKILL grace period for **--system** mode.
    Accepts any duration parseable by **time.ParseDuration** (e.g.
    *5s*, *250ms*, *2m*).

**--help**
:   Print a usage summary and exit.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# DEFAULT ACTION

If invoked as **slinit-shutdown** with no action flag, the default is
**-p** (power off). Symlinks override this default based on basename:

| Invocation name        | Default action     |
|------------------------|--------------------|
| slinit-reboot          | reboot (-r)        |
| slinit-halt            | halt (-h)          |
| slinit-poweroff        | poweroff (-p)      |
| slinit-soft-reboot     | soft-reboot (-s)   |
| slinit-shutdown        | poweroff (-p)      |

Under the plain name **shutdown** the command also takes the syntax of
**shutdown**(8): **-P** powers off, **-H** halts, and **-h** powers off unless
a halt was already asked for (since 3.12.0; it halted before). Under every
other name **-h** halts, as above.

**shutdown** [*options*] [*time* [*message*...]] (since 3.20.0)
:   *time* is **now** (the default), **+**\ *N* or *N* minutes, or
    *HH:MM* (today, or tomorrow once that time has passed), read as by
    **slinitctl shutdown**. A time other than now is handed to slinit's
    scheduler, which warns every terminal at once and again 5, 2 and 1
    minutes before, with *message* appended, and refuses new logins
    from five minutes before by creating */run/nologin* for
    **pam_nologin**(8). The command returns once the shutdown is
    scheduled. It cannot be combined with **-f** or **\--system**.
    Before 3.20.0 only a time meaning now was accepted.
    Options may also follow the operands (**shutdown now -r** reboots);
    **\--** ends the options.
    With **now**, *message* is sent to every terminal as a warning ahead
    of the shutdown, unless **\--no-wall** is given (since 4.23.0; it was
    dropped before).

**shutdown -c** [*message*...]
:   Cancel the scheduled shutdown, which lets logins in again. The
    operands are a message, never a time. Says so
    when none was scheduled. **slinitctl shutdown \--status** shows the
    pending one.

**shutdown -k** [*time* [*message*...]]
:   Only warn: every terminal gets the notice a shutdown at *time*
    would send, with *message* appended, and nothing is scheduled or
    shut down, as in sysvinit and systemd. Under every other name **-k**
    still kexecs. (Before this release **shutdown -k** started a kexec reboot at once.)

*/run/nologin* is only removed if slinit created it: one an administrator
put there stays. It is also removed before a scheduled soft-reboot runs,
since */run* survives one.

Once a shutdown is under way no other can be scheduled: the request is
refused, and what was scheduled before is dropped ahead of the last part of
the shutdown, once the services are down (since 4.23.0).

# ENVIRONMENT

**SLINIT_CS_FD**
:   When **--use-passed-cfd** is set, the integer file descriptor of
    a pre-opened control-socket connection.

# EXIT STATUS

**0**
:   The daemon, or for a user the login manager, accepted the shutdown,
    which may end the process before it
    has exited; **--help**, **--wtmp-only**, **--system -s** after the
    userspace teardown has finished, or a **shutdown** *time* or **-c**
    the daemon accepted.

**1**
:   Failed to connect to the daemon, the daemon refused the request,
    the login manager refused a user's request,
    an unknown option, an invalid **--grace** value or *time*, the **-i** host
    name did not match, protocol version mismatch, or the **-f** /
    **--system** path returned instead of resetting the machine.

# SEE ALSO

**slinit**(8), **slinitctl**(8), **slinit-service**(5),
**reboot**(2), **kexec_load**(2)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
