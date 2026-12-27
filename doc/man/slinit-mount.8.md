% SLINIT-MOUNT 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-mount - autofs lazy mount daemon for slinit

# SYNOPSIS

**slinit-mount** [*options*]

**slinit-mount** **-d** */etc/slinit.d/mount.d* **--foreground**

**slinit-mount** **mount**|**umount**|**swapon**|**swapoff**|**automount** [*options*] ...

# DESCRIPTION

**slinit-mount** is a small daemon that sets up autofs mount points so
that filesystems are mounted on demand the first time something
accesses them, and (optionally) unmounted again after an idle timeout.

It is meant to be supervised as an ordinary slinit service and acts as
a slinit-native replacement for systemd's automount unit type. Mount
points are described by **\*.mount** files directly inside one or
more "mount-unit" directories (a directory that does not exist is
skipped); **slinit-mount** scans those directories,
sets up an autofs trigger for each entry, and reconciles the live state
on **SIGHUP**.

For one-shot mounting at boot, write a systemd **.mount** unit, which
**slinit**(8) loads as a service (since 4.25.0), or a scripted service
that runs **mount**(8) — the daemon is for the lazy-mount
case where the operator prefers paying the mount cost on first access.

# COMMANDS

Since 4.25.0. With one of these as its first argument **slinit-mount** is
no daemon of a directory but does what one systemd **.mount**, **.swap** or
**.automount** unit asks for: the services slinit makes of those units run
them. They call **mount**(8), **umount**(8), **swapon**(8) and
**swapoff**(8), util-linux's or busybox's.

**slinit-mount mount** [**-s**] [**-w**] [**-t** *TYPE*] [**-o** *OPTIONS*] [**-m** *MODE*] [**\--device-timeout** *SECONDS*] [**\--remount**] *WHAT* *WHERE*
:   Mounts *WHAT* (also *UUID=*, *LABEL=*, *PARTUUID=* and *PARTLABEL=*)
    on *WHERE*, which is made if it is missing, with *MODE* (0755). A
    device is waited for, *SECONDS* at the most. Something mounted there
    already is taken as the mount. **-s** has unknown options ignored
    (**SloppyOptions=**), **-w** fails rather than mount read-only
    (**ReadWriteOnly=**), and **\--remount** applies the options to the
    mount that is there.

**slinit-mount umount** [**-l**] [**-f**] *WHERE*
:   Unmounts every mount stacked on *WHERE*. During a shutdown a local
    one is left to slinit, which unmounts what is left when all processes
    are gone. slinit is asked whether one is under way; while its boot
    service is stopped it counts as one, and a warning on standard error
    says that the mount was left. Without an answer within 5 seconds
    nothing is unmounted and the exit status is 1. **swapoff** does the
    same. Under a slinit whose control socket is not at the default path,
    *$SLINIT_SOCKET_PATH* has to be in its environment for it to be asked.

**slinit-mount swapon** [**-o** *OPTIONS*] [**\--device-timeout** *SECONDS*] *WHAT*, **slinit-mount swapoff** *WHAT*
:   Start and stop swapping on a device or a file.

**slinit-mount automount** [**-t** *TYPE*] [**-o** *OPTIONS*] [**-s**] [**-w**] [**-m** *MODE*] [**\--mount-mode** *MODE*] [**\--idle** *SECONDS*] [**\--mount-timeout** *SECONDS*] [**\--device-timeout** *SECONDS*] [**\--ready-fd** *N*] *WHAT* *WHERE*
:   Runs in the foreground with an autofs trigger on *WHERE*, mounts *WHAT*
    there at the first access, and unmounts it when nothing used it for
    **\--idle** seconds. **\--ready-fd** is written a newline once the
    trigger is there.

# OPTIONS

**-d**, **--mount-dir** *DIR*
:   Mount-unit directory to scan. May be repeated. Default:
    */etc/slinit.d/mount.d*.

**-f**, **--foreground**
:   Accepted for compatibility. **slinit-mount** never daemonises; it
    always runs in the foreground, as a slinit-supervised process
    should.

**-v**, **--verbose**
:   Verbose logging — every mount/unmount and every reconcile pass
    is logged.

**-p**, **--socket-path** *PATH*
:   slinit control socket used to wait for **after** services.
    Default: the socket of the instance **slinit-mount** runs under,
    resolved as **slinitctl**(8) does — *$DINIT_SOCKET_PATH* or
    *$SLINIT_SOCKET_PATH* if set, else */run/slinit.socket* when run
    as root, otherwise *$XDG_RUNTIME_DIR/slinitctl*, or
    *$HOME/.slinitctl* when **XDG_RUNTIME_DIR** is unset. Only
    contacted when some unit uses **after**.

**--expire-interval** *N*
:   Seconds between idle-timeout sweeps. Default: **60**. Mount units
    with **timeout=0** (or no **timeout**) are never expired regardless
    of this value.

**-h**, **--help**
:   Print a usage summary and exit.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# MOUNT UNIT FORMAT

A mount-unit file is a key=value document; the unit's name is the file
name without **.mount**. Blank lines and lines starting with **#** are
ignored, and an unrecognised key is an error. Recognised keys:

**description**
:   Free-form description.

**what**
:   Source device or path (e.g. */dev/sda1*; required). Since 4.24.0
    **UUID=**, **LABEL=**, **PARTUUID=** and **PARTLABEL=** name a
    device as in **fstab**(5). It is looked for in */dev/disk* at each
    mount request, so **udev**(7) or an equivalent has to run.

**where**
:   Mount point (absolute path; required). Of two files with the same one
    the later is used, the directories taken in the order given and the
    files by name, and a warning is logged (since 4.23.0). A mount point
    below another is set up after it and taken down before it (since
    4.23.0); when the outer one has waited for an **after** service, the
    inner one is taken down and set up again on it.

**type**
:   Filesystem type (required). The filesystem is mounted with
    **mount**(2); no **mount.***type* helper is run. For **nfs** and
    **nfs4** the server's address is looked up and passed as **addr=**
    unless **options** has one (since 4.24.0). The rest of what
    **mount.nfs**(8) does is left out: give **vers=** where the kernel's
    default is not the server's, and **nolock** where no
    **rpc.statd**(8) runs for version 3.

**options**
:   Comma-separated mount options, split as **mount**(8) splits them.
    The generic ones become **mount**(2) flags: **ro**/**rw**,
    **nosuid**/**suid**, **nodev**/**dev**, **noexec**/**exec**,
    **sync**/**async**, **dirsync**, **mand**/**nomand**,
    **noatime**/**atime**, **relatime**/**norelatime**,
    **strictatime**/**nostrictatime**, **nodiratime**/**diratime**,
    **lazytime**/**nolazytime**, **nosymfollow**/**symfollow**,
    **silent**/**loud**, **bind**, **rbind** and **remount**; of two
    that contradict each other the later wins, and **noatime**,
    **relatime** and **strictatime** exclude one another. **defaults**
    and the fstab-only options (**auto**, **noauto**, **nofail**,
    **\_netdev**, **user**, **nouser**, **users**, **owner**,
    **group**, **comment=**, **helper=**, **uhelper=** and any
    **x-** or **X-** option) are dropped; as for **mount**(8) run by
    root, **user** and its kin imply nothing. Everything else is passed
    to the filesystem as its data string.

    A **bind** or **rbind** mount takes its per-mount flags (**ro**,
    **nosuid**, **nodev**, **noexec**, the access-time options,
    **nosymfollow**) through a second, remount call, as **mount**(8)
    does; flags the options do not name keep the source mount's value.
    If that remount fails the bind is unmounted and the request fails,
    rather than leaving a mount weaker than asked for. On an **rbind**
    the flags apply to the top mount only.

**timeout**
:   Idle timeout in whole seconds. **0**, the default, means "never
    auto-unmount".

**autofs-type**
:   **indirect** (default) or **direct**, matching the autofs flavours.

**directory-mode**
:   Permissions, in octal, used for auto-created mount-point
    directories. Default **0755**.

**after**
:   slinit services that must be STARTED before the autofs mount is
    set up (**after: a b** for several names). The unit is set up
    only once all of them are started, however long that takes: there
    is no timeout. **slinit-mount** logs once that the unit is waiting
    and on which services, and follows their state over the control
    socket (see **--socket-path**). If the socket cannot be reached,
    or a named service does not exist, that is logged and retried
    every few seconds. A service that stops after the mount is set up
    does not tear it down: the mount stays until the unit is removed
    or changed on reload, or the daemon exits. Units without **after**
    are set up immediately.

# RELOAD

On **SIGHUP**, **slinit-mount** re-reads every mount-unit directory,
diffs the result against the running state (units are matched by
**where**), and:

- tears down units that have been removed or whose configuration
  changed in a way that requires re-establishing the autofs mount,
- registers any new units,
- sets up again the units below a mount point that it tore down or
  registered (since 4.23.0),
- leaves the other unchanged units alone, whether already set up or
  still waiting for their **after** services.

A change to **after** counts as a configuration change like any other
key: the unit is torn down (or stops waiting) and is then deferred
again until its new **after** services are all started.

This is the recommended way to deploy a new mount unit without
disturbing in-flight access to the others. A file that fails to parse
or validate is named in a warning and skipped, and a unit in use that
came from it stays as it was (before 4.24.0 the whole reload was
abandoned). If a directory cannot be read, the reload is abandoned and
the running state is kept.

# EXIT STATUS

**0**
:   Clean shutdown (received **SIGTERM** or **SIGINT**), or no mount
    units were found at start-up — the daemon logs that and exits.

**1**
:   Fatal error: every mount-unit file failed to parse or validate at
    start-up (before 4.24.0, any of them), a directory could not be
    read, no autofs mount could be
    established and no unit is waiting for its **after** services, an
    unknown option, or a runtime failure.

# EXAMPLES

Run as a slinit service in the foreground:

```
slinit-mount --foreground -d /etc/slinit.d/mount.d
```

Trigger a config reload after dropping a new **.mount** file:

```
slinitctl signal HUP slinit-mount
```

# SEE ALSO

**slinit**(8), **slinitctl**(8), **slinit-service**(5),
**mount**(8), **autofs**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
