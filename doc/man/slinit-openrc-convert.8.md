% SLINIT-OPENRC-CONVERT 8 "2026-09-08" "slinit" "Sunlight Linux"

# NAME

slinit-openrc-convert - port an OpenRC init.d script to a slinit service file

# SYNOPSIS

**slinit-openrc-convert** [*flags*] *init.d-script* [*init.d-script* ...]

# DESCRIPTION

**slinit-openrc-convert** reads one or more OpenRC-style init.d
scripts and emits equivalent slinit service files. The intended
workflow is a one-time port during migration: run once per script,
review the generated file, then remove the init.d script. A file
that does not start with a **#!** line is rejected.

Script variables are mapped as follows:

| OpenRC | slinit |
|---|---|
| **command**, plus **command_args** / **command_args_foreground** / **command_args_background** | **command** |
| **command_user** | **run-as** |
| **directory** | **working-dir** |
| **chroot** | **chroot** |
| **pidfile** | **pid-file** (self-forking daemon only, see below) |
| **stopsig** | **term-signal** |
| **umask** | **umask** |
| **respawn_delay**, **respawn_max**, **respawn_period** | **restart-delay**, **restart-limit-count**, **restart-limit-interval** (under **supervisor=supervise-daemon** only) |
| **no_new_privs=yes** | **options = no-new-privs** |
| **command_background=yes** | **type = process** |
| **description**, **name** | comments |
| */etc/conf.d/NAME*, if it exists | **env-file**, with **env-file-format = systemd** (since 4.21.0) |

The service type follows how OpenRC starts the daemon. With
**command_background=yes** the daemon stays in the foreground and
start-stop-daemon backgrounds it and writes the pidfile itself, so it
becomes **type = process** and **pidfile** is left out: slinit tracks
the PID without one. The same holds when **command_args_foreground** is
set (it is appended to **command**) or **supervisor=supervise-daemon**.
Otherwise start-stop-daemon expects the daemon to fork itself: with a
**pidfile** it becomes **type = bgprocess** with **pid-file**, and
**command_args_background**, the arguments that make it fork, are
appended to **command** as start-stop-daemon appends them; without
one it stays **process** with a warning, as slinit cannot follow a
daemon that forks without a pidfile.

OpenRC respawns a daemon only under **supervisor=supervise-daemon**,
which is also the only supervisor that reads **respawn_\***;
start-stop-daemon, the default, starts the daemon once and leaves it
stopped when it exits. So such a script gets **restart = yes** and its
**respawn_\*** values. An unset **respawn_max** or **respawn_period**
is written as the default of supervise-daemon on OpenRC's development
branch, 10 in 120 seconds (since 4.25.0; before, slinit's own 3 in 10
seconds applied). Released OpenRC up to 0.64.4 has the same count of 10
with a period of 12 seconds; set **respawn_period=12** in the script, or
**restart-limit-interval = 12** in the converted file, to keep that.
Durations with a
unit (*500ms*, *2min*) are written in seconds, and **respawn_period=0**,
which counts for as long as the supervisor runs, as *infinity*. An unset
**respawn_delay** keeps slinit's own delay. Any other script gets **restart = no**,
with a note when **respawn_\*** values were left out. In **depend()**, **need** becomes **depends-on**,
and **want**, **use** and **after** become **waits-for**. slinit fails
to load a service whose dependency does not exist, where OpenRC skips a missing **use**,
**want** or **after** and resolves virtual names such as **net** or
**logger** through other scripts' **provide**; so a **want**, **use**
or **after** is kept only when a script of that name sits in the same
directory as the one converted, and is otherwise left out with a note.
A **need** is always kept, with a warning when no such script exists.
**before**, **provide** and **keyword** cannot be mapped and produce a
warning or note. A **keyword** that keeps the script off a platform
(**-docker**, **-lxc** and the like) is a warning naming the
**keyword** line to add by hand: it is not written out, as slinit fails a
**depends-on** on a service it skips, where OpenRC goes on without it. The body may sit on one line
(**depend() { need net; }**), with commands separated by **;**. It is
shell, and only those verbs are read: a dependency named by a variable
is left out, one inside an **if**, **case** or loop is mapped as if
unconditional, and any other shell in the body is listed; each with a
warning.
Variables such as **required_files**, **required_dirs**,
**start_stop_daemon_args**, **supervise_daemon_args**,
**capabilities**, **output_log** and **extra_commands** are reported
as not mapped.

A quoted value may run on across lines, and a line ending in a
backslash continues on the next one, as in the shell; the newlines in
a value become spaces. The body of a here-document (**<<WORD**,
**<<-WORD**, **<<'WORD'**, **<<"WORD"**) is skipped up to its
terminator line (leading tabs stripped with **<<-**), so an apostrophe
in it opens no quote. A quote or here-document left open to the end of
the script is wrapped (see below) with a warning; **depend()** is then
still looked for line by line, and if it cannot be read either, a
warning says the dependencies were not read.

Only literal values are mapped. A mapped variable whose value the
shell has to compute (a **$VAR** set in */etc/conf.d*, a
**${x:-default}**, **\`cmd\`** or **$(cmd)**), or one assigned in shell
logic (inside an **if**, **case** or loop, behind **&&** or **||**, as
**${x:=default}**, or in a function body), is known only when the
script runs: slinit would expand a **$VAR** in **command** from its own
environment when it loads the service, and the converter cannot tell
which branch OpenRC takes. Such a script is wrapped like one with
custom functions (below), with a warning naming the variable.

A script that defines any of the shell functions **start**, **stop**,
**start_pre**, **start_post**, **stop_pre**, **stop_post**,
**restart**, **status** or **reload** cannot be translated. It becomes
a **scripted** service whose **command** is *WRAPPER script* **start**
and whose **stop-command** is *WRAPPER script* **stop**, so the
original init.d script keeps doing the work; **-wrapper** sets
*WRAPPER*. The default is this program itself with **--openrc-run**
(since 4.24.0; before, */usr/sbin/openrc-run*, which refuses to run a
script on a system OpenRC did not boot, and is in */sbin* on Alpine):
it has to stay installed. The wrapper reads the
script's variables itself, so **pidfile**, **command_user**,
**directory**, **umask**, **stopsig**, **no_new_privs** and the
**respawn_\*** settings are left out of such a file (with a note),
and it gets no **restart**.

Single-input mode writes to standard output. Batch mode
(**--output-dir**) writes one file per input into *DIR*, named
after the input basename.

Warnings — something was dropped or will not behave as it did — are
always printed on stderr; notes about mappings that did happen are
printed only with **-verbose**.

# FLAGS

**-output-dir** *DIR*
:   Batch mode: write one slinit file per input into *DIR*, which is
    created if missing. Without this flag, output goes to stdout and
    only one script may be passed at a time.
    A file already at an output name is replaced, so a rerun
    regenerates it; each file is written to a temporary name in *DIR*
    and renamed into place, so an interrupted run never leaves a
    partial file. A symbolic link at an output name is refused, never
    written through or replaced.
    A replaced file keeps its permission bits (and, run as root, its
    owner and group); a new one is created with mode 0644 less the
    umask. A hard link to the old file keeps the old content.

**-dry-run**
:   With **-output-dir**: print each file that would be written, on
    stderr, without touching the filesystem.

**-enable-map**
:   For each converted script that is linked from
    */etc/runlevels/\*/*, print a **slinitctl enable** *name* line on
    stderr at the end, so the operator knows which converted services
    should be auto-started.

**-wrapper** *PREFIX*
:   Invocation prefix for the fallback (custom start/stop) path.
    Must invoke the init.d script when followed by *script* **start**
    or *script* **stop**. Defaults to this program with
    **--openrc-run**.

**\--openrc-run** *SCRIPT* **start**|**stop**|**status** (since 4.24.0)
:   Convert nothing: run one action of the init script *SCRIPT*, an
    absolute path, as **slinit**(8) does with the scripts it reads
    from */etc/init.d* (FOREIGN SERVICE FORMATS there says what such a
    script can use). Recognised as the first argument only.

**-verbose**
:   Also print the per-service conversion notes to stderr — which
    OpenRC dependencies were left out, and which scripts required the
    fallback wrapper. Warnings are printed without it.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# EXAMPLES

Convert one init.d script and inspect the result:

    slinit-openrc-convert /etc/init.d/nginx > /tmp/nginx.slinit

Bulk-convert an entire */etc/init.d/* directory into a staging area
for review:

    slinit-openrc-convert --output-dir=/tmp/staging \
      --verbose /etc/init.d/*

Preview a bulk conversion without writing anything:

    slinit-openrc-convert --output-dir=/tmp/staging --dry-run \
      --verbose /etc/init.d/*

Convert and also emit enable suggestions for scripts that are in an
OpenRC runlevel:

    slinit-openrc-convert --output-dir=/etc/slinit.d \
      --enable-map /etc/init.d/*

# EXIT STATUS

**0**
:   All requested conversions completed. Fallback-wrapper
    substitutions do not count as errors.

**1**
:   No input, several inputs without **-output-dir**, the output
    directory could not be created, or one or more scripts could not
    be read, had no **#!** line, or could not be written (a symbolic
    link at an output name counts).

**2**
:   Unknown flag.

# SEE ALSO

**slinit-service**(5), **slinit-runit-convert**(8),
**slinit-systemd-convert**(8), **slinit-check**(8),
**rc-service**(8)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
