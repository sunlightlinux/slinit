% SLINIT-RUNIT-CONVERT 8 "2026-09-08" "slinit" "Sunlight Linux"

# NAME

slinit-runit-convert - port a runit service directory to a slinit service file

# SYNOPSIS

**slinit-runit-convert** [*flags*] *runit-sv-dir* [*runit-sv-dir* ...]

**slinit-runit-convert** **\--with-sv** */path/to/script* [*argument* ...]

# DESCRIPTION

**slinit-runit-convert** reads one or more runit service directories
(*/etc/sv/*\ *name*) and emits equivalent slinit service files. The
intended workflow is a one-time port during migration: run once per
svdir, review the generated file, remove the runit svdir. A file that
names a script in the svdir still needs it, and one whose script calls
**chpst**, **vlogger** or the like needs that program.

Each svdir becomes a **process** service with **restart = yes**,
**restart-delay = 1** and **working-dir** set to the svdir (runsv runs
*./run* from there). **runsv** never gives up, so the service has
**restart-limit-count = 0** (since 4.24.0). The files in the svdir map as follows:

| runit | slinit |
|---|---|
| *run* | **command**: the daemon line of the script, with a bare command name resolved through **PATH** and its quoted arguments kept whole |
| *finish* | **finish-command =** *interpreter* *svdir*/finish |
| *check* | **ready-check-command =** *interpreter* *svdir*/check |
| *down* | **manual = yes** |
| *conf* | read by the *run* script itself, which is then run by its shell (since 4.24.0; before, an **env-file**) |
| *log/run* | a companion service *name*-log with **consumer-of** *name*; **log-type = pipe** and **waits-for** *name*-log on the primary; with *log/down* the companion is **manual** and there is no **waits-for** |
| *control/* **t h a i q k 1 2 p c** | **control-command-TERM** and so on (since 4.24.0); the signal is sent if the script fails, as **runsv** does |
| *control/* **d u o x** | not mapped, with a warning |
| `sv check DEP` in *run* | **waits-for: DEP**, and the check left out; none is written for the service itself, nor for one inside an **if** of a script that also checks the service itself |

The *interpreter* is the one on the script's `#!` line, with its
argument (`#!/bin/sh -e`), as **runsv** executes the script; **/bin/sh**
for a script without one. A *run* script that does more than start the
daemon is run the same way.

Nothing answers **sv** under slinit, so `sv check DEP || exit 1` would
end every start (and did, before 4.24.0). A line that is this and
nothing more, outside any **if**, loop or function, is left out: a
script that must still run in a shell does so with **sv** doing nothing.
A script with any other use of **sv**, and a *finish*, *check* or control
script that has one, is run as **slinit-runit-convert \--with-sv**
*script* (since 4.24.0), by the path the program had when it converted.
That gives the script an **sv** which asks **slinitctl**(8) about the
service named by the last part of the path; *name*/log is *name*-log. It
is a function of the shell: a script for an interpreter that is no shell,
or one that calls */usr/bin/sv* or **exec sv**, gets a warning. slinit
before 4.24.0 has no **\--with-sv**: convert again after going back to one.

**runsv** runs *finish*, *check* and the control scripts itself, as root
in the svdir. They stay so where **chpst -u** makes a **run-as**
(**+** before the command); with a *check* script, or with **chpst -C**
and any of them, *run* is run by its shell and keeps **chpst**. With
*finish* or a control script, **hook-timeout** is 60: **runsv** waits for
them without a limit. One that hangs holds a stop, and so a shutdown, up
for that minute, whatever **stop-timeout** says; set **hook-timeout** lower
where that is too long. **runsv** runs neither for the log service, so *log/finish*
and *log/control* are left out. A script that is a program, or a link to
one, is the command itself.

**chpst** options in the *run* script map where slinit has an
equivalent: **-u** → **run-as**, **-b** → argv[0], **-e** → **env-dir**
(a relative directory is taken from the svdir, where **chpst** runs),
**-d** / **-m** → **rlimit-data**, **-o** → **rlimit-nofile**,
**-c** → **rlimit-core**, **-/** → **chroot**, **-C** → **working-dir**,
**-l** / **-L** → **lock-file**, **-P** → **new-session**, **-0**,
**-1**, **-2**, **-N** → **close-stdin** / **-stdout** / **-stderr**.
**-U**, **-n**, **-A**, **-p**, **-f**, **-r**, **-t**, **-F** and
**-I** are reported as not mapped. Flags group as with **getopt**:
**-P0** is **-P** and **-0**, and a flag that takes a value ends the
group (**-Pu** *user*).

Single-input mode writes to standard output, the companion log
service (if any) following the primary after a separator comment.
Batch mode (**--output-dir**) writes one file per service into *DIR*,
named after the svdir's basename (and *name*-log).

Warnings — something was dropped or will not behave as it did — are
always printed on stderr; notes about mappings that did happen are
printed only with **-verbose**.

# FLAGS

**-output-dir** *DIR*
:   Batch mode: write the slinit files into *DIR*, which is created if
    missing. Without this flag, output goes to stdout and only one
    svdir may be passed at a time.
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
:   For each converted svdir whose name has a */var/service/*\ *name*
    symlink (runit had it enabled), print a **slinitctl enable** *name*
    line on stderr at the end, so the operator knows which converted
    services to auto-start.

**-verbose**
:   Also print the per-service conversion notes to stderr — which
    dependencies were inferred and which run scripts were wrapped.
    Warnings, such as the **chpst** options that could not be mapped,
    are printed without it.

**\--with-sv** *script* [*argument* ...] (since 4.24.0)
:   Convert nothing: run *script*, a shell script given by its absolute
    path, with an **sv** that works under slinit. Recognised only as the
    first argument; written into the files that need it.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# EXAMPLES

Convert a single svdir and inspect the result:

    slinit-runit-convert /etc/sv/nginx > /etc/slinit.d/nginx

Bulk-convert every runit svdir into a slinit config directory:

    slinit-runit-convert --output-dir=/etc/slinit.d \
      --verbose /etc/sv/*

Preview a bulk conversion with enable-mapping suggestions:

    slinit-runit-convert --output-dir=/etc/slinit.d --dry-run \
      --verbose --enable-map /etc/sv/*

# EXIT STATUS

**0**
:   All requested conversions completed.

**1**
:   No input, several inputs without **-output-dir**, the output
    directory could not be created, or one or more svdirs could not be
    read (missing *./run*, permission denied) or written (a symbolic
    link at an output name counts).

**2**
:   Unknown flag.

# SEE ALSO

**slinit-service**(5), **slinit-openrc-convert**(8),
**slinit-systemd-convert**(8), **slinit-check**(8),
**runsv**(8), **sv**(1)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
