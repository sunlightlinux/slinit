% SLINIT-LOGINCTL 1 "2026-11-28" "slinit" "Sunlight Linux"

# NAME

slinit-loginctl - query or control the login manager

# SYNOPSIS

**slinit-loginctl** [*OPTIONS*...] [*COMMAND*] [*ARG*...]

# DESCRIPTION

**slinit-loginctl** is systemd's **loginctl**(1) for slinit (since
4.4.0). It is usually installed as **loginctl** too.

Unlike **slinit-hostnamectl**(1) and **slinit-timedatectl**(1), which
read their files directly, it is a client of *org.freedesktop.login1* on
the system bus: sessions, users and seats exist only in the login
manager, so every command asks **slinit-logind**(8). The same commands
work against systemd-logind and elogind. Before it, a Sunlight system
had **loginctl** only from the elogind package.

What a command may change is decided by the login manager, not here: on
**slinit-logind** a user may lock, activate or terminate their own
sessions, and root anyone's (see **Who may call what** in
**slinit-logind**(8)).

With no *ID*, a session command acts on the caller's own session (the
*auto* session of login1: the caller's, or failing that their user's
graphical session), a user command on the caller's user, and a seat
command on the seat of the caller's session, or *seat0*.

# COMMANDS

## Sessions

**list-sessions**, **list**
:   One line per session: id, uid, user, seat, leader process, class,
    terminal, and whether it is idle. The default command. **list** is
    elogind's shorthand for it (since 4.15.0).

**session-status** [*ID*...]
:   A readable summary of each session, followed by the processes in
    its cgroup. *Limits* shows the resource limits that hold on that
    cgroup (memory, tasks, CPU and IO weight), read from the kernel's own
    files, when the session was given any (since 4.9.0; see
    **slinit-logind**(8), "Resource limits").

**show-session** [*ID*...]
:   The session's properties as *NAME=value*, or with no *ID* the login
    manager's own.

**activate** [*ID*]
:   Bring the session to the foreground of its seat, switching VT.

**lock-session** [*ID*...], **unlock-session** [*ID*...]
:   Ask the session to lock or unlock its screen.

**lock-sessions**, **unlock-sessions**
:   The same for every session.

**terminate-session** *ID*...
:   End the session, killing its processes.

**kill-session** *ID*...
:   Send a signal (**--signal**, default *SIGTERM*) to the session's
    processes, or only its leader with **--kill-whom=leader**.

## Users

**list-users**
:   One line per logged-in user: uid, name, linger, state.

**user-status** [*USER*...]
:   A readable summary of each user, their sessions starred where one is
    the user's graphical session. With **-n** *N*, it ends with the user's last *N*
    journal lines (see **-n** below).

**show-user** [*USER*...]
:   The user's properties, or with no *USER* the login manager's.

**enable-linger** [*USER*...], **disable-linger** [*USER*...]
:   Ask the login manager to keep the user's services after their last
    logout, or stop keeping them; without a *USER*, the user whose
    session the command runs in, under **sudo** and **su**(1) too (since
    4.25.0; the user the command runs as before).
    **slinit-logind** allows it to root, and to a user for themselves
    where polkit allows *set-self-linger* (see **slinit-logind**(8),
    **Linger**).

**terminate-user** *USER*..., **kill-user** *USER*...
:   End every session of the user and stop their service manager, also
    when they linger (since 4.23.0; see **User service manager** in
    **slinit-logind**(8)), or signal all their sessions' processes.

A *USER* is a name or a uid.

## Seats

**list-seats**
:   The seats; on **slinit-logind** that is *seat0*.

**seat-status** [*NAME*...]
:   The seat's sessions, the active one starred, and since 4.25.0 its
    *Devices*: those udev tagged *seat*, as a tree by their path in
    */sys*, each with its subsystem and name and *[MASTER]* before a
    graphics card that makes the seat. They are read from */sys* and
    */run/udev*, not asked of the login manager.

**show-seat** [*NAME*...]
:   The seat's properties, or with no *NAME* the login manager's.

**terminate-seat** *NAME*...
:   End every session on the seat.

**attach** and **flush-devices** are refused: **slinit-logind** manages
*seat0* only.

## System (since 4.6.0)

As elogind's **loginctl** has them — an elogind system has no
**systemctl**, so desktop configurations and scripts call these:

**poweroff** [*WALL*...], **halt** [*WALL*...], **kexec** [*WALL*...]
:   Shut the machine down through the login manager (*PowerOffWithFlags*,
    *HaltWithFlags*, *RebootWithFlags* with *REBOOT_VIA_KEXEC*), so polkit
    and the inhibitor locks have their say. *WALL* is the wall message.

**reboot** [*ARG*] [*WALL*...]
:   Reboot; *ARG* becomes the reboot parameter, as **--reboot-argument**.

**suspend**, **hibernate**, **hybrid-sleep**, **suspend-then-hibernate**, **sleep**
:   Put the machine to sleep that way; **sleep** lets the login manager
    pick.

A *block* inhibitor lock refuses all of these unless **-i** is given (and
polkit, for a user, allows overriding it).

**daemon-reload**
:   Make the login manager re-read its configuration (*Reload*, as
    elogind's **loginctl daemon-reload**): for **slinit-logind**,
    *logind.conf* and *sleep.conf* with their drop-ins, the same as
    *SIGHUP*. Root only.

# OPTIONS

**-p**, **--property**=*NAME*
:   With a **show-** command, print only these properties. May be given
    more than once, or as a comma-separated list. *NAME*=*VALUE* prints
    the property only if it has that value, as printed without the name
    (since 4.25.0; it printed nothing before); for a boolean *1*, *true*
    and *on* are *yes*. A list is printed whatever it holds, as loginctl
    does, and everything after the *=* is the value, commas included.

**--value**
:   With a **show-** command, print the values without the names.

**-P** *NAME*
:   The same as **--value --property**=*NAME* (since 4.6.0).

**-n**, **--lines**=*N*
:   Accepted since 4.6.0. Since 4.15.0, **user-status** ends with the
    user's last *N* journal lines, after a blank line, as loginctl's
    does; **-n 0** shows none. Unlike loginctl, which shows 10 lines when
    **-n** is not given, none are shown then, so the output is what it was
    before 4.15.0 unless **-n** asks for lines. *N* must be a non-negative
    integer.

    loginctl selects the lines of the user's slice. slinit's journal
    records no slice, unit or session for an entry (no **_SYSTEMD_UNIT**,
    **_SYSTEMD_SESSION** or cgroup), only the sending process's **_UID**,
    so these are the lines whose **_UID** is the user's, since the user
    logged in: **slinit-journalctl -n** *N* **--since** *LOGIN*
    **_UID=**\ *UID*. That takes in a system service running as the user
    and leaves out a root process in their session. Root's
    **user-status** shows none, as its uid is every system daemon's. The lines come from
    the system journal through **slinit-journalctl**(8), which only root
    may query: for anyone else, without it installed, and when the query
    takes longer than 3 seconds, none are shown, and the output is what
    it is without **-n**.

    **session-status** and **seat-status** accept **-n** and ignore it,
    with the same output and exit status as without it: the journal
    cannot tell one of a user's sessions from another, and loginctl's
    **seat-status** shows no journal.

**-o**, **--output**=*MODE*
:   The format of the journal lines **user-status -n** ends with: one of
    **slinit-journalctl**(8)'s **-o** modes, **short** by default;
    **-o help** lists them. Without **-n** no lines are shown, whatever
    the mode, and the other status commands, which show none, accept it
    as they accept **-n** (since 4.22.0; before, the option was refused).

**-a**, **--all**
:   With a **show-** command, also print empty properties and those with
    no text form.

**-s**, **--signal**=*SIGNAL*
:   The signal **kill-session** and **kill-user** send: a name, with or
    without *SIG*, or a number.

**--kill-whom**=**leader**|**all**
:   Whom **kill-session** signals. Default *all*.

**--no-legend**
:   Leave out the header and the count from the lists.

**--json=**_pretty_|_short_|_off_ (since 4.6.0)
:   Print **list-sessions**, **list-users** and **list-seats** as a JSON
    array instead of a table, as **loginctl --json** does: one object per
    row, keyed by the lower-cased column names (*session*, *uid*, *user*,
    *seat*, *leader*, *class*, *tty*, *idle*, *since*; *uid*, *user*,
    *linger*, *state*; *seat*), numbers as numbers and a missing value as
    *null*. For scripts and agents that should not parse a table.

**-j** (since 4.11.0)
:   As **loginctl -j**: **--json=pretty** when standard output is a
    terminal, **--json=short** otherwise, and no legend.

**-i**, **--ignore-inhibitors**
:   With a system command, override block inhibitor locks
    (*SD_LOGIND_SKIP_INHIBITORS*), polkit permitting (since 4.6.0).

**--check-inhibitors**=*yes*|*no*|*auto*
:   As **systemctl**'s (since 4.6.0): *yes* asks the login manager to hold
    root to *block-weak* locks too (*SD_LOGIND_ROOT_CHECK_INHIBITORS*),
    *no* skips the locks as **-i** does.

**--when**=*TIME*|*cancel*|*show*
:   Schedule **poweroff**, **reboot**, **halt** or **kexec** instead of
    doing it now (*ScheduleShutdown*): *+SPAN* (a systemd time span from
    now), *HH:MM*[*:SS*] (today, or tomorrow if past), a date with a
    time, *@SECONDS*, or *now*; *cancel* cancels what is scheduled and
    *show* prints it (since 4.6.0).

**--no-wall**
:   Send no wall message for a shutdown (since 4.6.0).

**--firmware-setup**, **--boot-loader-menu**=*TIMEOUT*, **--boot-loader-entry**=*NAME*, **--reboot-argument**=*ARG*
:   With **reboot**: into the firmware setup, the boot loader menu, a boot
    loader entry (*help* lists them), or with a reboot parameter
    (since 4.6.0).

**--dry-run**
:   Print the calls a system command would make, and make none (since
    4.6.0).

**--no-ask-password**
:   Do not let polkit ask for a password through an agent; without it a
    call may (since 4.6.0; it was ignored before).

**--no-pager**, **-l**, **--full**
:   Accepted and ignored: there is no pager, and nothing is shortened.

**-H**, **--host**, **-M**, **--machine**
:   Refused: only the local login manager is reachable.

**-h**, **--help**; **--version**
:   Print the options and commands, or the version. The command **help**
    is the same as **--help** (since 4.25.0).

# OUTPUT

The lists, **show-** output and the status headers are written as
systemd 262's **loginctl** writes them, so scripts that parse one parse
the other. Two differences: **show-** sorts the properties by name, and
**-p** *A*,*B* prints both, which systemd 262 documents but does not do.

# EXIT STATUS

0 on success, 1 when the login manager refuses or fails a call or cannot
be reached, or a command is given the wrong arguments, 2 when the
options cannot be parsed.

A login manager, or a bus daemon, that does not answer a question within
25 seconds is an error (since 4.21.0; before, the command waited without
end). Actions are waited for: they may be asking for a password, and
*suspend* returns when the machine is awake again.

# SEE ALSO

**slinit-logind**(8), **slinit-hostnamectl**(1),
**slinit-timedatectl**(1), **slinit-localectl**(1)

*loginctl*(1) from systemd is the reference.

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
