% SLINIT-GETTY 8 "2026-09-11" "slinit" "Sunlight Linux"

# NAME

slinit-getty - minimal built-in login-prompt binary

# SYNOPSIS

**slinit-getty** [**-p**] *TTY* [*BAUD* [*TERM*]]

# DESCRIPTION

**slinit-getty** opens a terminal, prints */etc/issue*, reads a
username, and execs **login**(1). finit-parity: a built-in
alternative to **agetty**(8) / **mingetty**(8) that reduces the
util-linux dependency on embedded slinit installs while still
supporting the classic getty argument shape (any existing
`command = /sbin/agetty ttyS0 115200` service file can switch to
`command = /sbin/slinit-getty ttyS0 115200` byte-for-byte).

## Flow

1. **setsid**(2) — leave the calling session so the tty becomes
   an unclaimed controlling terminal.
2. Open *TTY* as *O_RDWR|O_NOCTTY* and reclaim it from the previous
   session, as **agetty**(8) does: **fchown**(2) to root and the *tty*
   group, **fchmod**(2) to 0620 (0600 when there is no *tty* group),
   then **vhangup**(2), which revokes every descriptor a leftover
   process of the last user still holds, and open it again. *SIGHUP*
   is ignored around the hangup so it does not end slinit-getty itself.
   Failures (not root, read-only */dev*) are reported on stderr and the
   prompt still appears. Then **dup2**(2) it as fd 0/1/2.
3. **ioctl**(2) *TIOCSCTTY* to claim it as the process's
   controlling terminal (`force=1` to steal from a prior owner
   like slinit's own **setctty**).
4. Configure **termios**(3) for canonical line input with echo,
   *ONLCR* output post-processing, *ICRNL* input CR-to-NL, 8N1
   character format. *BAUD*, when a recognised decimal rate, is
   applied via *TCSETS*; an unrecognised value is ignored, and the
   rate has no effect on a virtual terminal. A failure here is
   reported on stderr and the login prompt still appears.
5. Render */etc/issue* with the classic getty backslash escapes
   (see **ESCAPES** below). Missing file is silent.
6. Print `<hostname> login: ` and read a username. Blank entries
   loop back to re-print the prompt (matches finit's
   `goto restart`); a name longer than 256 bytes is truncated.
7. **execve**(2) `/bin/login [-p] -- USERNAME` with the current
   environment (plus *TERM* if given as the third positional
   argument).

# OPTIONS

**-p**
:   Pass **-p** to **login**(1) — preserve the caller's
    environment (useful when slinit's operator has curated the
    login-session env-file).

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# ARGUMENTS

*TTY*
:   Terminal device path. Absolute (*/dev/tty1*) or bare
    (*ttyS0*) — the */dev/* prefix is auto-prepended when
    missing.

*BAUD*
:   Serial baud rate as a decimal integer. Accepted values:
    0, 50, 75, 110, 134, 150, 200, 300, 600, 1200, 1800, 2400,
    4800, 9600, 19200, 38400, 57600, 115200, 230400, 460800,
    921600, 1500000. Any other value is ignored, and 0 leaves the
    speed as it is. Has no effect on virtual terminals.

*TERM*
:   Value exported as *TERM* in the login environment. Omitted:
    caller's *TERM* is inherited unchanged.

# ESCAPES

*/etc/issue* substitutions (per **getty**(8)):

* **\\d** — current date, `Mon Jan _2 2006` format
* **\\l** — tty name without /dev/ prefix
* **\\m** — machine (uname *machine*)
* **\\n** — hostname (uname *nodename*)
* **\\o** — NIS domain name (uname *domainname*)
* **\\r** — kernel release (uname *release*)
* **\\s** — system name (uname *sysname* = "Linux")
* **\\t** — current time, `HH:MM:SS`
* **\\u**, **\\U** — logged-in user count (always "0" here;
  slinit-getty does not walk utmp)
* **\\v** — kernel version string (uname *version*)

**\\b** (baud rate in other gettys) is removed and prints nothing.
Unknown escapes (**\\e**, **\\a**, …) are passed through
verbatim so operator-authored ANSI sequences survive.

# LOGIN BINARY FALLBACK

If none of */bin/login*, */sbin/login*, */usr/bin/login* exist
or are executable, or the **execve** of the one found fails (for
example *ETXTBSY* while a package upgrade replaces it, or *ENOMEM*),
slinit-getty logs why and runs **sulogin**(8) — */sbin/sulogin* →
*/bin/sulogin* → */usr/sbin/sulogin* — which asks for the root
password. With no sulogin either it exits with status 1, so its
supervisor respawns it.

finit's chain ends in */bin/sh* (`_PATH_LOGIN → _PATH_SULOGIN →
_PATH_BSHELL`), and so did slinit-getty's before this release: a
login that failed to exec gave whoever was at the terminal a root
shell without a password. There is no option to bring that back.

# EXAMPLES

Serial console on ttyS0 at 115200 baud, as the service description
*/etc/slinit.d/tty-serial*:

    type = process
    new-session = yes
    command = /sbin/slinit-getty ttyS0 115200 vt100
    restart = yes
    restart-limit-count = 0

Virtual terminal on tty1, as */etc/slinit.d/tty-vt1* (no baud rate
needed on a VT):

    type = process
    new-session = yes
    command = /sbin/slinit-getty tty1
    restart = yes
    restart-limit-count = 0

**new-session = yes** matters: slinit otherwise starts a service as a
process-group leader, which cannot create a session, so the tty cannot
become the controlling terminal of slinit-getty and of the login it
runs (no job control, no Ctrl-C to the shell's foreground job).
slinit-getty warns when it finds itself in that situation.

# EXIT STATUS

**0**
:   **execve** of the login binary or of sulogin succeeded
    (this process was replaced — exit status is that of the
    successor).

**1**
:   No *TTY* argument, the terminal could not be opened or
    duplicated, reading the username failed (for example end of file),
    or neither a login binary nor sulogin could be executed.

**2**
:   Unknown option.

# NOTES

- **slinit-getty** does NOT write a *utmp* login record; the
  invoked **login**(1) writes one itself when it authenticates
  a session. Skipping the intermediate record avoids duplicate
  entries with **who**(1) / **last**(1).

- **-h** / **-help** print the usage line. finit's **?** form is
  not supported. **-p** is the only behaviour flag.

- Login binary path resolution happens each invocation, so a
  post-boot **/bin/login** install works without restarting
  slinit-getty (the respawn supervisor cycles it after every
  login session).

# SEE ALSO

**login**(1), **getty**(8), **agetty**(8), **slinit**(8),
**slinit-service**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
