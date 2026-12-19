% SLINIT-COREDUMPCTL 1 "2026-11-29" "slinit" "Sunlight Linux"

# NAME

slinit-coredumpctl - list and retrieve recorded crashes

# SYNOPSIS

**slinit-coredumpctl** [*OPTIONS*...] [*COMMAND*] [*MATCH*...]

# DESCRIPTION

**slinit-coredumpctl** is systemd's **coredumpctl**(1) for the crashes
**slinit-coredump**(8) records (since 4.6.0). It reads the per-crash
records slinit-coredump keeps beside the cores in
*/var/lib/systemd/coredump*, not the journal.

A *MATCH* is a PID (all digits), an executable path (contains **/**,
compared whole), or a command name. With several, a crash matching any
of them is shown. Crashes are listed oldest first.

A user sees the crashes of their own processes, unless the process
changed credentials (setuid, setgid, file capabilities), and root sees
all; that is decided by the files' modes and ACLs (see **Who may read a
core** in **slinit-coredump**(8)). When records exist that the caller may
not read, a note on standard error says how many.

Everything a record says about the process comes from the process, so
it is printed with control characters and bytes that are not UTF-8
shown as *\\xNN*: a crafted executable name cannot drive the terminal or
forge a row. Paths are stored escaped by **slinit-coredump** (a
backslash as *\\\\*, a byte that is not UTF-8 as *\\xNN*) and are shown
that way; a *MATCH* is compared with the unescaped path.

# COMMANDS

**list** [*MATCH*...]
:   One line per crash: *TIME*, *PID*, *UID*, *GID*, *SIG*, *COREFILE*
    and *EXE*. The default command. *COREFILE* is *present*,
    *truncated* (stored, but cut at the size limit), *missing* (stored,
    then removed), *inaccessible* (stored, but not readable by the
    caller), *symlink* (since 4.21.0: a symbolic link is in its place,
    which **dump** and **debug** do not follow), *none* (never
    stored) or *error* (also, since 4.21.0, anything else but a regular
    file).

**info** [*MATCH*...]
:   A readable summary of each crash: process, user, group, signal,
    time, command line, executable, control group, working directory,
    boot ID, host name, *RLIMIT_CORE*, where the core is or why there is
    none, and the logged message.

**dump** [*MATCH*...]
:   Write the most recent matching core, decompressed, to the file given
    with **--output** (created mode 0600), or to standard output. It
    refuses to write to a terminal, refuses an output file system with
    less free space than the core needs, and stops with an error if the
    core decompresses to more than the size **slinit-coredump** recorded
    (32G for a record without one), or to less than it (since 4.23.0:
    the stored file is incomplete).

**debug** [*MATCH*...], **gdb** [*MATCH*...]
:   Decompress the most recent matching core to a private temporary
    file and run the debugger on it — **gdb -iex "set auto-load off"**
    *EXECUTABLE* **-c** *CORE* by default; another debugger (**--debugger**,
    or *$SYSTEMD_DEBUGGER*) gets *EXECUTABLE* **-c** *CORE*, as
    coredumpctl calls it — after the same size and free-space checks as **dump** (on the
    temporary directory, *$TMPDIR* or */tmp*). The temporary file is
    removed when **gdb** exits, and its exit status is returned. Ctrl-C
    goes to **gdb**; while the core is still being decompressed it stops
    that. SIGTERM and SIGHUP are passed on to **gdb**, and the file is
    removed then too (since 4.22.0). Auto-loading is off because the files **gdb** would
    load scripts from can belong to the crashing user. Run as root, it
    warns when the crash is another user's, and when the executable is
    now owned by neither root nor the crashing user.

# MATCHES

Besides a PID, a command name or an executable path, a match may be
*FIELD*=*VALUE* of the record (for example **COREDUMP_UID=1000**). Values
of one field are alternatives; different fields must all match (since
4.21.0). PID, name and path matches remain alternatives among themselves.

# OPTIONS

Options may come before or after the command and the matches.

**-1**
:   Show only the most recent crash.

**-S**, **--since** *TIME*
:   Only crashes at or after *TIME*, in the forms of **systemd.time**(7)
    that **slinit-journalctl**(8) **--since** takes (see its TIME
    FORMATS): *now*, *today*, *yesterday*, *tomorrow*, *-1h*,
    *"1 hour ago"*, *@EPOCH*, *YYYY-MM-DD* with an optional *HH:MM* or
    *HH:MM:SS*, *HH:MM* for today, a weekday before and a zone after,
    or RFC 3339 (all but the first three, *-SPAN*, the dates and RFC
    3339 since 4.18.0).

**-U**, **--until** *TIME*
:   Only crashes at or before *TIME*, in the forms **--since** takes
    (since 4.6.0).

**-n** *N*
:   At most the *N* most recent crashes (since 4.6.0).

**-r**, **--reverse**
:   Newest first.

**-F**, **--field** *FIELD*
:   With **list**, print each distinct value *FIELD* takes instead of
    the table, one per line: *COREDUMP_EXE*, *COREDUMP_COMM*,
    *COREDUMP_UID*, *COREDUMP_SIGNAL_NAME* and the other journal names
    of a record (since 4.6.0).

**--json**=*pretty*|*short*|*off*
:   With **list**, print the table as a JSON array, with coredumpctl's
    keys: *time* (microseconds since the epoch), *pid*, *uid*, *gid*,
    *sig*, *corefile*, *exe*, *size* (since 4.6.0).

**-q**, **--quiet**
:   No "No coredumps found." and no note about records the caller may
    not read; the exit status still tells (since 4.6.0).

**--debugger** *DEBUGGER*
:   The debugger **debug** runs; the default is *$SYSTEMD_DEBUGGER*, or
    **gdb** (since 4.6.0).

**-A**, **--debugger-arguments** *ARGS*
:   Arguments, split at blanks, put before the executable on the
    debugger's command line (since 4.6.0).

**--file=**\ *FILE*
:   Read this crash record (repeatable, all in one directory) instead of
    the storage directory; the core is looked up beside it (since 4.21.0).

**--no-legend**
:   Do not print the column headers.

**-o**, **--output** *FILE*
:   Where **dump** writes the core.

**--version**
:   Print the version.

**-h**, **--help**
:   Print a summary of the commands and options.

# EXIT STATUS

**0** on success; **1** when nothing matches ("No match found." or "No
coredumps found."), on a bad option, or when a core cannot be read; for
**debug**, the debugger's exit status.

# DIFFERENCES FROM COREDUMPCTL

* Crashes come from slinit-coredump's records, not the journal, so
  *FIELD*=*VALUE* matches know only the fields of a record, **--file**
  takes a record and not a journal file, and **--directory** and the
  *SIZE* column of the table are not supported (**--json** has the size).
* Cores compressed with zstd, xz or lz4 by a systemd machine are not
  decompressed; the error names the tool that does.

# EXAMPLES

List today's crashes of **firefox**:

    slinit-coredumpctl --since today list firefox

Save the last core of PID 4242:

    slinit-coredumpctl dump 4242 -o core.4242

Debug the most recent crash:

    slinit-coredumpctl debug

# FILES

*/var/lib/systemd/coredump/*
:   The cores (*core.COMM.UID.BOOTID.PID.USEC.gz*) and their records
    (*.json*).

# SEE ALSO

**slinit-coredump**(8), **gdb**(1), **coredumpctl**(1), **core**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
