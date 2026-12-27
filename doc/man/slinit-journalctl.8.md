% SLINIT-JOURNALCTL 8 "2026-09-08" "slinit" "Sunlight Linux"

# NAME

slinit-journalctl - query the slinit journal

# SYNOPSIS

**slinit-journalctl** [*flags*] [*MATCHES*...]

# DESCRIPTION

**slinit-journalctl** is slinit's answer to systemd's **journalctl**(1).
It queries slinit's in-process event bus over the control socket for
live and recent events, and can also read persisted journals directly
from disk (both the Phase B binary format and the Phase C JSONL fall-
back). Measured against systemd v262's journalctl, it accepts all 28 of its
short options and 70 of its 72 long ones. The two missing are not
query options: **--new-id128**, which systemd itself leaves
undocumented, and **--introspect-cli**, which describes v262's new
option framework. slinit adds options of its own on top, such as
**--socket-path** and **--fss-key**.

Three query paths, chosen automatically or forced by flags:

- **Live** (default) — connect to */run/slinit.socket*, submit a
  **CmdJournalQuery**, stream **RplyJournalEntry** frames until
  **RplyJournalDone**. Also the path **--follow** takes.
- **File** (**-i** / **--file**) — read one specific journal file
  (binary or JSONL; magic-detected; **.gz** auto-decompressed).
- **Directory** (**-D** / **--directory**) — read every
  *\*.jsonl* / *\*.jsonl.gz* / *\*.journal* / *\*.slj* file under a
  directory, recursively, as one journal.

With **--file**, **--directory** and **--image**, the files are read as
one journal, in journal order — boots in the order they were written,
files taken in name order, then monotonic time within a boot — so
**-b**, the filters, the cursor options, **-n** and **-r** apply once
across all the files, and **--list-boots** lists the boots the files
hold (since 4.0.3). Only the place of each matching entry is held in
memory (the entry itself for JSONL), and with **-n** *N* only the last
*N* of each boot; **-b** with an offset and the cursor options read the
files twice, first for their boots.

A file that is damaged, cut short or of a newer format does not stop the
query: the entries before the damage and those of the other files are
shown, and the file is named on standard error, unless **--quiet** is
given (since 4.22.0). It is an error only when no file could be read.

The daemon (**slinit-journald**(8)) does NOT need to be running for
the live path — slinit itself owns the ring buffer that
**slinit-journalctl** reads. The daemon exists to persist events
past reboot / rotation / vacuum; it is not on the critical path for
live queries.

The ring holds the newest 4096 events. A live query of the current
boot (no **-b**, **-b 0** or this boot's ID) that the ring cannot
answer whole — no **-n**, or fewer than *N* matches in the ring — also
reads the boot's older entries from */var/log/slinit-journal* and
*/run/slinit-journal*, so it starts at the boot's first entry, kernel
lines included (since 4.20.0). An entry in both is printed once. A
user who cannot read those directories, a query of another socket
(**--socket-path**, **--user**) and **--namespace** read the ring
alone; **--follow** prints its backlog from the ring.

# MATCHES

Arguments that are not options are matches, as in **journalctl**(1)
(since 4.15.0):

*FIELD*\ **=**\ *VALUE*
:   Keep entries whose *FIELD* is *VALUE*. Matches on different fields
    must all hold; several on the same field are alternatives:
    **_PID=1 _PID=2 _COMM=sshd** is (_PID 1 or 2) and _COMM sshd.

**--**
:   Ends the options: every argument after it is a match.

**+**
:   Between matches: an entry passes if it passes the matches on
    either side. **_TRANSPORT=kernel + _UID=1000**.

*/PATH*
:   An absolute path to an executable adds **_EXE=**\ *PATH*, the
    symlinks resolved; to a script (**#!**), **_COMM=**\ *NAME* (its
    first 15 bytes, as the kernel keeps them) and **_EXE=** of its
    interpreter unless that is a symlink. A device node adds
    **KERNEL_DEVICE=** of the device and of each one it is on (a
    partition's disk, its controller), **_TRANSPORT=kernel**, as any
    sender can add that field, and **_BOOT_ID=** of the current boot, as a
    later one may give the numbers to other devices (since 4.25.0; before,
    it was refused). Not with **--root**, **--image** or **-M**.

The fields and their values are those **-o export** prints: **PRIORITY**
(the number, **PRIORITY=3**, not **err**), **MESSAGE**,
**SYSLOG_IDENTIFIER**, **_TRANSPORT**, **_SLINIT_UNIT**,
**_SLINIT_USER_UNIT** (since 4.24.0), **_PID**,
**_UID**, **_GID**, **_COMM**, **_EXE**, **_CMDLINE**, **_HOSTNAME**,
**_BOOT_ID**, **_MACHINE_ID**, **_NAMESPACE**, and the entry's own fields
(**SLINIT_EVENT**, **SLINIT_INVOCATION_ID**, ...). A kernel message a
driver logged for a device carries **KERNEL_SUBSYSTEM** and
**KERNEL_DEVICE**, what systemd-journald records as
**_KERNEL_SUBSYSTEM** and **_KERNEL_DEVICE**
(**KERNEL_SUBSYSTEM=pci**), and the STARTED event of a start that a
condition skipped carries the reason in **SLINIT_START_SKIPPED**. A message
that says it is from another process than the one that sent it, as
**logger --id** has it, carries that pid in **SYSLOG_PID**, and so does one
written to */dev/kmsg* that names a pid (since 4.25.0). The names
**-o verbose** and **--fields** use instead of export's, **UNIT**,
**TRANSPORT**, **TS_NSEC**, **MTS_NSEC** and **BTS_NSEC**, are not export's: they
match only a field of that name an entry's sender set, which export
prints. Only the fields starting with **_** are the journal's own word;
a sender may set any other, a **PRIORITY** or **MESSAGE** beside the
computed one included, and a match finds either. For an entry's unit,
**_SLINIT_UNIT=** or **-u** is the trusted form, not **UNIT=**. A
value is compared whole, byte for byte. A field the entry does not have
matches nothing, so neither does a field slinit does not record, such
as **_SYSTEMD_UNIT** or **_SYSTEMD_SESSION**. **_UID=0** and
**_GID=0** match the entries of root's processes (since 4.21.0; they
matched nothing, and export and verbose left the field out).
A match that is not *FIELD*\ **=**\ *VALUE* with *FIELD* made of
**A**-**Z**, **0**-**9** and **_** and not starting with **__**, or a
**+** with no match on one side, is a usage error (exit 2).

The matches combine with every option filter (**-u**, **-p**, **-g**,
**-S**, **-b**, ...) by AND, the **+** groups included:
**-p err _COMM=a + _COMM=b** is errors from a or from b. They apply to
the live, **--file** and **--directory** paths alike, and to **-F**
and **-f**. At most 256 matches; a field name of at most 128 bytes, a
value of at most 256 KiB; the server refuses a request beyond those.

# OPTIONS

Short options bundle, as **journalctl**(1)'s do: **-xeu** *UNIT* is
**-x -e -u** *UNIT*, and an option's argument may follow its letter in
the same word, as in **-ocat**, **-tsshd**, **-p3** or **-b-1**
(since 4.18.0).

## Event selection

**-n**, **--lines=**\ *N*
:   Show only the last *N* matching events. The default is all of
    them. **0** shows none, as in journalctl, so **-f -n 0** follows
    from now on; it showed all of them before 4.23.0 (use **all**). Without *N* (at the end, or followed by a match), 10,
    as journalctl (since 4.15.0). *N* may also be **all** (every match)
    or **+**\ *N* (the first *N* matches, oldest first, and none for
    **+0**; since 4.21.0). **+**\ *N* is refused with **--follow** and
    **--reverse**, as in journalctl.

**--no-legend**
:   Accepted for parity (since 4.21.0); **--list-boots** prints no
    heading to drop.

**--no-tail**
:   Accepted for parity; every match is already shown unless **-n**
    is given.

**-u**, **--unit=**\ *NAME*
:   Filter by service unit name. Repeatable — becomes an OR-set. As in
    **journalctl**(1), *NAME* may carry the **.service** suffix, which
    slinit's service names do not (**-u sshd.service** is **-u sshd**),
    and may be a glob pattern (**-u 'getty@\*'**) (since 4.18.0). A
    name without the suffix also matches the entries recorded with it
    (**-u sshd** shows what a release before 4.19.0 recorded for a
    service started as *sshd.service*) (since 4.19.0). At
    most 64 names of at most 256 bytes; a pattern that does not parse is
    refused.

**-U**, **--user-unit=**\ *NAME*
:   Filter by user-scope unit. Also forces **--user**. In journal files
    (**--file**, **--directory**) it takes the entries of the services of
    a user instance: root's go to the system journal, where **-u** shows
    them with the system's of the same name (since 4.24.0; before,
    **--user-unit** was the same as **-u** there). They carry
    **_SLINIT_USER_UNIT** beside **_SLINIT_UNIT**. Entries a release
    before 4.24.0 recorded do not say which they are, and are shown
    unless PID 1 or the kernel sent them. Note that in
    **journalctl**(1) **-U** is **--until**; here **--until** has no
    short form.

**-t**, **--identifier=**\ *IDENT*
:   Include events whose SYSLOG_IDENTIFIER matches. Repeatable. *IDENT*
    may be a shell pattern, as in **journalctl** of systemd 263 (since
    4.24.0): **-t 'ssh\*'**; a wildcard matches a */* too, so
    **'postfix\*'** takes *postfix/smtpd*. An event that has no
    SYSLOG_IDENTIFIER goes by its unit, then its command name. For a
    message sent to */dev/log* (see **\--syslog-socket** in
    **slinit**(8)) it is the word before the colon, as in
    `sudo[123]:`; that word is the sender's own claim, so check
    *_uid* and *_exe* in **-o verbose** before trusting it. slinit's
    own log messages carry **slinit**: **-t slinit -p warning** lists
    what PID 1 warned about (their level is also in the field
    **SLINIT_LOG_LEVEL**; since 4.17.1).

**-T**, **--exclude-identifier=**\ *IDENT*
:   Drop events whose SYSLOG_IDENTIFIER matches; patterns as for **-t**.
    Repeatable.

**-g**, **--grep=**\ *PATTERN*
:   Match MESSAGE against an RE2 regex. Case-insensitive by default
    when *PATTERN* is all-lowercase; overridden by **--case-sensitive**.

**--case-sensitive**[=*BOOL*]
:   Override the case heuristic for **-g**.

**-p**, **--priority=**\ *LVL*, **--priority=**\ *FROM*\ **..**\ *TO*
:   Keep events at *LVL* or more urgent. Accepts **0..7** or
    **emerg**, **alert**, **crit**, **err**, **warning**, **notice**,
    **info**, **debug**. A range *FROM*\ **..**\ *TO*, such as
    **err..warning**, keeps the levels between the two, both included,
    in either order (since 4.18.0).

**-S**, **--since=**\ *TIME*, **--until=**\ *TIME*
:   Restrict to a time range. See **TIME FORMATS** below. **--until**
    has no short form (**-U** is **--user-unit**).

**--facility=**\ *NAME*\|\ *N*\ [,...]
:   Keep entries of the syslog facilities named (**kern**, **user**,
    **auth**, **authpriv**, ... or **0**..**23**), as matches on
    **SYSLOG_FACILITY=**: messages to */dev/log* record their facility
    unless it is kern, kernel messages always do (since 4.18.0; before,
    the option was accepted and ignored with a warning).
    **--facility=help** lists the names and exits.

**-k**, **--dmesg**
:   Show only kernel (kmsg) events. slinit reads */dev/kmsg* directly
    from boot start. What a process wrote there is among them, under the
    name it gave (**dracut: ...**, **udevd[312]: ...**) (since 4.25.0;
    before, as **kernel** with the name in the message). When the kernel
    overwrote messages before they were read, an entry of **slinit** says
    how many (since 4.25.0); **-k** does not show it.

**-m**, **--merge**
:   Accepted for parity; no-op on slinit's single-source setup.

## Boot navigation

**--list-boots**
:   List every boot ID the journal covers and exit. Walks the on-
    disk journals under */var/log/slinit-journal/* +
    */run/slinit-journal/* in addition to the ring buffer.
    Boots are listed, and **-b -***N* counts back, in the order they
    were written — files in name order, each in write order, the ring
    buffer last — never by wall-clock time, so a boot whose clock was
    set back, or started ahead, keeps its place; within a boot,
    entries keep their monotonic order (since 3.22.0). **-n** *N* prints
    the newest *N*, **-n +***N* the oldest *N*, with the numbers they have
    in the whole list, and **-r** prints the newest first (since 4.22.0;
    before, all three were ignored here). With **-o json** (or another
    JSON mode) the list is one array of objects with **index**,
    **boot_id**, **first_entry** and **last_entry**, the times in
    microseconds since the epoch, as in journalctl (since 4.25.0; before,
    **-o** was ignored here).

**-b**, **--boot** [*ID*]
:   Restrict output to a boot. Empty argument or **0** = current;
    **-N** = *N*-th prior boot; full 32-hex ID also accepted. With
    **--file**, **--directory** or **--image**, the empty argument and
    **0** are the newest boot in the files and **-N** counts back from
    it. As in **journalctl**(1), *N* or **+**\ *N* is the *N*-th boot from
    the oldest recorded one, and an ID may be followed by an offset:
    *ID*\ **-1** is the boot before that one, *ID*\ **+1** the one after
    it (since 4.22.0; before, refused). A match after **-b** is not taken as its *ID*
    (since 4.15.0): **-b _PID=1** is the current boot and a match, as in
    journalctl.

**-b all**, **--boot=all**
:   Every boot: takes back a **-b** given before it, and, unlike a query
    without **-b**, which shows the current boot, reads the older boots
    the journal directories hold as well (since 4.22.0). With
    **--cursor-file** it follows the journal across reboots, where a
    cursor of an earlier boot is an error otherwise. Under **--follow**
    the older boots are not read.

**--this-boot**
:   The same as **-b 0**: the current boot on the live path, the
    newest boot in the files with **--file** or **--directory**.

## Cursor navigation (resume from a known position)

**-c**, **--cursor=**\ *TOKEN*
:   Resume at *TOKEN* (inclusive).

**--after-cursor=**\ *TOKEN*
:   Resume strictly after *TOKEN* (exclusive).

**--cursor-file=**\ *FILE*
:   Start after the entry whose cursor is stored in *FILE* (since
    4.0.3), and store the cursor of the last entry shown there at the
    end. A missing *FILE* starts from the beginning. Useful for polling
    loops. Entries that share the stored cursor's time are kept: a
    cursor names only a time and a boot, so the first entry at that
    time is taken for the one already shown and skipped. When the
    previous run ended on several entries of one time, the next run
    prints those after the first of them again; it never skips one.

**--show-cursor**
:   Print a `-- cursor: s=..;b=..` line after output.

## Source override

**-i**, **--file=**\ *PATH*
:   Read a specific journal file (binary or JSONL; magic-detected;
    **.gz** auto-decompress). *PATH* may be a shell pattern and the option
    may be given several times: all the files are read as one journal, as
    with **--directory**, and **--verify** and **--header** report each
    (since 4.25.0; before, the last **--file** replaced the others).

**-D**, **--directory=**\ *DIR*
:   Read every *\*.jsonl* / *\*.jsonl.gz* / *\*.journal* /
    *\*.slj* file under *DIR*, recursively, as one journal (see
    **DESCRIPTION**).

**--root=**\ *PATH*
:   Prefix applied to filesystem paths: the **--directory** (or the
    default */var/log/slinit-journal*) used by the directory, disk-usage
    and vacuum paths, and the catalog source directories. Useful for
    offline analysis of a rescue filesystem.

## Follow mode

**-f**, **--follow**
:   Print the matching events still in the ring buffer — all of
    them, or the last *N* with **-n** *N* — then stream new events as
    they arrive (Ctrl-C to stop). **-n** counts after the filters, and
    **-c**, **--after-cursor** and **--cursor-file** position the
    first part as they do a plain query (since 4.0.3). The cursor
    reaches the daemon as a start time, which it applies to the new
    events as well, as it does **--since**: an event stamped before the
    cursor's time (after the clock was stepped back) is not shown.
    When the follow ends, at Ctrl-C, SIGTERM or SIGHUP or because slinit
    has gone, the cursor of the last entry shown is stored in
    **--cursor-file**, and printed with **--show-cursor**, and the exit
    status is 0 (since 4.25.0; before, the file was only read). One that
    is killed otherwise leaves the file as it was: the next repeats
    entries, and misses none. **-r** is
    ignored in this mode.

**-r**, **--reverse**
:   Print newest first. The matching events are selected as usual
    (including **-n**) and then printed in reverse order.

## Output format

**-o**, **--output=**\ *FMT*
:   Output format:

    - **short** (default) — `Jan 02 15:04:05 host unit[pid]: msg`
    - **short-precise** / **short-iso** / **short-iso-precise** /
      **short-full** — timestamp-flavour variants
    - **short-monotonic** — kernel monotonic clock; it stops while the
      machine is suspended
    - The `short*` modes show a kernel entry (written since 4.22.0) with the
      time the kernel logged it (its `SOURCE_MONOTONIC_TIMESTAMP` /
      `SOURCE_BOOTTIME_TIMESTAMP` field), not the time the journal read it;
      the other modes print the entry as stored.
    - **short-boottime** — as short-monotonic, but `CLOCK_BOOTTIME`, which
      includes the time spent suspended (since 4.22.0). An entry written
      before the boottime was recorded has none and is not shown in this
      mode
    - **short-delta** — as short-monotonic, with the time since the
      previous entry in `<  >`; a `*` marks a difference taken from the
      wall clock because the entries are of different boots (since 4.21.0)
    - **short-unix** — Unix epoch
    - **cat** — just the message text
    - **with-unit** — short + explicit UNIT column
    - **json** — one raw JSON object per event (jq-friendly)
    - **json-pretty** — indented JSON
    - **json-sse** — Server-Sent-Events framing
    - **json-seq** — RFC 7464 record-separator framed
    - **verbose** — multi-line dump of every field
    - **export** — systemd export format (KEY=value lines, blank
      between events); a value with a newline or another control
      character, or invalid UTF-8, is written in the format's binary
      form — the key, a newline, its length as a little-endian 64-bit
      integer, the value, a newline (since 4.0.3). Each entry begins
      with **__CURSOR**, which **--cursor** takes, and the JSON modes
      and **verbose** have it too (since 4.25.0)

**--output-fields=**\ *A*,*B*,*C*
:   Restrict verbose/export/JSON output to the named field keys, named
    as **-o export** prints them (**MESSAGE**, **_PID**, ...). **-o cat**
    prints their values, one a line, in place of the message (since
    4.21.0). The JSON and **export** modes keep the cursor, the
    timestamps and the boot ID whatever the list, and **verbose** keeps
    the cursor (since 4.25.0), as journalctl's do.

## Display modifiers

**-W**, **--no-hostname**
:   Drop the hostname column from short outputs.

**--utc**
:   Render timestamps in UTC instead of the local timezone.

**--truncate-newline**
:   Cut MESSAGE at the first newline.

**--no-full**
:   Truncate MESSAGE to at most 256 bytes, ending in "...", not inside a
    character nor between a letter and its combining marks.

**-l**, **--full**, **-a**, **--all**
:   Accepted for parity; output is never truncated unless
    **--no-full** is given. In the short and cat formats a message's
    control characters (other than tab and newline), DEL, C1 controls
    and invalid UTF-8 are shown as `\xNN` escapes, and in short formats
    its continuation lines are indented to the message column;
    **-a**/**--all** prints the control characters as logged.

**-e**, **--pager-end**, **--no-pager**
:   Accepted for parity; slinit never invokes a pager.

**-q**, **--quiet**
:   Suppress info messages (empty file, ring buffer empty, etc.).

## Introspection (short-circuit — do not stream events)

**-F**, **--field=**\ *NAME*
:   Print the distinct values *NAME* has in the entries the other options
    select, sorted. Since 4.22.0 those are the entries the same query
    without **-F** would print: the current boot's on disk as well as the
    ring's, another boot's with **-b**, and the files of **--file** and
    **--directory** (before, **-F** with **-b -1** showed the current
    boot's values, and with **--directory** it was ignored and the entries
    printed). **_SLINIT_UNIT** names the unit, as in **-o export**.

**-N**, **--fields**
:   Print field names: first the ones every entry can have and slinit's
    own, then, sorted, the others that the selected entries use (since
    4.22.0; before, the first list alone). When the live journal cannot be
    read, the first list is printed, with a note.

**--header**
:   Print the journal file / buffer header metadata; with
    **--directory**, of each file (since 4.22.0; before, it was ignored
    and the entries printed).

**--disk-usage**
:   Print total bytes across on-disk journals.

**-I**
:   Query only the latest invocation of **-u** *UNIT*. Mutually
    exclusive with **--invocation**. It is looked up where the query
    reads: in the boot of **-b** and in the files of **--directory**
    (since 4.22.0; before, always in the live ring).

## Machine target (nspawn integration)

**-M**, **--machine=**\ *CONTAINER*
:   Query *CONTAINER*'s journal via the machine registry
    (**slinit-machinectl**(8)): through the container's control socket
    when it has one, otherwise from its journal files. An unregistered
    *CONTAINER*, or one whose registered PID is no longer alive or now
    belongs to another process (its start time differs from the one
    registered; see **slinit-machinectl**(8)), or cannot be verified, is
    an error. An entry written by an older slinit, which recorded no
    start time, is used while its PID is alive (**legacy** in
    **slinit-machinectl list**); restarting the container re-registers
    it with one. A container whose init does not answer within 10 seconds,
    as it is stopped or frozen, is an error (since 4.24.0). A container
    whose root is this host's own is refused: its journal would be the
    host's under the container's name. Ignored, with
    a warning, when **--file**, **--directory**,
    **--root** or **--image** is also given.

## Maintenance (short-circuit — talks to slinit-journald)

**--sync**
:   Force fsync via SIGUSR1 to **slinit-journald**. Falls back to
    walking the journal directory if no daemon is running.

**--rotate**
:   Force rotation via SIGUSR2. Daemon required. With one or more of the
    **--vacuum-** options, the rotation is waited for and the vacuum
    follows it, so that what was the active file until now counts too
    (since 4.22.0; before, the vacuum options were ignored beside
    **--rotate**). When the daemon has not rotated within 10 seconds,
    nothing is vacuumed and the exit status is 1. A rotated file that the
    daemon is still compressing is waited for as well, within the same 10
    seconds; after them the exit status is 1 and the message says that the
    vacuum is not complete (since 4.23.0).

**--vacuum-size=**\ *SIZE*, **--vacuum-files=**\ *N*, **--vacuum-time=**\ *TIME*
:   Prune rotated files until total on-disk ≤ *SIZE* (bytes with
    K/M/G/T suffix), or keep only the most recent *N* rotated files,
    or drop files older than *TIME* (s/m/h/d/w/M/y). The file
    **slinit-journald**(8) is writing is never removed: the newest
    file of each format that still has its plain *YYYY-MM-DD* name,
    and any file a running **slinit-journald** holds open
    (since 4.0.3).

**--pid-file=**\ *PATH*
:   Override the */run/slinit-journald.pid* lookup path used by
    **--sync** / **--rotate**.

**--flush**
:   Migrate volatile /run journal → persistent /var (via admin
    socket). Daemon required.

**--relinquish-var**
:   Close the persistent sink, reopen at volatile — call before
    **umount /var**.

**--smart-relinquish-var**
:   **--relinquish-var** only when */var* is a separate mountpoint.

## Journal namespaces

**--namespace=**\ *NS*
:   Filter events by their Namespace tag (**_NAMESPACE**), which the
    binary format stores since 4.22.0. The live journal holds no tagged
    events: name the namespace's directory with **--directory**. When set, the wire limit
    switches to client-side **-n** so small limits still surface
    matching events past filter drops.

**--list-namespaces**
:   List namespaces detected via */var/log/slinit-journal.\** and
    */run/slinit-journal.\** directories.

## Disk image dissection (root)

**--image=**\ *PATH*
:   Attach the image via **losetup**(8), mount read-only with
    *nosuid*, *nodev* and *noexec* (since 4.0.3), locate
    the journal directory (*var/log/slinit-journal* or
    *run/slinit-journal*), query it, detach on exit.

**--image-policy=**\ *POLICY*
:   **loose** (default) | **strict** | **full** colon-separated
    systemd form. **strict** refuses an image with a LUKS, LVM or verity
    partition, or one **lsblk**(8) cannot probe, before anything of it is
    mounted. The systemd form is read and not enforced, with a warning
    (since 4.22.0): use **strict** for an image that must not be mounted
    unverified.

## FSS (Forward-Secure Sealing)

**--setup-keys**
:   Mint a fresh sealing key; save to **--fss-key** path (default
    */etc/slinit/journal-key*). Print the verification token for
    out-of-band sharing.

**--force**
:   Allow **--setup-keys** to overwrite an existing key file. This
    invalidates prior TAG chains — use only when rotating keys.

**--verify**
:   Walk the FSS TAG chain on **--file** (binary only); needs
    **--fss-key**. With **--directory** every binary journal file under
    it is checked and reported, and the exit status is 1 when any fails
    (since 4.23.0). With neither, the system's journal is checked, as
    with journalctl (since 4.25.0; before, it was an error). A file
    without seals fails: that is one written before sealing was turned
    on, and the *shutdown-\** files that a release before 4.25.0 wrote,
    until they are vacuumed.

    With **-M**, the journal files of the container are checked; its key
    has to be given, with **--fss-key** or **--verify-key**, as the default
    is this host's. With **--user** it is an error, as a user's slinit
    keeps no journal files, and so is an empty argument to an option that
    says what is read (**--file=**, **--directory=**, **--machine=**,
    **--root=**, **--image=**), as an unset variable of a script gives.

    Two things are checked, and one is reported but not checkable. Each
    TAG's HMAC is recomputed over the entry and data bytes it covers, so
    altering a sealed entry is detected. Separately, every sealed entry
    must be reachable by walking the entry-array chain (since 3.0.1):
    those arrays are mutable metadata and outside HMAC scope, so editing
    one hides entries from the array-based query path — `--since`,
    `--until`, any seek — while every TAG still verifies. Entries hidden
    that way are now reported as tampering in their own right, naming the
    count rather than a tag offset, since no sealed byte changed.

    What cannot be verified is the tail after the last TAG: nothing seals
    it, which is the normal state of a journal whose daemon was killed
    before writing its closing TAG. A clean verify prints how many such
    bytes there are rather than leaving "OK" to imply they were checked.

    A file that was not closed, as it is still being written or its daemon
    was killed, is checked up to where its header says it ends, which is
    where reading it stops too, and a note says so (since 4.24.0). After a
    power cut the end of such a file can be missing, or its header be older
    than its last entries; the note then says that as well, and how many
    entries past the damage can be shown but are not verified. It fails when
    sealed entries are among those that are lost or not shown, since that
    looks the same as a file that was changed.

**--fss-key=**\ *PATH*
:   FSS key file for **--verify** (default */etc/slinit/journal-key*).

**--verify-key=**\ *TOKEN*
:   The key that **--setup-keys** printed, for a host without the key file;
    it goes before **--fss-key**. Before 4.24.0 it was read and not used.
    It is the seed of the seals: who has it can also make them, and the
    command line shows it to other users of the host.

**--interval=**\ *DUR*
:   Epoch duration for **--setup-keys** (default 15m). Shorter =
    finer-grained tamper detection, more TAG overhead.

**--synchronize-on-exit**[=*BOOL*]
:   Accepted for parity; slinit always fsyncs on Close, so this is
    a no-op.

## Catalog

**-x**, **--catalog**
:   Augment MESSAGE with the catalog entry text matched on the
    event's MESSAGE_ID field.

**--dump-catalog**
:   Dump every catalog entry as text.

**--list-catalog**
:   List every catalog MESSAGE_ID, sorted.

**--update-catalog**
:   Rescan */usr/share/slinit-catalog* + friends and rebuild the
    compiled cache.

## Invocation tracking

**--invocation=**\ *UUID*[*OFFSET*], **--invocation=**\ *OFFSET*
:   Filter events by SLINIT_INVOCATION_ID (a fresh 128-bit ID slinit
    mints at every service start). With **-u** naming one unit, *OFFSET*
    counts its invocations as **-b** counts boots: **0** is the latest,
    **-1** the one before it, **1** the first recorded, *UUID*\ **-1** the
    one before *UUID* (since 4.22.0). They are the ones
    **--list-invocations** prints: of the current boot, of the one **-b**
    names, or with **-b all** of every boot. One that does not exist is
    an error.

**--list-invocations**
:   With **-u** *UNIT*: list every invocation seen for that unit,
    one row per (invocation-id, first-timestamp, last-timestamp). Those
    are the current boot's, or with **-b**, **--file** or **--directory**
    the ones found there (since 4.22.0; before, with any of these but
    **--file**, the ones in the ring). The oldest comes first: the last
    row is **--invocation=0**, the one above it **-1**. **-n** *N* prints
    the latest *N*, **-n +***N* the first *N*, and **-r** the latest first
    (since 4.22.0). **-o json** prints an array as for **--list-boots**,
    with **invocation_id** (since 4.25.0).

## Connection

**--socket-path=**\ *P*
:   Override the control socket path.

**--system**, **--user**
:   Force system-mode socket (*/run/slinit.socket*) or user-mode
    socket (*$XDG_RUNTIME_DIR/slinitctl*).

**--version**, **-h**, **--help**
:   Print version / help and exit.

# TIME FORMATS

**--since** and **--until** accept the timestamps of
**systemd.time**(7), read as systemd's journalctl reads them. Before
4.18.0 only **now**, **today**, **yesterday**, *YYYY-MM-DD*,
*"YYYY-MM-DD HH:MM:SS"*, RFC 3339 and **-N**\ **s**/**m**/**h**/**d**
were taken; every other form below is new in 4.18.0.

- **now** — current wall clock
- **today** | **yesterday** | **tomorrow** — local midnight
- *YYYY-MM-DD* — local midnight; a two-digit year is 19*YY* or 20*YY*,
  and the fields need no leading zeros (*2026-12-1*)
- *"YYYY-MM-DD HH:MM[:SS[.FRACTION]]"*, also with **T** for the space —
  local wall time (quote to preserve the space)
- *HH:MM[:SS[.FRACTION]]* — that time today
- *"Mon DD HH:MM:SS"* — as the short output prints it, this year
- a weekday first (*"Sat 2026-12-12 10:00"*, *"Sun 09:00"*), which must
  be the date's
- a time zone last: **Z** or **+**\ *HH*\ **:**\ *MM* welded to the time
  (RFC 3339), or after a space **UTC**, an offset (**+02**, **+0200**,
  **+02:00**), the local zone's abbreviation (**EET**) or a zone name
  (**Europe/Bucharest**); *"today UTC"* is midnight UTC. A zone name
  that does not exist is refused.
- **@**\ *SECONDS* — since the epoch, with an optional fraction
- **-**\ *SPAN* or *"SPAN* **ago"** — that long before now; **+**\ *SPAN*
  or *"SPAN* **left"** — after it. *SPAN* is one or more numbers, each
  with an optional fraction and unit, as in **-1h30min**,
  *"1 hour ago"*, *"10 min ago"* or **-1.5d**; the units are
  case-sensitive: **us**, **ms**/**msec**, **s**/**sec**/**second**,
  **m**/**min**/**minute**, **h**/**hr**/**hour**, **d**/**day**,
  **w**/**week**, **M**/**month**, **y**/**year**, and the plurals.

A time before 1970 or after 2262-04-11 is refused (systemd goes on to
the year 9999). **--since** and **--until** relative to now measure from
the same instant.

# WIRE PATH

Live queries go:

    slinit-journalctl → CmdJournalQuery (opcode 60)
    → /run/slinit.socket
    → RplyJournalEntry* (streamed)
    → RplyJournalDone

Follow mode substitutes **CmdJournalSubscribe** (opcode 61) for the
query, then reads streamed frames until the client disconnects.

The request is a JSON object; matches travel as its **matches** key
(since 4.15.0). An older slinit ignores the key and answers as if there
were none, so the client applies the matches again to what it gets. For
the same reason, with matches the client sends **limit** 0, so that an
older server cuts nothing before the client's filter, and keeps the last
**-n** itself; it also sends **match_limit** *N*, which a 4.15.0 server
honours by sending only the newest *N* entries that pass every filter,
and an older one ignores, sending the whole ring. Under **-f** the
server applies **-n** after the matches as well, so the backlog is the
last *N* matching entries; only an older server, which cuts it to **-n**
before the client's matches, can show fewer.

Only root and PID 1's own user are served journal queries on the
control socket; the read-only socket serves none. Matches narrow what
such a caller gets and are evaluated after that check.

# EXIT STATUS

**0**
:   Query completed. May have printed zero events if nothing
    matched.

**1**
:   Runtime error (socket unreachable, file unreadable, FSS
    verification failed, malformed cursor).

**2**
:   Usage error (unknown flag value, incompatible flag combination,
    non-integer where an integer was required).

# EXAMPLES

Live tail:

    slinit-journalctl -f

Last 100 events from unit *nginx*:

    slinit-journalctl -u nginx -n 100

Errors + higher, current boot, JSON:

    slinit-journalctl -b -p err --output=json

Previous boot's kernel messages:

    slinit-journalctl -b -1 -k

What a service logged the last time it ran before this start, and in
every boot on disk:

    slinit-journalctl -u nginx --invocation=-1
    slinit-journalctl -u nginx -b all

Entries from one process, or from either of two programs:

    slinit-journalctl _PID=1234
    slinit-journalctl _COMM=sshd + _COMM=sudo
    slinit-journalctl /usr/sbin/sshd -p warning

Filtered live tail with grep + tag:

    slinit-journalctl -f -u sshd -g 'accepted\|failed'

Verify an on-disk binary journal file:

    slinit-journalctl --file=/var/log/slinit-journal/2026-10-08.journal \
      --verify --fss-key=/etc/slinit/journal-key

Vacuum rotated files down to 500 MiB:

    slinit-journalctl --vacuum-size=500M

Keep nothing but what is logged from now on:

    slinit-journalctl --rotate --vacuum-size=1

Container journal (via **slinit-machinectl** registry):

    slinit-journalctl -M alpine-demo -f

Query a rescue image:

    slinit-journalctl --image=/mnt/rescue.img --image-policy=strict \
      -b -1 -p err

# FILES

*/run/slinit.socket*
:   Control socket for live queries.

*/var/log/slinit-journal/*
:   Persistent journal directory. The active file is named after the
    date it was opened, *YYYY-MM-DD.journal* (binary) or
    *YYYY-MM-DD.jsonl*, and keeps that name until it is rotated, by
    age or size, to *YYYY-MM-DD.<ns>.journal* or *.jsonl*;
    rotated JSONL files are gzip-compressed (*\*.jsonl.gz*).

*/var/log/slinit-journal/shutdown-YYYYMMDD-HHMMSS-BOOT.journal*
:   The end of a boot's shutdown, logged after **slinit-journald**(8)
    stopped, written there by slinit itself (since 3.22.0). Read with
    the rest; **-b** shows it as the boot's last entries.

*/run/slinit-journal/*
:   Volatile (tmpfs) journal directory used when the persistent one
    is unwritable.

*/etc/slinit/journal-key*
:   Default FSS sealing key.

*/run/slinit-journald.pid*
:   PID file for **--sync** / **--rotate**.

*/run/slinit-journald.ctl*
:   Admin control socket for **--flush** / **--relinquish-var**.

# ENVIRONMENT

**NO_COLOR**, **TERM**
:   On a terminal the messages of the short, with-unit and cat formats are
    coloured by priority: red for **err** and worse, yellow for
    **warning**, bold for **notice**, grey for **debug**; what **--grep**
    found is shown in another (since 4.25.0). With **NO_COLOR** set to
    anything, with **TERM** unset or **dumb**, and wherever the output is
    not a terminal, there is no colour.

# SEE ALSO

**slinit-journald**(8), **slinit-journal-migrate**(8),
**slinit**(8), **slinit-service**(5), **slinit-machinectl**(8),
**journalctl**(1) (systemd's, for the 65-flag parity project)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
