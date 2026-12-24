% SLINIT-DELTA 1 "2026-11-30" "slinit" "Sunlight Linux"

# NAME

slinit-delta - find overridden configuration files
(systemd-delta compatible)

# SYNOPSIS

**slinit-delta** [*OPTIONS*] [*SUFFIX*...]

# DESCRIPTION

**slinit-delta** shows which configuration files an administrator, or
another package, has put in front of the ones a package ships (since
4.10.0): systemd's **systemd-delta**(1), with its options and output. A
file can live under */etc*, */run*, */usr/local/lib*, */usr/local/share*,
*/usr/lib* and */usr/share*; the earliest one wins, and each winner that
shadows another is reported:

**[OVERRIDDEN]**
:   replaces the file below it; a **diff -u** of the two follows unless
    **\--diff=no**.

**[MASKED]**
:   is empty or */dev/null*, so the file below it is switched off.

**[EQUIVALENT]**
:   is a symbolic link to the file below it.

**[REDIRECTED]**
:   is a symbolic link elsewhere.

**[EXTENDED]**
:   a file adds to it: a *NAME.d/\*.conf* drop-in of a systemd unit; for a
    slinit service, the *NAME.override* next to the description that
    wins, or, for a system service, the */etc/slinit.conf.d/NAME* overlay
    (**slinit-service**(5), "conf.d overlays" and ".override files"). The
    overlays of a user instance, in the user's own
    *~/.config/slinit.conf.d*, are not looked at.

**[UNCHANGED]**
:   (only with **\--type=unchanged**) nothing shadows it.

The directories are systemd-delta's (*sysctl.d*, *tmpfiles.d*,
*modules-load.d*, *binfmt.d*, *systemd/system*, *systemd/user* and their
*-preset* ones, *udev/rules.d*, *modprobe.d*) and slinit's: the service
directories *slinit.d* and *slinit.d/user*, and *sysusers.d*. The service
directories are searched in slinit's own order: */etc*, */run*,
*/usr/local/lib* and */lib* (shown as */usr/lib* on a merged-*/usr* system)
for the system instance, */etc*, */usr/lib* and then */usr/local/lib* for a
user instance's system services. An *.override*
file in a service directory is reported with the service it extends, not
on its own; files the daemons skip (hidden ones, *\~* and *.rpmnew*-like
backups, directories in a drop-in directory) are skipped.

A *SUFFIX* limits the report to one directory (*sysctl.d*,
*slinit.d*); an absolute path to the files under one prefix
(*/usr/lib/slinit.d* reports what overrides or extends the services in
*/usr/lib/slinit.d*, */etc* every directory's under */etc*).

```
$ slinit-delta --diff=no slinit.d
[OVERRIDDEN] /etc/slinit.d/sshd -> /usr/lib/slinit.d/sshd
[EXTENDED]   /usr/lib/slinit.d/udevd -> /etc/slinit.conf.d/udevd

2 overridden configuration files found.
```

# OPTIONS

**-t**, **\--type=***LIST*
:   Report only these kinds, comma-separated: *masked*, *equivalent*,
    *redirected*, *overridden*, *extended*, *unchanged*, and *default*
    for all but *unchanged* (the default).

**\--diff**[=*yes*|*no*]
:   Show the differences of an overridden file (on by default when
    *overridden* is reported).

**\--no-pager**
:   Accepted for systemd-delta's sake; slinit-delta does not page.

**-h**, **\--help**, **\--version**
:   Print the usage or the version.

Options are read as **getopt_long**(3) reads them: anywhere among the
arguments, a long one abbreviated to a unique prefix.

# COMPATIBILITY

On systemd's directories the output is systemd-delta's, which the tests
check against it on a machine that has it. The */etc/slinit.conf.d*
overlays are looked for in their default place; a **slinit \--conf-dir**
elsewhere is not followed.

# EXIT STATUS

0 when the directories could be read, 1 otherwise or for a bad option.

# SEE ALSO

**systemd-delta**(1), **slinit-service**(5), **slinit**(8)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
