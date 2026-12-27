% SLINIT-CHECKPATH 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-checkpath - create or verify filesystem paths with type, mode,
and ownership

# SYNOPSIS

**slinit-checkpath** [**-d** | **-D** | **-f** | **-F** | **-p**]
[**-m** *MODE*] [**-o** *USER*[**:***GROUP*]] [**-W**] *PATH*...

# DESCRIPTION

**slinit-checkpath** ensures that one or more filesystem paths exist
with the requested type, mode, and ownership. It is the slinit
equivalent of OpenRC's **checkpath**(8) helper, intended for use from
service **pre-start** commands and from scripts that want a single
idempotent step to "make sure */run/foo* exists, is owned by *bar*,
and is mode 0755".

The flags are modelled directly after OpenRC's **checkpath**, so most
existing init-script idioms transfer unchanged.

# OPTIONS


**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

## Path type (mutually exclusive)

At most one of the following may be set. Omitting all of them is legal
when the path already exists (its mode and owner are then adjusted) or
only **-W** is requested; a missing path with no type is an error.

A path that already exists must be of the requested type. Symbolic links
are refused rather than followed. The final component is resolved once,
and the type check and every change to it — mode, owner, truncation,
emptying a directory — act on that one inode, so a user who owns the
parent directory cannot swap the entry for a symlink between the check
and the change. This needs */proc* mounted (since 3.7.0).

While *fs.protected\_hardlinks* is 0, a file with more than one hard link is
not changed, and in a directory that another user owns, or that is group- or
other-writable, *PATH* must be the file's one name at that moment (since
4.25.0). A file that is written to without a pause cannot be told, and is
refused after 2 seconds. So is a file in such a directory that
**slinit-checkpath** cannot read, as root on NFS with *root\_squash*. None of
this applies with *fs.protected\_hardlinks* at 1.

**-d**, **--directory**
:   Ensure *PATH* is a directory; create it if necessary. Parent
    directories are not created and must already exist. A new directory
    gets mode 0755 unless **-m** is given.

**-D**, **--directory-truncate**
:   As **-d**, but also truncates the directory by removing every entry
    inside it. Useful for rebuilding stale runtime state at boot. A file
    system mounted below the directory is left with what is in it, as
    **systemd-tmpfiles** leaves it (since 4.18.0; before, it was
    emptied), and the directories above it stay, reported as not empty.

**-f**, **--file**
:   Ensure *PATH* is a regular file; create it if missing, with mode
    0644 unless **-m** is given.

**-F**, **--file-truncate**
:   As **-f**, but truncates the file to zero length on every run.

**-p**, **--pipe**
:   Ensure *PATH* is a named pipe (FIFO); create it via **mkfifo**(3)
    if missing, with mode 0644 unless **-m** is given.

New paths are created subject to the process umask.

## Attributes

**-m**, **--mode** *MODE*
:   Desired permission mode for *PATH*. Accepts the usual octal
    spelling (**0755**, **0644**, etc.). When set, the path is
    **chmod**(2)-ed to the mode after type creation.

**-o**, **--owner** *USER*[**:***GROUP*]
:   Desired ownership. *USER* and *GROUP* may each be a name or a
    numeric ID. The colon-separated form sets both; a bare *USER*
    leaves the group untouched, and **:***GROUP* alone leaves the user
    untouched.

**-W**, **--writable**
:   If *PATH* is already writable by the caller, succeed at once without
    checking or changing type, mode or owner. If it does not exist and a
    type is given, it is created as usual; if it exists but is not
    writable, or does not exist and no type is given, that is a
    failure.

**-q**, **--quiet**, **-v**, **--verbose**, **-C**, **--nocolor**, **-s**, **--symlinks** (since 4.22.0)
:   Accepted for init scripts written for OpenRC, and without effect.

Options may follow a *PATH*, and one-letter options may be joined
(**-dm0755**), as with OpenRC's **checkpath** (since 4.22.0). After
**--** everything is a *PATH*.

# EXIT STATUS

**0**
:   Every *PATH* satisfied the requested constraints (creating,
    truncating, or adjusting them as needed).

**1**
:   At least one *PATH* could not be made to satisfy the constraints.
    Every failure is reported on stderr and the remaining paths are
    still processed. Also returned for a usage error detected after
    option parsing: no *PATH*, more than one type flag, or an invalid
    **-m** or **-o** value.

**2**
:   Unknown option.

# EXAMPLES

Typical use from a slinit service description's **pre-start-command**.
A service with **run-as** runs the hook as that user (since 4.0.3), so
one that must create and chown a directory under */run* takes the
**+** prefix, which runs it as root:

```
pre-start-command = +/usr/bin/slinit-checkpath \
                        -d -m 0755 -o redis:redis /run/redis
```

Ensure a runtime FIFO exists with restrictive perms:

```
slinit-checkpath -p -m 0600 -o root:root /run/myapp.fifo
```

Truncate a stale directory at boot:

```
slinit-checkpath -D /run/lock
```

# SEE ALSO

**slinit**(8), **slinitctl**(8), **slinit-service**(5),
**chmod**(1), **chown**(1), **mkfifo**(1)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
