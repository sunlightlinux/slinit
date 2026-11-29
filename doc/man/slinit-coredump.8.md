% SLINIT-COREDUMP(8) slinit | Sunlight Linux
% Ionut Nechita
% 2026-11-29

# NAME

slinit-coredump - record crashes and store their core dumps

# SYNOPSIS

**slinit-coredump** *PID* *UID* *GID* *SIGNAL* *TIMESTAMP* *RLIMIT* *HOSTNAME* [*DUMPABLE*]

# DESCRIPTION

**slinit-coredump** is the kernel's core dump helper, after
**systemd-coredump**(8) (since 4.6.0). It is not run by hand: the kernel
runs it as root, through *kernel.core_pattern*, whenever a process
dumps core, with the core on its standard input.

For every crash it

* reads what */proc/PID* says about the process — command name,
  executable, command line, control group, working and root directories
  — before reading the core, while the kernel still holds the process;
* stores the core, gzip-compressed, in */var/lib/systemd/coredump* as
  *core.COMM.UID.BOOTID.PID.USEC.gz*, the name systemd uses;
* writes a record of the crash beside it, *core.COMM.UID.BOOTID.PID.USEC.json*,
  also when the core itself is not kept;
* removes old cores to stay within *MaxUse=* and *KeepFree=*;
* logs one line to the system log at priority *crit*:
  *Process PID (COMM) of user UID dumped core.*

**slinit-coredumpctl**(1) lists the crashes and retrieves the cores.

# SETUP

Point the kernel at the helper with a **sysctl.d**(5) file, for example
*/usr/lib/sysctl.d/50-coredump.conf*:

    kernel.core_pattern=|/usr/bin/slinit-coredump %P %u %g %s %t %c %h
    kernel.core_pipe_limit=16

The arguments must come in that order. A ninth specifier is ignored, so
a pattern that adds **%d** and **%F**, as systemd's does, also works;
**%d** is used, **%F** is not.

*kernel.core_pipe_limit* matters: only when it is not 0 does the kernel
wait for the helper before it releases the crashing process, so without
it */proc/PID* may be gone, or belong to another process, by the time
the helper reads it. It also caps how many helpers run at once. 16 is
systemd's value.

The helper is installed in */usr/bin*, beside the other slinit helpers
the system runs by path (**slinit-logind**(8) from udev, the D-Bus
settings daemons), rather than under */usr/lib/systemd*.

The core is dumped only if the process's *RLIMIT_CORE* allows it: with a
limit of 0 (the usual default, **ulimit -c 0**) the crash is recorded
and logged, and no core is stored. A service can raise it with
*rlimit-core* in its description (**slinit-service**(5)).

# ARGUMENTS

*PID*
:   **%P**: the process ID in the initial PID namespace.

*UID*, *GID*
:   **%u**, **%g**: the real user and group ID.

*SIGNAL*
:   **%s**: the signal that killed the process.

*TIMESTAMP*
:   **%t**: the time of the crash, in seconds since the epoch.

*RLIMIT*
:   **%c**: the process's *RLIMIT_CORE* soft limit, in bytes.

*HOSTNAME*
:   **%h**: the host name.

*DUMPABLE*
:   **%d**, optional: the process's dumpable mode (Linux 5.6 or later).

**--version** and **--help** are accepted alone.

# CONFIGURATION

The first of */etc/slinit/coredump.conf* and */etc/systemd/coredump.conf*
that exists is read, in systemd's **coredump.conf**(5) format: an INI
file whose *[Coredump]* section holds the settings. Drop-in directories
are not read. Sizes take systemd's base-1024 suffixes (*K*, *M*, *G*,
*T*, *P*, *E*). A key given with no value goes back to its default; a
value that cannot be parsed is logged and ignored.

**Storage=**
:   *external* (default) stores the core in the directory; *none* keeps
    only the record and the log line. *journal* is read as *external*,
    with a warning, since slinit's journal cannot hold a core.

**ProcessSizeMax=**
:   With **ExternalSizeMax=**, how much of a core is read: the larger of
    the two, and never more than *RLIMIT_CORE*. A core cut short by
    that is kept and marked truncated. *infinity* is accepted. Default
    32G (1G on a 32-bit system).

**ExternalSizeMax=**
:   The largest core, uncompressed, that is stored. A larger one is
    discarded and the record says why. *infinity* is accepted. Default
    32G (1G on a 32-bit system).

**MaxUse=**
:   The most the stored cores may take. Default 10% of the file system,
    at least 1M and at most 4G. 0 turns the limit off.

**KeepFree=**
:   The free space to leave on the file system. Default 15% of the file
    system, at most 4G. 0 turns the limit off.

Other keys (*Compress=*, *JournalSizeMax=*, *EnterNamespace=*) are
ignored. Cores are always compressed.

## Removing old cores

After each crash, while the cores take more than *MaxUse=* or the file
system has less than *KeepFree=* free, the oldest core of the user whose
cores take the most space is removed, as systemd does, so one user's
crash loop does not push everyone else's cores out. The core just
written is never removed. Records stay when their core goes, and
**slinit-coredumpctl** then shows the core as *missing*; only the newest
1000 records are kept. Temporary files older than an hour, left by a
helper that was killed, are removed too.

# SECURITY

The helper runs as root on input the crashing process controls, so:

* everything is written through one descriptor of the storage
  directory, opened without following a symlink; the directory must
  belong to root and be writable by nobody else, or nothing is stored;
* files are created under a temporary name with *O_EXCL* and
  *O_NOFOLLOW*, then renamed into place without replacing anything, so
  a planted file or link is never opened or overwritten;
* the command name is cut to 15 bytes and escaped before it is used in
  a file name or a log line: **.**, **/**, space, backslash, control
  characters and non-ASCII bytes become *\\xNN*, as systemd's do;
* every read is bounded: each */proc* file, the configuration file, and
  the core (by the limits above);
* nothing from the crashing process is executed, and its environment is
  not read;
* the core read stops after ten minutes, and the helper exits shortly
  after whatever it is doing, so a stuck pipe cannot pile up helpers.

## Who may read a core

Cores and records belong to root, mode 0640. When the process plainly
ran as its user, that user is also given read access with a POSIX ACL
entry, as systemd does; on a file system without ACLs only root can
read it. No access is given, as in systemd since CVE-2022-4415, when the
process gained privileges at exec (setuid, setgid or file capabilities:
*AT_SECURE* in its auxiliary vector), when any of its real, effective,
saved or filesystem user or group IDs differ from the reported ones,
when the kernel passed a *DUMPABLE* other than 1, or when any of that
cannot be read. The core of such a process can hold another user's
secrets.

# DIFFERENCES FROM SYSTEMD-COREDUMP

* Cores are compressed with gzip (*.gz*), not zstd, xz or lz4: the Go
  standard library has gzip, and slinit takes no dependency for this.
* The crash metadata lives in a JSON record beside the core, with the
  journal's field names (*COREDUMP_PID*, *COREDUMP_EXE*, ...,
  *MESSAGE_ID=fc2e22bc6ee647b6b90729ab34a250b1*), not in the journal:
  slinit's journal takes outside messages only on */dev/log*, which
  carries no structured fields. The log line is plain syslog; with no
  */dev/log* it goes to */dev/kmsg*.
* No stack trace is produced, and *Storage=none* does not read the core
  at all.
* The environment (*COREDUMP_ENVIRON*), open file descriptors, memory
  maps and mount table are not recorded. The environment is left out on
  purpose: it often holds tokens and passwords, and the record outlives
  the core.
* A crash inside a container is handled on the host; it is not passed
  to the container's own helper.
* *Storage=journal*, *Compress=*, *JournalSizeMax=*, *EnterNamespace=*
  and drop-in directories are not supported.
* Without a pidfd (**%F**), the process is identified by PID alone; set
  *kernel.core_pipe_limit*.

# FILES

*/var/lib/systemd/coredump/*
:   The cores and records.

*/etc/slinit/coredump.conf*, */etc/systemd/coredump.conf*
:   Configuration; the first that exists is read.

# EXIT STATUS

**0** when the crash was handled, even if its core was not stored; **1**
when the arguments are wrong or the run timed out.

# SEE ALSO

**slinit-coredumpctl**(1), **slinit-service**(5), **slinit**(8),
**core**(5), **sysctl.d**(5), **systemd-coredump**(8),
**coredump.conf**(5)
