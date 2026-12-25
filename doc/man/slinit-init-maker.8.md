% SLINIT-INIT-MAKER 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-init-maker - generate a minimal, bootable slinit
service-description directory

# SYNOPSIS

**slinit-init-maker** [*options*]

# DESCRIPTION

**slinit-init-maker** generates a minimal, bootable slinit
service-description directory. It is inspired by **s6-linux-init-maker**
from the skarnet **s6** suite and produces a layout suitable for use
as the argument to **slinit --services-dir** on a real Linux system.

The generator is intentionally opinionated: it emits a handful of
services — **system-init**, those that bring up the filesystems,
optional **network**, *N* gettys — wired to a single top-level
**boot** target. Users are expected to grow this directory by dropping
their own service files in alongside the ones produced here.

The default output directory is */etc/slinit/boot.d*. Existing files
are preserved unless **--force** is given: the first file that already
exists stops the run with an error, and files written before it are
left in place. A symbolic link at an output name stops the run the same
way, **--force** or not: it is never written through or replaced. Each
file is written to a fresh temporary name in *DIR* and renamed into
place, so an interrupted run leaves no partial file. A file replaced
with **--force** keeps its permission bits (adding only execute bits,
for a script, where it was already readable) and, run as root, its
owner and group; a new file is created with its mode less the umask.

# OPTIONS

**-d**, **--output** *DIR*
:   Service-description directory to populate. Default:
    */etc/slinit/boot.d*.

**-f**, **--force**
:   Overwrite existing files. Without this, the generator refuses to
    touch any file that already exists in *DIR*. A symbolic link is
    refused even with it.

**-n**, **--dry-run**
:   Print the plan — the path and size of every file that would be
    written, marked **x** when executable — without touching the
    filesystem.
    Combine with **--with-mounts** / **--with-network** etc. to
    inspect the full layout before committing.

**--name** *NAME*
:   Name of the top-level boot target service. Default: **boot**.

**--bin** *PATH*
:   Absolute path to the **slinit** binary, embedded into the
    generated README as a hint for users wiring the kernel cmdline.
    Default: */sbin/slinit*.

**-t**, **--ttys** *N*
:   Number of virtual terminals to generate. Each becomes a service
    named *getty-ttyN* (1-indexed). Default: **6**. Set to 0 to skip
    getty generation entirely.

**--getty** *CMD*
:   Getty binary to exec for each tty. Common choices: */sbin/agetty*
    (util-linux), */sbin/mingetty*. Default: */sbin/agetty*.

**--baud** *N*
:   Baudrate passed to agetty via **--keep-baud**. Ignored for getty
    implementations that don't accept it. Default: **38400**.

**--hostname** *NAME*
:   Initial hostname written to the generated env-file as
    *HOSTNAME=NAME*. Empty skips the entry.

**--tz** *ZONE*
:   Default timezone written to the env-file as *TZ=ZONE*. Empty
    skips the entry.

**--with-mounts**
:   Emit the services that bring up what */etc/fstab* lists: **fsck-root**,
    **root-rw**, **fsck**, **system-mounts** and **swap** (only **system-mounts**
    before 4.24.0, and the root stayed as the kernel had mounted it,
    usually read-only). Enabled by default; **--with-mounts=false**
    disables them, for a system whose initramfs does this.

**--with-network**
:   Emit a stub **network** service the user can replace with
    something real (NetworkManager, systemd-networkd shim, manual
    iproute2, etc.).

**--with-shutdown-hook**
:   Write a commented sample shutdown hook to
    *DIR*/*shutdown-hook.sample*. The file is not executable by
    default — the operator decides when to wire it in.

**--version**
:   Print the binary version (set at build time via
    **-ldflags '-X main.version=...'**) and exit.

**-h**, **--help**
:   Print the option list and exit with status 2.

# GENERATED LAYOUT

A typical run with the defaults emits, into *DIR*:

| Path | Purpose |
|---|---|
| boot | Top-level **internal** target (named by **--name**); **waits-for** every other generated service. |
| system-init | **internal** synchronisation marker that the other services depend on; runs nothing. |
| fsck-root | **scripted** service checking the root filesystem while it is read-only (since 4.24.0; this and the next four unless **--with-mounts=false**). When errors are left, or the repair needs a reboot, nothing is mounted or made writable, but the gettys start. What **fsck**(8) says goes to the console and the journal: **slinitctl status fsck-root** shows it. |
| root-rw | **scripted** service running */bin/mount -o remount,rw /* (since 4.24.0). Its failure holds up nothing. |
| fsck | **scripted** service checking the other local filesystems of */etc/fstab*, without the mounted and the **noauto** ones; a **nofail** device may be missing (since 4.24.0). When it fails, **system-mounts** does not start, but the root is writable and the swap on. Its messages go where those of **fsck-root** do. |
| system-mounts | **scripted** service running */bin/mount -a*. The gettys wait for it (since 4.24.0), and start also when it fails. |
| swap | **scripted** service running */sbin/swapon -a* (since 4.24.0). |
| network | Stub bring-up (only with **--with-network**). |
| getty-ttyN | One **process** service per VT running *GETTY* **--keep-baud** *BAUD* *ttyN* **linux**, with **restart = true** and an **inittab-id** / **inittab-line**. |
| env | **KEY=VALUE** file with **PATH**, and **HOSTNAME** / **TZ** when given. It is not loaded automatically: pass it to **slinit --env-file**. |
| README.md | The kernel command line to boot with, naming *DIR* (since 4.24.0; before, it left that out and slinit looked in */etc/slinit.d*), the **slinit-check** command for the layout, what the first boot needs (a getty on a serial line and */dev/pts*, which the layout does not have, among it) and what to do when a check fails. |
| shutdown-hook.sample | Commented template, not executable (only with **--with-shutdown-hook**). |

# EXIT STATUS

**0**
:   Plan executed successfully (or **--dry-run** printed cleanly).

**1**
:   Filesystem error, attempted overwrite without **--force**, or
    other recoverable failure.

**2**
:   Bad command-line arguments, or **--help**.

# EXAMPLES

Generate a default layout under */etc/slinit/boot.d*:

```
slinit-init-maker
```

Generate a 4-tty server layout with a custom output dir and a stubbed
network bring-up:

```
slinit-init-maker -d /etc/slinit/boot.d -t 4 --with-network --hostname node1
```

Inspect what would be written without touching the disk:

```
slinit-init-maker -n -d /tmp/slinit-test --with-shutdown-hook
```

# SEE ALSO

**slinit**(8), **slinitctl**(8), **slinit-service**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
