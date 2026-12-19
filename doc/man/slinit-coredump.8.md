% SLINIT-COREDUMP 8 "2026-11-29" "slinit" "Sunlight Linux"

# NAME

slinit-coredump - record crashes and store their core dumps

# SYNOPSIS

**slinit-coredump** *PID* *UID* *GID* *SIGNAL* *TIMESTAMP* *RLIMIT* *HOSTNAME* [*DUMPABLE* [*PIDFD*]]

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

    kernel.core_pattern=|/usr/bin/slinit-coredump %P %u %g %s %t %c %h %d %F
    kernel.core_pipe_limit=16
    fs.suid_dumpable=2

The arguments must come in that order; these are systemd's own three
settings (its pattern adds **%I**, which is ignored here, as is anything
after **%F**).

**%d** is the kernel's dumpable mode of the process, and the crashing
user is given read access to the core only when it is 1. Without it a
process that began as root and dropped to the user entirely would look
like any other of theirs, though its memory can hold root's secrets
(CVE-2022-4415). A pattern without **%d**, or a kernel that does not
expand it, still records and stores every crash, readable by root only.

*fs.suid_dumpable=2* ("suidsafe" in **core**(5)) makes the kernel dump
processes that ran a setuid or setgid program, or one with file
capabilities, which with the default of 0 it does not dump at all.
systemd ships the same value. Their cores arrive with **%d** 2 and are
stored readable by root only.

*kernel.core_pipe_limit* matters: only when it is not 0 does the kernel
wait for the helper before it reaps the crashing process, so without it
*/proc/PID* may be gone, or belong to another process, by the time the
helper reads it. **%F** (a pidfd of the process, on kernels that have
it) lets the helper check that: */proc/PID* is opened once, and the
pidfd must still name that PID afterwards, or the metadata is dropped.
With neither a working **%F** nor a non-zero *core_pipe_limit*, the user
gets no read access, since the metadata it rests on cannot be trusted.
The limit also caps how many helpers run at once; 16 is systemd's value.
The flip side, shared with systemd: each crash holds a slot, and the
dying process with it, until its helper exits, so a user who crashes
processes that feed the helper slowly can keep all 16 slots busy for up
to the helper's timeout, and the kernel skips the cores of other crashes
meanwhile.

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
:   **%d**, optional: the process's dumpable mode. Required for the
    crashing user to get read access.

*PIDFD*
:   **%F**, optional: a pidfd of the process, used to check that
    */proc/PID* was the crashing process's.

A *DUMPABLE* or *PIDFD* that is not a number counts as absent.

**--version** and **--help** are accepted alone.

# CONFIGURATION

The first of */etc/slinit/coredump.conf* and */etc/systemd/coredump.conf*
that exists is read, in systemd's **coredump.conf**(5) format: an INI
file whose *[Coredump]* section holds the settings. Then the
*coredump.conf.d* directories under */usr/lib*, */run* and */etc* (of
*slinit* and of *systemd*, the one later in that list winning) are read
(since 4.23.0): their *\*.conf* files by name, each overriding what came
before; a file of the same name in a directory of higher precedence
replaces it, and an empty one or a link to */dev/null* removes it. Sizes take systemd's base-1024 suffixes (*K*, *M*, *G*,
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
:   The most the stored cores may take; a single core larger than this
    is not stored. Default 10% of the file system,
    at least 1M and at most 4G. 0 turns the limit off.

**KeepFree=**
:   The free space to leave on the file system. A core is written only
    while removing old cores could bring that much back, checked again
    every 8M of compressed output; one that does not fit is discarded and
    the record says why. Until the old cores are removed, once the new one
    is whole, free space can fall to half of *KeepFree=*. Default 15% of
    the file system, at most 4G. 0 turns the limit off. Before 4.22.0 old
    cores did not count, and once they had filled the disk up to this
    limit no new core was stored.

Other keys (*Compress=*, *JournalSizeMax=*, *EnterNamespace=*) are
ignored. Cores are always compressed.

## Removing old cores

Before a core is stored and after each crash, while the cores (and the temporary files of helpers
still writing) take more than *MaxUse=*, or the file system has less
than *KeepFree=* free, the oldest core of the user whose cores take the
most space is removed, as systemd does, so one user's crash loop does
not push everyone else's cores out. The core just written counts for its
user like any other: it is removed when it is all the heaviest user has
left, and at once, before anyone else's, when it alone is larger than
*MaxUse=* or more than removing every other core would free.

Records stay when their core goes, and **slinit-coredumpctl** then shows
the core as *missing*. At most 1000 are kept; beyond that the oldest
record of the user with the most records goes first, so a crash loop
with *RLIMIT_CORE=0* cannot erase the records of other users' crashes.
Temporary files older than an hour, left by a helper that was killed,
are removed.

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
* */proc/PID* is opened once and every file is read relative to that
  descriptor, so all of the metadata comes from one process;
* every read is bounded: each */proc* file, the configuration file, and
  the core (by the limits above, and by the free space);
* strings from the process (command name, paths, command line, host
  name) are stored losslessly escaped: a backslash as *\\\\* and a byte
  that is not UTF-8 as *\\xNN*, so a path survives the JSON record
  unchanged;
* nothing from the crashing process is executed, and its environment is
  not read;
* the core read stops after ten minutes, and the helper exits shortly
  after whatever it is doing, so a stuck pipe cannot pile up helpers.

## Who may read a core

Cores and records belong to root, mode 0640. When the process plainly
ran as its user, that user is also given read access with a POSIX ACL
entry, as systemd does; on a file system without ACLs only root can
read it. No access is given, as in systemd since CVE-2022-4415, when the
kernel's *DUMPABLE* is missing or not 1, when the process gained
privileges at exec (setuid, setgid or file capabilities: *AT_SECURE* in
its auxiliary vector), when any of its real, effective, saved or
filesystem user or group IDs differ from the reported ones, when the
metadata cannot be tied to the crashing process (no working **%F** and
*kernel.core_pipe_limit* 0), or when any of that cannot be read.

Since 4.21.0 there is also no access when:

* any thread, not only the main one, has other IDs or holds a permitted
  or effective capability: the kernel writes the core with the
  credentials of the thread that crashed. A thread that has exited by
  the time it is looked at does not count, as long as the kernel says the
  dump was still going on after all were read (*CoreDumping* in
  */proc/PID/status*, since Linux 4.15);
* the kernel says the dump was over by then, so that a thread may be
  missing;
* the user and group IDs the process was started with (*AT_UID*,
  *AT_EUID*, *AT_GID* and *AT_EGID* in its auxiliary vector) are not the
  ones it crashed with, as when a service started as root and dropped to
  the user;
* the process is in another user namespace than the helper, or has more
  than 4096 threads;
* the user ID is one whose owner changes over time: system (below 1000),
  greeter (60578-60705), dynamic (61184-65519), nobody (65534),
  container (524288-1879048191) or foreign (2147352576-2147418111).

The core of such a process can hold another user's secrets, and so can its
record, which gets the same access.

# DIFFERENCES FROM SYSTEMD-COREDUMP

* Cores are compressed with gzip (*.gz*), not zstd, xz or lz4: the Go
  standard library has gzip, and slinit takes no dependency for this.
* The crash metadata lives in a JSON record beside the core, with the
  journal's field names (*COREDUMP_PID*, *COREDUMP_EXE*, ...,
  *MESSAGE_ID=fc2e22bc6ee647b6b90729ab34a250b1*), not in the journal:
  slinit's journal takes outside messages only on */dev/log*, which
  carries no structured fields. *COREDUMP_SIZE* (the uncompressed size)
  and *COREDUMP_NOT_STORED* (why no core was kept) are slinit's own
  fields. The log line is plain syslog; with no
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
* The pidfd (**%F**) only verifies the PID; systemd also uses it to
  reach the process. **%I** is ignored.
* *MaxUse=* counts the core just written (systemd leaves it out of the
  sum), and a new core is removed rather than other users' cores when it
  alone breaks a limit; systemd can remove every other core for it.
* Free space is checked while writing on every file system, keeping
  half of *KeepFree=* at any moment; systemd caps the core at the free space up front, and
  only on tmpfs.
* Records, which systemd keeps in the journal, are capped at 1000, the
  heaviest user's first.

# FILES

*/var/lib/systemd/coredump/*
:   The cores and records.

*/etc/slinit/coredump.conf*, */etc/systemd/coredump.conf*
:   Configuration; the first that exists is read.

*/etc/slinit/coredump.conf.d/\*.conf* and the same under */run*, */usr/lib* and *systemd*
:   Drop-ins, read after it.

# EXIT STATUS

**0** when the crash was handled, even if its core was not stored; **1**
when the arguments are wrong or the run timed out.

# SEE ALSO

**slinit-coredumpctl**(1), **slinit-service**(5), **slinit**(8),
**core**(5), **sysctl.d**(5), **systemd-coredump**(8),
**coredump.conf**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
