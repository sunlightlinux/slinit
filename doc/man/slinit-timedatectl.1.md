% SLINIT-TIMEDATECTL 1 "2026-08-09" "slinit" "Sunlight Linux"

# NAME

slinit-timedatectl, timedatectl - control the system time and date (slinit-native, D-Bus-free)

# SYNOPSIS

**timedatectl** [*OPTIONS*] **status**\
**timedatectl** [*OPTIONS*] **show**\
**timedatectl** [*OPTIONS*] **set-time** *TIME*\
**timedatectl** [*OPTIONS*] **set-timezone** *ZONE*\
**timedatectl** [*OPTIONS*] **list-timezones**\
**timedatectl** [*OPTIONS*] **set-local-rtc** *BOOL* [**\--adjust-system-clock**]\
**timedatectl** [*OPTIONS*] **set-ntp** *BOOL*

The installed binary is **slinit-timedatectl**; a **timedatectl**
symlink is provided for systemd muscle memory.

# DESCRIPTION

**timedatectl** may be used to query and change the system clock and
its settings, matching the systemd **timedatectl**(1) CLI surface for
local operations. It uses no D-Bus: it reads and writes the on-disk
sources of truth directly, so it also works in a rescue shell. Desktops
change the same settings over D-Bus through **slinit-timedated**(8),
which uses this tool's code (since 3.19.0).

Sources of truth:

- **/etc/localtime** — symlink into */usr/share/zoneinfo* naming the
  current IANA timezone (read via **readlink**(2))
- **/etc/timezone** — Debian-family text file with the zone name;
  only touched when it already exists
- **/etc/adjtime** — line 3 records whether the RTC keeps UTC or
  local time (**UTC** or **LOCAL**); missing file defaults to UTC
- **/dev/rtc** — hardware clock, read via the **RTC_RD_TIME** ioctl
- **/etc/slinit.d/**, **/run/slinit.d/**, **/usr/local/lib/slinit.d/**,
  **/lib/slinit.d/** — slinit's system service directories, probed for a
  time-sync service (chronyd, systemd-timesyncd, ntpd, openntpd, sntp;
  since 3.21.2, all four — before, only */etc/slinit.d/*)

Setting the system time uses **clock_settime**(2) on
**CLOCK_REALTIME** and requires **CAP_SYS_TIME**. Setting the
timezone swaps */etc/localtime* via a tmp-symlink + rename dance so
concurrent readers never observe an inconsistent state.

# COMMANDS

**status**
:   Show current time / timezone / RTC / NTP settings. This is the
    default when no command is given. Two-column text table; empty
    fields are omitted. With **\--json** output is machine-readable.

    "System clock synchronized" is the kernel's answer (**adjtimex**(2)),
    as in systemd. Whether the NTP service runs is asked of slinit, whose
    control socket is root's; for any other user it is read from
    **slinit-timedated**(8)'s *NTP* property over the system bus
    instead, and shown as *unknown* if that fails too (since 3.22.1;
    before, a user saw "no" and "inactive" whatever the truth).

**show**
:   Emit the same fields as **KEY=VALUE** lines with timestamps in
    microseconds since the Unix epoch, matching the systemd
    D-Bus-property dump format. **\--property** and **\--value** narrow
    it down.

**set-time** *TIME*
:   Set the system clock. Accepted forms:

    - **now** — the current wall-clock instant (no-op sanity test)
    - **@**\ *EPOCH* — decimal seconds since 1970 (fraction ok)
    - RFC 3339, e.g. *2024-01-15T14:30:00Z* or with an offset
    - systemd form: *YYYY-MM-DD HH:MM[:SS]* in local time
    - *HH:MM[:SS]* — today's date at the given time
    - Relative: *+5min*, *-2h*, *+1d*, *+30s* (unit suffixes match
      **systemd-analyze**(1) timespan)
    - since 4.22.0, anything else **systemd.time**(7) takes: a date
      alone, *tomorrow*, *+1h 30min*, a time zone at the end

    The hardware clock is written too (since 4.22.0; before, the next
    boot started from the old time). Where that fails, as on a machine
    without one or without **hwclock**(8), the change stands and a
    warning is printed. Quote a *TIME* with a space in it: a second
    argument is refused.

**set-timezone** *ZONE*
:   Validate *ZONE* against */usr/share/zoneinfo* and update
    */etc/localtime* atomically. If */etc/timezone* is already
    present, it is refreshed too. An uncommented **TIMEZONE=** in
    */etc/rc.conf*, which slinit-services' boot script applies on
    every boot, is rewritten to *ZONE* as well (since 3.19.0); an
    rc.conf without one is left alone. A zone's name is made of
    letters, digits, `-`, `_`, `+` and single slashes. *UTC* is always
    taken: where no such zone is installed, */etc/localtime* is removed,
    which means the same (since 4.22.0). With the hardware clock in
    local time, it is rewritten in the new zone's (since 4.22.0).

**list-timezones**
:   Print every known zone, one per line, sorted. Prefers
    *tzdata.zi*, which has the aliases too (since 4.22.0), falls back to
    *zone1970.tab* and *zone.tab*, and finally to walking the zoneinfo
    tree for TZif-magic files. *UTC* is always listed.

**set-local-rtc** *BOOL* [**\--adjust-system-clock**]
:   Record whether the RTC keeps local time (*BOOL* = true / yes /
    on / 1) or UTC (false / no / off / 0) by writing */etc/adjtime*
    line 3. When that changes the mode, the hardware clock is rewritten
    to match with **hwclock**(8), and a failure to do so is a warning
    (since 4.22.0; before, it kept the old contents, and the next boot's
    clock was wrong by the zone's offset). With
    **\--adjust-system-clock** it is rewritten even if the mode stays the
    same, and a failure is an error. This differs from systemd, where the
    option sets the system clock from the hardware clock.

**set-ntp** *BOOL*
:   Enable or disable the local time-sync service. slinit-timedatectl
    looks in slinit's system service directories for the first of
    *chronyd*, *systemd-timesyncd*, *ntpd*, *openntpd*, *sntp*, then calls
    **slinitctl enable / disable** and **start / stop** as
    appropriate. Absence of any known service yields a clear error.

# OPTIONS

**-h**, **\--help**
:   Show usage and exit.

**\--version**
:   Print the slinit version and exit.

**\--no-pager**
:   Do not pipe output through a pager. Accepted; slinit-timedatectl
    does not run a pager anyway.

**\--no-ask-password**
:   Accepted for compatibility with the systemd CLI; slinit-timedatectl
    never prompts interactively.

**\--adjust-system-clock**
:   Only meaningful with **set-local-rtc**; see above.

**\--json**=*MODE*
:   Emit output as JSON. *MODE* is *off* (text; the default),
    *pretty* (indented), or *short* (single line). *NTPSynchronized* is
    the kernel's answer, as with **show** (since 4.23.0; before, it said
    whether the NTP service runs, which is *NTP*), and *RTCTime* is left
    out when there is no hardware clock to read.

**-j**
:   Shorthand for **\--json**=*pretty* on a TTY, or **\--json**=*short*
    otherwise.

**-p**, **\--property**=*NAME*
:   With **show**, print only the property *NAME*; may be given more than
    once (since 4.22.0; before, it was accepted and ignored).

**\--value**
:   With **show**, print the values without their names (since 4.22.0;
    before, it was accepted and ignored).

**-P** *NAME*
:   The same as **\--value \--property**=*NAME* (since 4.22.0).

**\--**
:   Ends the options (since 4.23.0): **timedatectl set-time \-- -2h**.

**-a**, **\--all**, **\--monitor**
:   Accepted for compatibility. No runtime effect.

# UNSUPPORTED

The following systemd features are accepted at the CLI level (so
scripts do not fail argument parsing) but return an error at runtime:

**-H**, **\--host**=[*USER*@]*HOST*
:   D-Bus over SSH.

**-M**, **\--machine**=*CONTAINER*
:   nspawn container.

**timesync-status**, **show-timesync**, **ntp-servers**, **revert**
:   All specific to systemd-timesyncd, which slinit does not integrate.

# EXIT STATUS

**0**
:   Success.

**1**
:   Runtime error (I/O failure, invalid value, unsupported option).

**2**
:   Command-line usage error.

# FILES

*/etc/localtime*, */etc/timezone*, */etc/adjtime*, */dev/rtc*
:   See DESCRIPTION.

*/usr/share/zoneinfo/tzdata.zi*, *zone1970.tab*, *zone.tab*
:   Preferred sources for **list-timezones**.

# EXAMPLES

Show the current time and settings:

    timedatectl

Switch to Bucharest local time:

    timedatectl set-timezone Europe/Bucharest

Set the wall clock to a specific instant:

    timedatectl set-time '2026-08-09 14:30:00'
    timedatectl set-time '+5min'

Tell the kernel that the RTC keeps UTC (recommended):

    timedatectl set-local-rtc no

Enable NTP-based time synchronization:

    timedatectl set-ntp yes

Machine-readable output:

    timedatectl --json=short status
    timedatectl show

# SEE ALSO

**slinit-timedated**(8), **clock_settime**(2), **hwclock**(8),
**tzset**(3), **tzfile**(5), **adjtime_config**(5), **systemd-analyze**(1)

# NOTES

slinit-timedatectl is a byte-for-byte independent implementation of
the systemd **timedatectl**(1) CLI, written in Go, with zero D-Bus
dependency. It shares no code with systemd's **timedated**; it shares
its code with **slinit-timedated**(8).

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
