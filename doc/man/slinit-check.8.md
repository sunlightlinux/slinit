% SLINIT-CHECK 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-check - offline configuration linter for slinit service files

# SYNOPSIS

**slinit-check** [*options*] [*service-name*...]

# DESCRIPTION

**slinit-check** loads and validates slinit service descriptions without
requiring a running **slinit**(8) instance. It is the recommended way to
check service files before deploying them — either on a build host, in a
CI pipeline, or on a live system before a reload.

If no *service-name* is given, **boot** is checked by default.

The linter performs four passes over the loaded service graph:

1. **Parse** every service description reachable from the named roots.
2. **Detect dependency cycles** via DFS with explicit-stack pruning. Only
   the first cycle found is reported, with its full path, and counts as
   one error; the remaining passes still run.
3. **Check dependency depth** against the limit of 32 levels
   (**before** and **after** edges are not counted). Services that
   exceed it are flagged as errors.
4. **Secondary checks** on every loaded service — see *CHECKS PERFORMED*
   below.

# OPTIONS

**-d**, **--services-dir** *DIR*
:   Add *DIR* to the list of service-description directories to search.
    May be repeated. If no **-d** is given (and **-s**/**-u** are also
    absent), the default system directories are used. A later **-s** or
    **-u** replaces the list built so far.

**-s**, **--system**
:   Use the default system service directories: */etc/slinit.d*,
    */run/slinit.d*, */usr/local/lib/slinit.d*, */lib/slinit.d* — the
    daemon's own defaults, in its order (since 4.0.3; before, the list
    was */etc/slinit.d*, */usr/lib/slinit.d*, */lib/slinit.d*). This is
    the default when no explicit **-d** is given.

**-u**, **--user**
:   Use the default user service directories, as the daemon does —
    *$XDG_CONFIG_HOME/slinit.d* and *~/.config/slinit.d* (one of them
    when they are the same, or XDG_CONFIG_HOME is unset), then
    *$XDG_RUNTIME_DIR/slinit.d* when that is set, then the
    system-wide user-mode dirs under */etc/slinit.d/user*,
    */usr/lib/slinit.d/user*, */usr/local/lib/slinit.d/user*.
    A name with no description resolves, as in **slinit -u**, to a
    user unit (*~/.config/systemd/user* ... */usr/lib/systemd/user*),
    never a system unit or an init.d script, read with the user's
    specifiers (since 4.14.0; before, **-u** checked against the
    system units).

**-n**, **--online**
:   Online mode. Connect to the running daemon, retrieve its current
    service-directory list and global environment, and use those for
    the lint pass, in place of any **-d** / **-s** / **-u**. Useful for
    catching drift between a running system and freshly-edited service
    files.

**-p**, **--socket-path** *PATH*
:   Override the control-socket path used by **--online**. Defaults to
    */run/slinit.socket* when running as root without **-u**, otherwise
    *$XDG_RUNTIME_DIR/slinitctl* (falling back to *~/.slinitctl*).

**-e**, **--env-file** *FILE*
:   Load environment variables from *FILE* (KEY=VALUE per line, blank
    lines and lines starting with **#** are ignored) before evaluating
    services. Variables loaded this way are visible to substitution
    inside service-description bodies. An unreadable *FILE* produces a
    warning on stderr, not an error.

**-h**, **--help**
:   Print a usage summary and exit.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# CHECKS PERFORMED

For every service that is successfully loaded, **slinit-check** verifies
that filesystem paths referenced by the description are usable. Each
failure below is a **WARNING**, because a path may legitimately exist
only on the target system:

- **command** and **stop-command** point to absolute paths that exist
  and are executable; one written without a slash is looked for in the
  service's *PATH* (since 4.22.0). A non-**internal**, non-**triggered** service
  with no **command** also warns.
- The other commands a service of its type runs (**pre-start-command**,
  **post-start-command**, **ready-check-command**, **reload-command**,
  **reload-post-command**, **pre-stop-hook**, **finish-command**,
  **healthcheck-command**, **unhealthy-command**) exist and are
  executable, where written as absolute paths (since 4.22.0). The program
  a shell line names is not looked for; some hooks of a systemd unit are
  read as such a line, an **ExecStopPost=** among them.
- **working-dir**, **chroot**, and **env-dir** point to existing
  directories.
- **env-file** exists, unless it is written **-**/*path* (since 4.22.0).
- The directories holding **pid-file**, **logfile** (with
  **log-type = file**), **lock-file**, and a Unix **socket-listen**
  path exist.

Since 4.22.0 a service read from a systemd unit or an init.d script is
checked as a native one is (before, it was only loaded), as it is with
its conf.d overlays and **.override** file; **command** and
**working-dir** are looked for inside the **chroot**, the other commands
outside it, where they run; and a directory
that the start makes itself (**runtime-directory** and the like) is not
missed.

**part-of**, **conflicts**, **on-failure** and **chain-to** name a
service that need not be installed, so the daemon loads such a name
without complaint and the setting then does nothing. Each name that
resolves to no service file, init.d script or systemd unit is a
warning (since 4.1.0): right for a service this host does not have,
and the only sign of a typo. **upholds**, **on-success**,
**propagates-reload-to**, **reload-propagated-from**,
**propagates-stop-to** and **stop-propagated-from** are checked the same
way (all but **upholds** since 4.7.0).

The warnings of a systemd unit, what slinit leaves out of it or reads
otherwise, are shown as the daemon logs them when it loads the unit
(since 4.21.0).

Settings that cannot take effect as written are warnings too (since
4.7.0): a **job-timeout-action** without **job-timeout-sec** (or, since
4.8.0, **job-running-timeout-sec**), which never
fires; a **job-timeout-reboot-argument** whose **job-timeout-action** is
not *reboot*; a **reload-post-command** with no **reload-command** or
**reload-signal**, which never runs (since 4.8.0); and a
**memory-pressure-export** (or **cpu-**, **io-**) set
to *yes* on a service with no cgroup of its own, or one whose **cgroup**
is the root or a *.slice* directory, where nothing is exported.

Since 4.15.0 it also warns about a service with resource settings
(**cgroup-memory-max** and the like) and no **slice**, whose values
would land in the cgroup shared by every service without one, and about
an abstract-socket **socket-listen** under a **socket-permissions** that
would keep other users out (without write for others) or an owner
setting, neither of which an abstract socket has. Control characters in a name or value it reports are
shown escaped.

Since 4.18.0 it warns about a sandbox path
(**temporary-filesystem**, **bind-paths**, **bind-read-only-paths**,
**read-write-paths**, **read-only-paths**, **inaccessible-paths**,
**no-exec-paths**, **exec-paths**) of a service with a **run-as** user
or **dynamic-user** that lies below one of the service's own state-,
cache-, logs- or runtime-directories, or below a directory that user
owns on the machine checked: the user can put a symbolic link there,
and **slinit-runner** then refuses the start (see
**slinit-service**(5), FILESYSTEM SANDBOX). A bind, a tmpfs or an
**inaccessible-paths** entry on */* is an error: the service does not
load. It also warns (since 4.18.0) about an **inaccessible-paths** or
**read-only-paths** entry whose parent directory, on the machine
checked, is not root's or is writable by group or others (a sticky
directory of root's holding an entry of root's excepted): who can
write that directory can rename the entry away or put another in its
place, and **inaccessible-paths** skips a path that does not exist.

Since 4.19.0 it warns about a **run-as** that resolves, on this host,
to a UID or GID inside the dynamic-user range (61184-65519) on a
service without **dynamic-user**: the pool may give the same ID to a
dynamic-user service, and a directory such an ID owns is taken for one
a dynamic-user service left. A **run-as** that does not resolve here
is not checked for this. It also warns about **dynamic-user** when
*fs.protected_hardlinks* is 0 on the machine checked: the service can
then hard-link other users' files into its directories. slinit leaves
a file with a link outside the directory to its owner when the
directory changes hands, and warns at that start; the sysctl set to 1
keeps such links from being made.

**consumer-of** is validated against the producer's service file:

- The producer must exist as a service description (otherwise the
  consumer can never start).
- The producer must be **process**, **bgprocess**, or **scripted**
  — only those types have a process whose output can be piped.
- The producer must declare **log-type = pipe**; otherwise its
  stdout/stderr is not available to the consumer.

Error messages reference the producer by name (not by parsed
description pointer), so a non-existing producer cannot trigger a
nil-pointer dereference — mirroring dinit-check upstream fix
*703e6d3*.

Namespace settings are checked for self-consistency:

- **namespace-uid-map** / **namespace-gid-map** without
  **namespace-user** is an error.
- **namespace-user** without explicit UID/GID maps emits a warning
  (the daemon would fall back to a default 1:1 mapping).
- **namespace-pid** without **namespace-mount** emits a warning
  (the new PID namespace cannot have its own */proc*).
- Overlapping container-ID ranges in UID/GID maps are errors.
- Namespace flags on **internal** or **triggered** services emit a
  warning — there is no process for them to apply to.

Directive-syntax validation is delegated to the parser: every
setting recognised by **slinit-service**(5) is accepted here
(**slinit-supports --list-directives** prints them all, including
recent additions like **bus-name**, **tty-path**, LSM setters
**selinux-context** / **smack-process-label**, the **restrict-\***
hardening cluster, **notify-access**, **guess-main-pid**, and the
**open-file** fd pass-through). An unknown directive is an ERROR;
a syntactically-valid directive whose value is out of range (bad
enum, negative duration, non-absolute path where absolute is
required, invalid D-Bus well-known name, etc.) is also an ERROR
per the parser's own contract.

Every bad line is reported, each as its own ERROR with its file and
line, in the description, its **@include** files, conf.d overlays and
**.override** (since 4.15.0; before, only the first, and fixing it
revealed the next). The daemon still refuses a description at its
first bad line, with the same message. A file that cannot be read, an
unterminated **script** block or an over-long line still ends the
check of that file. A description with errors is not checked further,
so one bad value does not also show up as the findings it would cause.

Non-fatal findings are emitted as **WARNING**; fatal findings are
emitted as **ERROR**.

# EXIT STATUS

**0**
:   No errors. Warnings may have been reported; they do not change the
    exit status, which lets CI pipelines distinguish "broken" from
    "questionable but tolerated".

**1**
:   At least one error was reported, including a named service that
    could not be loaded, or the report could not be written (a full
    disk; since 4.24.0).

**2**
:   A usage error or unrecoverable startup failure (bad option, missing
    required argument, daemon unreachable in **--online** mode).

# EXAMPLES

Lint the default boot graph using the system service directories:

```
slinit-check
```

Lint a specific service from a custom directory:

```
slinit-check -d /etc/slinit.d nginx
```

Lint multiple roots with the running daemon's view of the world:

```
slinit-check --online boot recovery
```

Pre-flight a packaged service against a staging env-file in CI:

```
slinit-check -d ./services -e ./ci.env nginx postgres
```

# SEE ALSO

**slinit**(8), **slinitctl**(8), **slinit-service**(5),
**slinit-monitor**(8)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
