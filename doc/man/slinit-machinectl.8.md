% SLINIT-MACHINECTL 8 "2026-09-08" "slinit" "Sunlight Linux"

# NAME

slinit-machinectl - inspect and manage slinit's local container registry

# SYNOPSIS

**slinit-machinectl** *command* [*arguments*]

# DESCRIPTION

**slinit-machinectl** is the query/CRUD tool for the file-backed
container registry at */run/slinit/machines/*. Every container that
**slinit-nspawn**(8) launches writes one plain-text file into the
registry, named after the machine, holding its PID and optionally its
class, rootfs and owning service. **slinit-machinectl** reads and
mutates those files.

The registry is intentionally simple — one file per machine, all
plain text: the PID on the first line, then optional **CLASS=**,
**SERVICE=**, **ROOT=** and **STARTTIME=** lines. **STARTTIME=** is the
process's start time in clock ticks since boot (field 22 of
*/proc/*\ *pid*\ */stat*), recorded at registration; with the PID it
identifies the process, so an entry left behind by a launcher killed
with **SIGKILL** is not mistaken for a live machine once the PID is
reused. Register always writes **STARTTIME=** (**0** when the start
time could not be read); an entry without the line was written by an
older slinit. A file that does not end in a newline, has a line that
is not *KEY*=*VALUE* after the PID, or is a *name*\ **.tmp** entry
without **STARTTIME=** (the temporary file of an older slinit that
died before renaming it into place) is not a registry entry: **list**
skips it, and **status**, **show** and **slinit-journalctl -M** report
it as an error. Scripts that prefer direct
filesystem access can read/write the files with **cat**(1) and
**sed**(1); this tool exists for interactive use, liveness probes,
and shell one-liners.

# COMMANDS

**register** *name* *pid* [**--class=**\ *class*] [**--service=**\ *svc*] [**--root=**\ *path*]
:   Create a registry entry named *name* pointing at *pid*. Optional
    metadata: *class* (typically **container**), *service* (the slinit
    service name that owns this machine, if any), *root* (rootfs path
    on the host; when empty, */proc/*\ *pid*\ */root* is used). An
    existing entry with the same name is overwritten. *name* is 1–64
    characters from **A–Z a–z 0–9 _ - .**, not starting with **.** or
    **-**; *pid* must be greater than 1. The start time of *pid* is
    recorded when it can be read. *class*, *service* and *root*
    must not contain control characters (a newline would start a line
    of its own in the registry file).

**unregister** *name*
:   Remove the registry entry for *name*; removing an entry that does
    not exist succeeds. Does NOT kill the underlying process — use
    **slinitctl signal** or **kill**(1) for that.

**list**
:   Print a table with the columns NAME, PID, ALIVE, CLASS, SERVICE and
    ROOT. ALIVE is **yes** when the PID still names the registered process,
    **no** when no process has it, **reused** when a process has it
    that started after the entry was registered (its start time differs
    from **STARTTIME=**), and **unknown** when a process has it but its
    */proc* entry cannot be read (for instance */proc* mounted with
    **hidepid=**) or the entry has **STARTTIME=0**. A process owned by
    another user counts: it need not be signalable. An entry without
    **STARTTIME=**, written by an older slinit, has nothing that tells
    its process from one that reused the PID: while a process has the
    PID it is **legacy**, and is used as that slinit used it (**status**
    says **Alive: true**, **slinit-journalctl -M** accepts it), so
    containers running across an upgrade keep working. Re-registering
    the machine (restarting the container) records its start time and
    enables the **reused** check. Dead entries are not removed
    automatically (garbage-collection is the operator's
    responsibility).

**status** *name*
:   Show one machine's fields plus liveness in an aligned block:
    **Alive:** is **true** only when ALIVE above would be **yes** or
    **legacy**, and
    **State:** says why not. Suitable for direct terminal reading.

**show** *name*
:   Print the entry in registry-file form — the PID line followed by
    the non-empty **CLASS=**, **SERVICE=** and **ROOT=** lines, and
    **STARTTIME=** unless the entry is legacy.
    Suitable for scripts that want to parse it with their own tools.

# OPTIONS

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

**-h**, **\--help**, **help**
:   Print the usage text and exit 0.

# ENVIRONMENT

**SLINIT_MACHINES_DIR**
:   Override the registry directory (default */run/slinit/machines/*).
    Used by tests and rootless setups where writing to */run/* is not
    permitted.

# EXIT STATUS

**0**
:   Command completed successfully.

**1**
:   Error: no such machine (**status**, **show**), an invalid name or
    PID, a wrong number of arguments to a subcommand, an unknown option
    to **register**, permission denied on the registry directory, or a
    malformed registry file.

**2**
:   No subcommand, or an unknown one.

# FILES

*/run/slinit/machines/*\ *name*
:   Registry entry for one machine: the PID on line 1, then optional
    *KEY*=*VALUE* lines. Not a systemd .machine file — the format is
    deliberately smaller.

*/run/slinit/machines/.lock*
:   Held for a moment by who changes an entry (since 4.24.0). No entry,
    and not listed.

# EXAMPLES

Register an already-running container by PID (useful when an outer
harness launched the container without going through
**slinit-nspawn**):

    slinit-machinectl register alpine-svc 12345 \
        --class=container --root=/var/lib/machines/alpine-svc

List every registered machine and their liveness:

    slinit-machinectl list

Query one machine's state:

    slinit-machinectl status alpine-svc

Feed a registry entry into a script:

    slinit-machinectl show alpine-svc | head -n 1    # the PID

# SEE ALSO

**slinit-nspawn**(8), **slinit-journalctl**(8), **slinitctl**(8),
**slinit**(8)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
