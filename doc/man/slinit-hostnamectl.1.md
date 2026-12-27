% SLINIT-HOSTNAMECTL 1 "2026-08-09" "slinit" "Sunlight Linux"

# NAME

slinit-hostnamectl, hostnamectl - control the system hostname (slinit-native, D-Bus-free)

# SYNOPSIS

**hostnamectl** [*OPTIONS*] **status**\
**hostnamectl** [*OPTIONS*] **hostname** [*NAME*]\
**hostnamectl** [*OPTIONS*] **icon-name** [*NAME*]\
**hostnamectl** [*OPTIONS*] **chassis** [*TYPE*]\
**hostnamectl** [*OPTIONS*] **deployment** [*ENV*]\
**hostnamectl** [*OPTIONS*] **location** [*LOCATION*]

The installed binary is **slinit-hostnamectl**; a **hostnamectl**
symlink is provided for systemd muscle memory. Both names dispatch to
the same parser and behave identically.

# DESCRIPTION

**hostnamectl** may be used to query and change the system hostname
and related settings, matching the systemd **hostnamectl**(1) CLI
surface for local operations. It uses no D-Bus: it reads and writes
the on-disk sources of truth directly, so it also works in a rescue
shell. Desktops change the same settings over D-Bus through
**slinit-hostnamed**(8), which uses this tool's code (since 3.19.0).

Sources of truth:

- **/etc/hostname** — static hostname (also written by *hostname*(1))
- **/etc/machine-info** — pretty hostname, icon name, chassis type,
  deployment environment, physical location, hardware/firmware
  metadata (see **machine-info**(5))
- **/etc/machine-id** — 32-hex-character machine identifier
- **/proc/sys/kernel/random/boot_id** — boot identifier
- **/etc/os-release** — OS pretty name, CPE, home URL
- **/sys/class/dmi/id/\*** — DMI vendor / product / chassis / BIOS
- **uname**(2) — kernel and architecture

Three variants of the hostname coexist:

- **static** — persistent, written to */etc/hostname*
- **transient** — kernel view, set via **sethostname**(2)
- **pretty** — free-form UTF-8, written to */etc/machine-info* under
  **PRETTY_HOSTNAME**

Without a scope flag, setting a hostname updates all three; with
**\--static**, **\--transient**, or **\--pretty**, only the named
variant is written.

# COMMANDS

**status**
:   Show the current hostname and related settings. This is also the
    default when no command is given. Output is a two-column
    "Key: Value" table; empty fields are omitted. With **\--json** or
    **-j**, output is machine-readable JSON with systemd-compatible
    field names. With one of **\--static**, **\--transient** and
    **\--pretty**, only that name is printed (since 4.22.0).

**hostname** [*NAME*]
:   Without an argument, print the current system hostname (kernel
    view), or the one **\--static** or **\--pretty** asks for (since
    4.22.0). With *NAME*, set it per the active scope flags. When any
    of **\--static** or **\--transient** is active, *NAME* must be a
    valid POSIX hostname (1..64 chars, alphanumerics, `-` or `.` not
    at start or end, no consecutive dots, not *localhost*).

    With **no** scope flag, all three are set to *NAME* — the kernel
    name, */etc/hostname* and the pretty name. A pretty name chosen
    earlier is therefore overwritten; set the static and transient
    names with **\--static \--transient** to keep it. An empty *NAME*
    with **\--pretty** removes **PRETTY_HOSTNAME**.

**icon-name** [*NAME*]
:   Get or set the icon name for the host (freedesktop.org icon
    naming spec, e.g. *computer-laptop*). Setting an empty string
    clears the field.

**chassis** [*TYPE*]
:   Get or set the chassis type. Accepted values: *desktop*, *laptop*,
    *convertible*, *server*, *tablet*, *handset*, *watch*, *embedded*,
    *vm*, *container*. When unset in */etc/machine-info*, **status**
    auto-detects the chassis from the SMBIOS chassis_type and from
    container / hypervisor hints.

**deployment** [*ENV*]
:   Get or set the deployment environment (e.g. *production*,
    *staging*, *devel*).

**location** [*LOCATION*]
:   Get or set the physical location (free-form string, e.g.
    *Bucharest, RO*).

**tags** [*TAG*...] (since 4.6.0)
:   Print the machine tags (*TAGS=* in */etc/machine-info*, the *Tags*
    property of **slinit-hostnamed**), colon-separated, or set them: plain
    arguments replace the whole list (an empty one clears it), an
    argument starting with **+** adds its colon-separated tags and one
    starting with **-** removes the tags that match its globs; the two
    kinds may not be mixed. A glob is matched against the whole tag (since
    4.22.0): **-role=*** removes the tag *role* with any value, **-role**
    only the tag *role* that has none. One value is kept for each key, and
    *gpu* and *gpu=2* are two tags (since 4.22.0). A tag cannot have the
    characters of a glob. Put **--** first when the first argument
    starts with **-**.

    With **\--apply** and no *TAG* (since 4.25.0) the files
    *\*.tags* of */etc/machine-tags.d*, */run/machine-tags.d*,
    */usr/local/lib/machine-tags.d* and */usr/lib/machine-tags.d* are
    applied to the current tags, as systemd's **machine-tags.d**(5): all
    files in the order of their names, a file hiding those of the same
    name further down the list (an empty one or a link to */dev/null*
    only hides). Each word of a line that is not a comment adds a tag
    (*NAME* or *+NAME*, replacing one with the same key) or removes
    those matching a pattern (*-PATTERN*). A word that is no tag is
    reported and skipped. Nothing applies these files at boot: run the
    command after changing them.

**set-hostname** *NAME*, **set-icon-name**, **set-chassis**, **set-deployment**, **set-location** (since 4.6.0)
:   The obsolete forms systemd still takes, the same as the commands
    above with an argument.

A value **slinit-hostnamed** refuses, such as one with a newline, and an
argument too many, such as an unquoted location of two words, are errors
(since 4.22.0).

# OPTIONS

**-h**, **\--help**
:   Show usage and exit.

**\--version**
:   Print the slinit version and exit.

**\--apply**
:   With **tags**: apply the *machine-tags.d* files (see above).

**\--transient**
:   Restrict the **hostname** setter to the transient (kernel) name;
    do not touch */etc/hostname* or */etc/machine-info*.

**\--static**
:   Restrict the **hostname** setter to the static name in
    */etc/hostname*; do not touch the kernel view or the pretty name.

**\--pretty**
:   Restrict the **hostname** setter to **PRETTY_HOSTNAME** in
    */etc/machine-info*.

**\--json**=*MODE*
:   Emit **status** output as JSON. *MODE* is *off* (text; the
    default), *pretty* (indented), or *short* (single line). The other
    commands ignore it.

**-j**
:   Shorthand for **\--json**=*pretty* on a TTY, or **\--json**=*short*
    when stdout is not a TTY.

**\--no-ask-password**
:   Accepted for compatibility with the systemd CLI; slinit-hostnamectl
    never prompts interactively.

# UNSUPPORTED OPTIONS

The following systemd options are accepted at the CLI level (so scripts
that pass them do not fail argument parsing) but return an error at
runtime:

**-H**, **\--host**=[*USER*@]*HOST*
:   Operating on a remote host would require the D-Bus-over-SSH bridge
    that systemd ships. slinit-hostnamectl deliberately has no D-Bus
    dependency.

**-M**, **\--machine**=*CONTAINER*
:   Operating on a *systemd-nspawn* container requires the nspawn
    bus proxy. slinit does not integrate with nspawn.

# EXIT STATUS

**0**
:   Success.

**1**
:   Runtime error (I/O failure, invalid value, unsupported option).

**2**
:   Command-line usage error.

# FILES

*/etc/hostname*
:   Static hostname.

*/etc/machine-info*
:   Pretty hostname, icon name, chassis, deployment, location, and
    hardware/firmware metadata. See **machine-info**(5).

*/etc/machine-id*, */proc/sys/kernel/random/boot_id*
:   Read-only sources for the **Machine ID** and **Boot ID** fields
    in **status** output.

# EXAMPLES

Show the current settings:

    hostnamectl

Set every hostname variant to *ceres*:

    hostnamectl hostname ceres

Set only the pretty name (spaces allowed):

    hostnamectl --pretty hostname 'Ceres VM'

Tag the machine's chassis as a server:

    hostnamectl chassis server

Emit machine-readable JSON:

    hostnamectl --json=short status

# SEE ALSO

**slinit-hostnamed**(8), **machine-info**(5), **hostname**(1),
**hostname**(5), **sethostname**(2), **os-release**(5)

# NOTES

slinit-hostnamectl is a byte-for-byte independent implementation of
the systemd **hostnamectl**(1) CLI, written in Go, with zero D-Bus
dependency. It shares no code with systemd's **systemd-hostnamed**;
it shares its code with **slinit-hostnamed**(8).

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
