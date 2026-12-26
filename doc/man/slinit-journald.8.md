% SLINIT-JOURNALD 8 "2026-09-08" "slinit" "Sunlight Linux"

# NAME

slinit-journald - persistent journal daemon for slinit

# SYNOPSIS

**slinit-journald** [*flags*]

# DESCRIPTION

**slinit-journald** consumes events from slinit's in-process event
bus and persists them under */var/log/slinit-journal/* for later
retrieval with **slinit-journalctl**(8). It runs as a normal
service under slinit (**type = process**) — nothing on the write
side depends on slinit-journald being alive; the events sit in
slinit's own ring buffer until the daemon subscribes.

Two on-disk formats are supported:

- **binary** (default, Phase B) — SLJRNL01 fixed-size header + 7
  object types (DATA/FIELD/ENTRY/HASH_TABLE/ENTRY_ARRAY/TAG) with
  jenkins lookup3 hashing. Compact, mmap-friendly, forward-secure
  under FSS sealing.
- **jsonl** (Phase C) — one JSON object per line, gzip-compressed
  on rotation. Human-greppable at the cost of size.

Format is chosen at daemon start via **--format**. The daemon does
not check what an existing directory already holds, so keep one format
per directory; use **slinit-journal-migrate**(8) to convert JSONL
history into the binary format.

The daemon opens */run/slinit.socket* on startup and replays any
events slinit's ring buffer already holds, so events emitted
before the daemon bound to its events socket are not lost. It binds
the socket first and keeps what arrives there until the replay is
stored, so events emitted during its start are not lost either, and one
that came both ways is written once (since 4.23.0). If the daemon does
not read them fast enough, slinit does not wait for it: the events stay in
its ring, which keeps the last 4096, and a warning in the journal says how
many did not get through in time. The same holds for a very long message
that the kernel has no memory for at that moment. With the
binary format, the backlog events of this boot that are already in the
journal (written by an earlier run of the daemon) are skipped, so a
restart does not write them twice; any other backlog event is written,
including one an earlier run never received. With the jsonl format, or
a journal that cannot be read, the whole backlog is written again.

# FLAGS

## Storage

**-dir** *DIR*
:   Directory for persistent journal files (default
    */var/log/slinit-journal*). Ignored under **-dry-run**.

**-volatile-dir** *DIR*
:   Fallback directory (default */run/slinit-journal*) used when
    **-dir** is not writable at start-up — early boot before */var* is
    mounted read-write, a read-only root, or a full */var*; both
    formats fall back. Set it to the empty string to disable the
    fallback (an unwritable **-dir** is then fatal). **slinit-journalctl --flush** moves a volatile journal
    to **-dir** once it is writable. In this directory the size cap is
    further limited to 10% of its filesystem (1 MiB to 4 GiB), a file is
    rotated at an eighth of that (512 KiB at least, **-max-size** at most;
    since 4.24.0), and the
    oldest files are pruned to keep 5% of it free (at most 4 GiB), as
    systemd-journald's RuntimeMaxUse= and RuntimeKeepFree= defaults.

**-format** *FORMAT*
:   Storage format: **binary** (Phase B, default) or **jsonl**
    (Phase C, human-grep-friendly). Any other value is a usage error.

**-compress**
:   Gzip-compress rotated JSONL files (default true). No effect
    under **-format=binary** (v1 binary is not compressed).

**-fsync-every** *N*
:   Fsync the journal every *N* events (default 32), and in any case
    within a second of the last event, so a quiet system loses at most
    the last second on a crash. Before 3.12.2 this was ignored under
    **-format=binary**.

**-max-size** *BYTES*
:   Rotate the current file when it exceeds *BYTES* (default
    128 MiB). 0 means the default too; a negative value disables
    size-based rotation, but not in the volatile directory.

**-max-age** *DURATION*
:   Rotate the current file when it's older than *DURATION*
    (default 24h). 0 means the default too; a negative value disables
    age-based rotation.

A new file is also started when the current one is damaged, or when it was
removed or another file was put in its place, as **logrotate** does. In the
binary format an I/O error of the file does so too, at most once a minute
(since 4.24.0).

The three limits below are applied when the daemon starts (since 4.22.0)
and after each rotation, and since 4.24.0 also, at most once a second, when
a write finds the disk full. The file being written is never pruned. On a
full disk, keeping space free leaves the rotated files what they took when
the daemon started, and at least 2% of the file system (1 to 16 MiB): what
fills the disk may be something else. A single file larger than that is
removed all the same where the disk needs it.

**-vacuum-size** *BYTES*
:   Prune the oldest rotated files until the
    directory total is under *BYTES* (default 4 GiB). Set 0 to
    disable.

**-vacuum-files** *N*
:   Prune rotated files down to at most *N*
    (default 100). Set 0 to disable.

**-vacuum-age** *DURATION*
:   Prune rotated files older than *DURATION* (default 720h = 30d).
    Set 0 to disable.

**-vacuum-keep-free** *BYTES*
:   Prune the oldest rotated files until the file system holding the
    journal directory has at least *BYTES* available (since 4.23.0;
    systemd's `SystemKeepFree=`). Default 0: off, the persistent journal
    does not look at free space. The volatile directory keeps its own
    5 % rule. Only files of the journal directory are removed.

## What is stored

**-max-level-store** *PRIORITY*
:   Store only events of *PRIORITY* or more severe: a name (**emerg**,
    **alert**, **crit**, **err**, **warning**, **notice**, **info**,
    **debug**) or 0 to 7 (since 4.25.0; systemd's `MaxLevelStore=`). The
    default, **debug**, stores all. It is for a small or slow disk. Of the
    others, those that came through slinit are still shown by
    **slinit-journalctl** for as long as slinit has them in memory, and are
    gone after a reboot. Those sent to this daemon itself, through
    **-native-socket** or **-stdout-socket**, are not kept anywhere. What
    slinit writes at the end of a shutdown follows it too.

## FSS sealing (binary only)

**-fss-key** *FILE*
:   FSS (Forward-Secure Sealing) key file for binary sealing. An
    empty string disables sealing (default). Mint a key with
    **slinit-journalctl --setup-keys**. A current file that was begun
    without a key is rotated as it is, unsealed, and a sealed one started
    (since 4.25.0). The path is told to PID 1, which seals with the key
    the *shutdown-\** file it writes (see **FILES**).

**-fss-tag-every** *N*
:   Seal a TAG every *N* entries (default 32). Higher = less TAG
    overhead but coarser tamper detection window. Only meaningful
    with **-format=binary** and **-fss-key** set.

## IPC + lifecycle

**-socket** *PATH*
:   Events socket path to bind. slinit's emitters connect here.
    Default */run/slinit/events.sock*.

**-native-socket** *PATH*
:   Also serve systemd-journald's native socket at *PATH*, for the programs
    that log through **sd_journal_send**(3) (since 4.24.0). They look for it
    at */run/systemd/journal/socket*. Default empty: off. See **SYSTEMD'S
    JOURNAL CLIENTS**.

**-stdout-socket** *PATH*
:   Also serve systemd-journald's stdout socket at *PATH*, for
    **sd_journal_stream_fd**(3) and **systemd-cat**(1) (since 4.24.0). They
    look for it at */run/systemd/journal/stdout*. Default empty: off.

**-admin-socket** *PATH*
:   UNIX SOCK_DGRAM admin control socket, mode 0600; commands from
    any uid other than root (or journald's own) are refused and logged.
    Accepts the commands **flush** (sent by **slinit-journalctl --flush**) and
    **relinquish-var** (sent by **--relinquish-var**, and by
    **--smart-relinquish-var** when */var* is a separate mount);
    **smart-relinquish** is accepted as an alias. Default */run/slinit-journald.ctl*;
    empty string disables.

**-control-socket** *PATH*
:   slinit control socket for backlog replay at startup. Default
    */run/slinit.socket*; empty string disables replay.

**-pid-file** *PATH*
:   Path to write the daemon's PID. **slinit-journalctl --sync** and
    **--rotate** read it to send **SIGUSR1** and **SIGUSR2** (see
    **SIGNALS**). Default */run/slinit-journald.pid*; empty string
    disables.

**-namespace** *NAME*
:   Journal namespace label — systemd **LogNamespace** equivalent.
    When set, the defaults that were not overridden gain a suffix so
    several daemons can coexist: **-dir** and **-volatile-dir** become
    *DIR.NAME*, **-pid-file** */run/slinit-journald.NAME.pid*,
    **-admin-socket** */run/slinit-journald.NAME.ctl*, and **-socket**
    */run/slinit/events-NAME.sock*. Every incoming event is tagged
    with the namespace so **slinit-journalctl --namespace** can filter.

## Diagnostics

**-dry-run**
:   Print received events to stdout instead of persisting.

**-version**
:   Print the version and exit.

# SYSTEMD'S JOURNAL CLIENTS

Some programs log to systemd's journal alone: dbus-broker does not start
without its socket, and others (podman's *journald* log driver,
python-systemd, **logger --journald**) lose their messages in silence. With
**-native-socket** and **-stdout-socket** the daemon takes them. A service
file for it:

    type = process
    command = /usr/bin/slinit-journald --native-socket=/run/systemd/journal/socket --stdout-socket=/run/systemd/journal/stdout
    ready-check-command = /usr/bin/test -S /run/systemd/journal/stdout
    options = stops-last

A service whose program needs the sockets has **waits-for** on it. Nothing
else changes for services: their output goes where **log-type** says, and
no **JOURNAL_STREAM** is set.

With **-namespace** the paths are not changed: a client in systemd's
namespace *NS* looks in */run/systemd/journal.NS/*.

A path that another daemon serves, such as systemd-journald, is left alone
with a warning, and the rest of the daemon runs on. Only the directory of
the socket is made, so **sd_booted**(3) still says that systemd does not
run. While the daemon is down messages are lost, and a stdout stream ends
when it stops: the program behind it gets EPIPE at its next write.

The sender's ids and name come from the kernel, and a field whose name
starts with **_** is dropped, as systemd-journald drops it. No service is
recorded, as for */dev/log*, but for a stream root opened that names one.
The names slinit itself puts on an entry (*UNIT*, *TS_NSEC*, *MTS_NSEC*,
*SLINIT_TARGET_PID*) are dropped from a sender that is not root, here and on
the events socket.
An entry has every field its sender gave: **slinit-journalctl** shows them
with **-o verbose**, *export* and *json*, and matches them (*FIELD=value*).
The limits are lower than systemd's, and what is over is cut or left out:

- 64 fields an entry; a field given twice keeps its first value
- 64 KiB a value, and 256 KiB an entry, 64 KiB when its sender is not root;
  the message is cut to three quarters of that
- 4 MiB of a file sent in place of a large datagram, 1 MiB when the sender is
  not root; it must be a memfd or on a tmpfs, as libsystemd sends it
- while too many closes are under way, files are not taken
- 48 KiB a line of a stream; 32 streams a user (root has no limit of its
  own), 256 for all but root and 512 in all; each subordinate uid
  (**subuid**(5)) counts as a user of its own
- 1000 entries in 10 seconds from root, 200 from any other user, on both
  sockets together; a warning in the journal says how many were dropped

A stream's forward to syslog, kmsg and the console is not done, and
systemd's **_LINE_BREAK** and **_STREAM_ID** are not stored.

# SIGNALS

**SIGTERM**, **SIGINT**
:   Shut down cleanly.

**SIGUSR1**
:   Flush (fsync) the active journal file.

**SIGUSR2**
:   Rotate the active journal file.

# EXIT STATUS

**0**
:   Clean shutdown (SIGTERM/SIGINT).

**1**
:   Runtime error: the events socket cannot be bound, the journal
    directory is unusable, or the FSS key cannot be loaded.

**2**
:   Usage error, including an unknown **-format**.

# FILES

*/var/log/slinit-journal/\*.journal*
:   Binary-format journal files (SLJRNL01 magic).

*/var/log/slinit-journal/\*.jsonl* (+ *.gz* rotated)
:   JSONL-format journal files.

*/run/slinit/events.sock*
:   Events socket that slinit's emitters connect to.

*/run/systemd/journal/socket*, */run/systemd/journal/stdout*
:   Where systemd's journal clients look for their sockets
    (**-native-socket**, **-stdout-socket**).

*/run/slinit-journald.ctl*
:   Admin control socket (flush / relinquish).

*/run/slinit-journald.pid*
:   Daemon PID file.

*/run/slinit-journald.persisted*
:   The boot and monotonic time of the last event made durable, with
    the directory and format, rewritten after every fsync and on exit
    (default namespace only; since 3.22.0). At the end of a shutdown,
    once the daemon has stopped, slinit reads it and writes the events
    of the same boot logged after that point — the last services
    stopping, the final SIGTERM sweep — into
    *shutdown-YYYYMMDD-HHMMSS-BOOT.journal* (or *.jsonl*) beside the
    daemon's files, which **slinit-journalctl** reads with the rest. It
    never writes into the daemon's own file, which may be sealed. With
    no marker for the running boot nothing is written; after a daemon
    crash a few events may be written twice, none lost. Give the
    daemon's service **options = stops-last** (**slinit-service**(5)) so
    it stops after the others.

# EXAMPLES

Standard install — persistent binary journal with FSS sealing:

    slinit-journald \
      --format=binary \
      --fss-key=/etc/slinit/journal-key

Human-grep-friendly JSONL mode (larger on disk, no sealing):

    slinit-journald --format=jsonl --dir=/var/log/slinit-journal

Namespace-isolated instance (useful for containers or multi-tenant
setups):

    slinit-journald --namespace=web --format=binary

Dry-run to a terminal for debugging:

    slinit-journald --dry-run

# SEE ALSO

**slinit-journalctl**(8), **slinit-journal-migrate**(8),
**slinit**(8), **slinit-service**(5)

The on-disk binary format is described in the source tree, in the
package documentation of *pkg/journalbin/format.go*.

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
