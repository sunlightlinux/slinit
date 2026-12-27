% SLINIT-TMPFILES 8 "2026-07-18" "slinit" "Sunlight Linux"

# NAME

slinit-tmpfiles - declarative /run and /var bootstrap

# SYNOPSIS

**slinit-tmpfiles** [**\--dirs** *DIRS*] [**\--dry-run**]

**slinit-tmpfiles** **\--cat-config** | **\--tldr** [**\--dirs** *DIRS*]

# DESCRIPTION

**slinit-tmpfiles** applies **systemd-tmpfiles.d**(5) directives — every
line type (since 4.6.0; a subset before) — to create and adjust files,
directories, symlinks, nodes, attributes and ACLs on volatile
filesystems (*/run*, */tmp*) or persistent ones (*/var*). Reads config
from */etc/tmpfiles.d/\*.conf*, */run/tmpfiles.d/\*.conf*,
*/usr/local/lib/tmpfiles.d/\*.conf* (since 4.18.0) and
*/usr/lib/tmpfiles.d/\*.conf* by default. When the same basename exists
in more than one directory, */etc* overrides */run*, which overrides
*/usr/local/lib*, which overrides */usr/lib* (as in systemd). The
surviving files from all directories are applied in alphabetical order
of their basenames. When *$CREDENTIALS\_DIRECTORY* holds a credential
named *tmpfiles.extra*, its lines are read after all of them, also with
configuration files named on the command line, as **systemd-tmpfiles**
reads it (since 4.18.0).

Where **slinit-checkpath**(8) is a *repair* tool (fix permissions
on an existing path), **slinit-tmpfiles** is a *creation* tool:
declare a path with mode + owner + type once in a *.conf*, and it
appears at every boot. The two are complementary.

# CONFIG FORMAT

Each line is one directive:

    TYPE  PATH  MODE  UID  GID  AGE  ARG

A field before *ARG* may be quoted with **"** or, when the quote is its
first character, with **'** (since 4.21.0) to contain spaces; an empty
quoted one is as **-**, with a warning to write **-** instead (since
4.21.0; before, **""** was dropped and the fields after it shifted). A
quote opened there and not closed fails the line. In *ARG*, and inside
an unquoted word (*/tmp/it's*), a **'** is an ordinary character;
**systemd-tmpfiles** refuses such a word. *PATH* must be absolute (since
4.21.0; before, a relative one was taken from the working directory).
Missing fields, or **-**, take the defaults on a path the line creates:
mode **0755** for **d** and **D**, **0644** otherwise, owner **root**
(UID 0) and group GID 0. On a path that is already there a missing or
**-** mode, owner or group is left as it is (since 4.6.0, as systemd;
before, an existing directory was re-moded to 0755 and re-owned to root
on every run), as it always was for **z** and **Z**. *UID* and *GID* may
be numbers or names; names are looked up in */etc/passwd* and
*/etc/group* directly, and an unknown name fails the line (but see
**\--graceful**). *AGE* is read
only by **\--clean** (see below), which is also the only pass a bad one
fails, unless it is in single quotes: that fails the line at once.

A *MODE* of **~***MODE* is masked by the existing inode's bits (a class
of read, write or execute bits it has nowhere is dropped, and the
setuid, setgid and sticky bits are kept only on a directory);
**:***MODE*, **:***USER* and **:***GROUP* apply only to an inode this run
creates (since 4.6.0). A mode that gives the group less than others
(**0705**), or an ACL that gives a user or group it names less, is
applied with a warning (since 4.21.0).

The type letter may be followed by modifiers (since 4.6.0; before, a
line carrying one failed as an unsupported type): **-** reports a
failure of the line without making the exit status 1; **+** makes **f**
truncate (as **F**), **w** append, and **L** replace an existing file or
symlink (never a directory); **~** Base64-decodes the argument of **f**,
**F** and **w**; **!** (boot only) is applied, as this tool runs at
boot; **$** marks the line for **\--purge** (since 4.21.0); **=** is
accepted and has no effect; **^** makes the argument of **f**, **F** and
**w** the name of a credential, whose content is written: the file of
that name in *$CREDENTIALS\_DIRECTORY*, which slinit gives a service
that loads credentials (since 4.18.0; before, every **^** line was
skipped). A credential that was not passed, or no
*$CREDENTIALS\_DIRECTORY*, skips the line with a message; **~^**
Base64-decodes the credential; **L?** skips the link when its target
does not exist. **-** covers the create pass, not **r** and **R**.

*PATH* and the argument of **L**, **C**, **f**, **F** and **w** (after
its escapes) may carry systemd's specifiers (since 4.6.0): **%a**
(architecture), **%b** (boot ID), **%m** (machine ID), **%H**, **%l**
(host name, short), **%q** (pretty host name), **%D** (*/usr/share*),
**%v** (kernel release), **%o**, **%w**, **%W**, **%B**, **%M**, **%A**
(os-release fields), **%t** (*/run*), **%S** (*/var/lib*), **%C**
(*/var/cache*), **%L** (*/var/log*), **%T** (*/tmp*), **%V**
(*/var/tmp*), **%h** (*/root*), **%u**, **%g** (*root*), **%U**, **%G**
(*0*) and **%%**. An unknown specifier fails its line; a machine or boot
ID that does not exist yet (a first boot) skips its line with a message.

A line that removes is refused, and counted as a failure, when a
specifier in its *PATH* expands to nothing: **r**, **R**, a **D** that
empties its directory, and any line cleaned by **\--clean** or purged by
**\--purge** (since 4.21.0). */var/lib/%W* without a *VARIANT_ID* in
*os-release* is all of */var/lib*; systemd removes it. Lines that only
create are not affected.

A line that does not parse is reported and counted as a failure, and the
rest of its file still applies (since 4.6.0; before, the whole file was
skipped). **\--remove** and **\--clean** leave the path it names, where
one can be told, with what is below it (since 4.21.0); **\--purge**
removes nothing at all.

The fields before *ARG*, inside quotes and outside, and *ARG* itself for
**f**, **F**, **w**, **L** and **C** may contain C-style escapes:
**\\a**, **\\b**, **\\f**, **\\n**, **\\r**, **\\t**, **\\v**,
**\\\\**, **\\"**, **\\'**, **\\s** (space), **\\x** plus two hex
digits, **\\** plus three octal digits, and **\\u** plus four or **\\U**
plus eight hex digits for a character. An invalid escape fails the line, as
with **systemd-tmpfiles**. (Before 4.24.0 only *ARG* of **f**, **F** and
**w** had escapes, without **\\u** and **\\U**, and a backslash anywhere
else stood for itself.) A literal **\*** in a glob is written **\\\\\***.

Supported types:

**f** *path* *mode* *uid* *gid* *age* *arg*
:   Create a regular file if it does not exist, writing *arg* (if
    given) into it; if it exists, only set its mode and owner — its
    content is left alone. If something other than a file is there, it
    is left as it is and the line fails; a symlink is skipped with a
    message (since 4.24.0; before, a directory there got the file's
    mode). Missing parents are created with mode 0755, as for **d** (since 4.18.0; so are those of **F** and **L**).

**F** *path* *mode* *uid* *gid* *age* *arg*
:   Create the file, or truncate it to zero length if it exists, write
    *arg* (if given), then set its mode and owner.

**d** *path* *mode* *uid* *gid* *age*
:   Create the directory, and any missing parents, then set its mode
    and owner (also when it already exists), changing only what differs,
    as **z** does. If *path* is a symlink,
    the entry fails and the link's target is left alone.

**D** *path* *mode* *uid* *gid* *age*
:   Remove the directory and everything in it, then create it as
    **d** does. With **\--create** it is **d**; with **\--remove** only
    what is in it is removed. The removal stops at a mount point and at
    a change of device, which are left with what is in them (since
    4.18.0 also in the bare form; **\--remove** always did).

**L** *path* — — — — *arg*
:   Create *path* as a symlink pointing at *arg*, and its missing
    parents with mode 0755. An existing *path* is left untouched.

**w** *path* — — — — *arg*
:   Write *arg* to *path*, replacing its contents — typically used to
    poke a proc or sysfs knob. A missing *path* is skipped, not created,
    as with systemd (and since 4.18.0 also one below a missing
    directory).

**r** *path*, **R** *path*
:   Remove *path*; **R** removes a directory recursively, stopping at a
    mount point or a change of device below it, which stays with what
    is in it (and so do the directories above it; since 4.18.0 also in
    the bare form, as **systemd-tmpfiles** does). A missing path is not
    an error.

**z** *path* *mode* *uid* *gid*, **Z** *path* *mode* *uid* *gid*
:   Set the mode and owner of an existing path; **Z** applies them
    recursively to everything below a directory. A missing path, or one
    below a missing directory, is not an error, as with systemd (since
    4.18.0; before, *z /dev/kvm* failed the run on a machine without
    one).
    Only what differs is changed (since 4.18.0): an owner or group the
    inode already has is not set again, since chown(2) clears setuid,
    setgid and file capabilities even then; and when both owner and mode
    change, the mode is first narrowed to the bits the old and the new
    mode share, so the inode is never the new owner's with the old,
    wider bits. When the owner or group does change and the line names
    no mode, a file other than a directory loses its setuid and setgid
    bits: a deliberate difference from systemd, which sets them again,
    so that *Z /var/lib/app - svc svc* cannot make a setuid file another
    user left there setuid *svc*. A directory keeps them.
    **Z**, like **A**, **H**, **K**, **T** and **C**, goes no further down
    than a path of 2048 components or 64 KiB (since 4.24.0): a directory
    there is left with what is in it, which fails the line, and the rest
    of the tree is done.

**e** *path* *mode* *uid* *gid* (since 4.6.0)
:   Set the mode and owner of an existing directory, as **z**; a missing
    one is not an error, and what is not a directory is skipped with a
    message (since 4.24.0; before, its mode and owner were set). With an *AGE*, **\--clean** cleans it (and it
    takes a glob).

**v**, **q**, **Q** *path* *mode* *uid* *gid* (since 4.6.0)
:   Create a directory, as **d**: systemd makes a btrfs subvolume where
    it can and falls back to a directory, and this tool always does.

**C** *path* *mode* *uid* *gid* — *source* (since 4.6.0)
:   Copy *source*, by default */usr/share/factory/*path*, to *path* when
    *path* does not exist or is an empty directory (**C+** merges into
    one with content): a file, or a tree with its files, directories and
    symlinks (devices, FIFOs and sockets are left out), symlinks
    recreated and never followed, both trees walked by descriptor. Only
    what the copy creates is given an owner and mode: a directory merged
    into, and a name already taken, keep theirs. Ownership is the
    source's unless the line names one, and a copy given another owner
    loses setuid and setgid. The line's owner and *mode* (with **:** and
    **~**) are set on *path* afterwards. A missing source skips the line.

**x**, **X** *path* (since 4.6.0)
:   Exclusions: **\--remove** and **\--clean** leave *path* (a glob
    allowed) and what is below it. With an *AGE* of its own, **\--clean**
    cleans below it by that age. An **X** without one does not take the
    age of the directory line above it, as systemd's does: its contents
    are left.

**p** *path* *mode* *uid* *gid*, **c**, **b** *path* *mode* *uid* *gid* — *MAJOR*:*MINOR* (since 4.6.0)
:   Make a FIFO, a character device or a block device node when nothing
    is there, missing parents included; an existing node of the same kind
    gets the line's owner and mode, anything else is left and reported.
    **p+**, **c+**, **b+** replace an existing file or node (never a
    directory). This is what **kmod static-nodes --format=tmpfiles**
    writes (*c! /dev/fuse 0600 - - - 10:229*).

**h** *path* — — — — *ATTRS*, **H** (since 4.6.0)
:   Set file attributes, as **chattr**(1): *+LETTERS* adds (the default),
    *-LETTERS* removes, *=LETTERS* sets exactly; the letters are
    systemd's (*A S D a c d e i j s u t T C P*), e.g. journald's
    `h /var/log/journal - - - - +C` (no copy-on-write on btrfs). **H**
    goes through everything below a directory. Only regular files and
    directories are touched, never through a symlink; an attribute the
    file system cannot take skips the line with a message, as in systemd.

**a** *path* — — — — *ACL*, **A** (since 4.6.0)
:   Set the POSIX ACL, as **setfacl**(1): *ACL* is a comma-separated list
    of [*d*[*efault*]*:*]*TAG*:*QUALIFIER*:*PERMS* (*u*, *g*, *m*, *o*; a
    user or group name or number; *rwxX-*). **a** replaces the ACL, the
    owner, group and other entries missing from it taken from the file's
    mode; **a+** modifies the ACL there; a mask is computed when named
    entries need one; *X* executes on a directory, or when the file or
    the new ACL lets something execute. Default ACLs apply to
    directories; **A** goes through everything below a directory. Written
    through a descriptor, never through a symlink; a file system without
    ACLs skips the line. The results match **setfacl** for the same
    entries.

**t** *path* — — — — *NAME=VALUE*..., **T** (since 4.6.0)
:   Set extended attributes (*user.foo=bar*, *security.SMACK64=...*),
    through a descriptor, never through a symlink; **T** goes through
    everything below a directory. A file system that refuses the
    namespace skips the line. A value cannot contain a space.

**k** *path* — — — — *CAPS*, **K** (since 4.6.0)
:   Set file capabilities, as **setcap**(8): *CAPS* in the
    **cap_text_formats**(7) form (*cap_net_raw+ep*,
    *cap_chown,cap_kill=p*, *all=*), and tmpfiles.d's *rootuid=N* for a
    user namespace's root. **k** starts from no capabilities, **k+** from
    the file's own; **K** goes through every regular file below a
    directory. Only regular files, never through a symlink, never a
    hard-linked file while *fs.protected\_hardlinks* is off. A file has
    one effective bit, so the effective set must be all of the permitted
    and inheritable sets or none; an empty result removes the
    capabilities. Written as the kernel's *security.capability* xattr
    (checked byte for byte against libcap's).

A *PATH* holding *\**, *?* or *[* is a glob for the types systemd
expands (since 4.6.0): **w**, **e**, **t**, **T**, **a**, **A**, **k**,
**K**, **h**, **H**, **x**, **X**, **z** and **Z** act on every existing
path it matches, and on none when nothing matches. The syntax is glob(3)'s
with braces (*/sys/devices/system/cpu/cpu{0,1}\*/online*; as in systemd,
braces alone do not make a glob): a wildcard or
bracket never matches a name's leading dot unless the pattern spells it,
and *.* and *..* are never matched (systemd's safe\_glob). A line whose
braces expand to more than 4096 patterns matches nothing. For **r** and
**R** the path stays literal, deliberately: systemd's *R! /dir/.\**
once removed the whole system (systemd#5644), and a glob there is
reported and not expanded.

While *fs.protected\_hardlinks* is 0, a file with more than one hard link is
not changed by any line. In a directory that another user owns, or that is
group- or other-writable, the name in the line must also be the file's one
name at that moment (since 4.25.0). A file that is written to without a pause
cannot be told: it is looked at again for up to 2 seconds, 5 seconds in any
one minute for all files, and then its line fails with *the file kept
changing while it was opened*. The line also fails in such a directory that
**slinit-tmpfiles** cannot read, as root on NFS with *root\_squash*
(*reading its directory: permission denied*). With *fs.protected\_hardlinks* at 1, as most
distributions set it, none of this applies.

# OPTIONS

**\--dirs** *DIRS*
:   Comma-separated list of directories to scan instead of the
    defaults, lowest precedence first: for the same basename, a later
    directory in *DIRS* overrides an earlier one. The default is
    equivalent to
    **\--dirs=/usr/lib/tmpfiles.d,/usr/local/lib/tmpfiles.d,/run/tmpfiles.d,/etc/tmpfiles.d**.

**-n**, **\--dry-run** (**-n** since 4.22.0)
:   Print each entry as **would** *TYPE* *PATH* without executing
    anything. With **\--remove** and **\--clean** (since 4.6.0) and
    **\--purge** the **D**, **R**, cleaned and purged lines walk their
    directories as the real run would and print **would remove** *PATH*
    (or **would remove directory** *PATH*) for each entry that would go;
    nothing is removed, locked or re-timed. As systemd's dry run, it is
    an upper bound: a directory the real run keeps because something
    stays in it, and what another process has locked, are listed too.

**\--create** [**\--boot**] [*CONFIG*...] (since 4.6.0)
:   **systemd-tmpfiles**' own form, for package scripts. In it, as
    there, a line marked **!** applies only with **\--boot**, and nothing
    is removed: **r** and **R** are skipped and **D** does not wipe (that
    is **\--remove**). The bare **slinit-tmpfiles** applies
    every line, as it always has. Options go before the files. *CONFIG*
    names files to apply instead of all of them: a path, or a basename
    looked up in the directories (either form), or **-** for standard
    input (rpm's `%tmpfiles_create_package` pipes a snippet this way).

**\--prefix**=*PATH*, **\--exclude-prefix**=*PATH* (since 4.6.0)
:   Only the lines whose path is under a **\--prefix**, and none under an
    **\--exclude-prefix**; each may be repeated.

**-E** (since 4.22.0)
:   Skip the lines for paths under */dev*, */proc*, */run* and */sys*: the
    same as an **\--exclude-prefix** for each.

**\--graceful** (since 4.22.0)
:   For a run before all users and groups exist, or after they are gone: a
    *UID* or *GID* name that is not known counts as **-**, instead of
    failing the line, and an ACL that names one skips its line. The path
    is made, owned by root where it is new; what is there keeps its
    owner. Such a line's mode loses the setuid, setgid and sticky bits,
    with a message. As with **systemd-tmpfiles**, run again without it
    once the accounts are there. With it, **\--purge** also works for a
    package whose account was already deleted.

**\--inline** *LINE*... (since 4.22.0)
:   The arguments are configuration lines, one each, read instead of the
    files: `slinit-tmpfiles --create --inline 'd /run/foo 0755 foo foo'`.
    They are applied as a file named on the command line would be;
    without **\--create** or another command, like the bare form.

**\--replace**=*PATH* *CONFIG*... (since 4.22.0)
:   Read all the configuration, with *CONFIG*, or the lines of
    **\--inline**, in the place of the file *PATH*, which need not
    exist: for a package script that runs before the package's file is
    installed (`--create --replace=/usr/lib/tmpfiles.d/foo.conf -`). When
    a file of that name in a directory of higher precedence overrides
    *PATH*, that one counts and *CONFIG* does not. *PATH* is absolute and
    ends in *.conf*. Not with **\--purge** (exit 2): that would purge
    what every installed package creates; systemd allows it.

**\--remove** [**\--create**] [**\--boot**] [*CONFIG*...] (since 4.6.0)
:   systemd-tmpfiles' removal pass: the **r** and **R** paths are removed
    and what is in each **D** directory goes; the directory itself is
    neither created nor re-moded, and a symlink at its path is refused
    (systemd would empty the link's target); an **R** path that is a
    symlink or a file is removed itself.
    As systemd's cleanup does, the removal below a **D** or **R**
    directory leaves: a path another line names (literally or by a glob,
    **x** and **X** included) with what is below it; a mount point; a
    file with the sticky bit; a socket a process has bound; a device
    node; what another process holds a BSD lock on; anything more than
    256 levels down; and, when the directory is itself a mount's root,
    a root-owned **lost+found**, **.journal**, **aquota.user** and
    **aquota.group**. **R** then removes the directory unless something
    stayed in it. A **D** whose path an earlier line already creates is
    not emptied, and **-** does not excuse a failure here. Every other
    line does nothing. With **\--create** too, every line's
    removal runs before any line's creation, as in systemd. **!** lines
    need **\--boot**, as with **\--create**.

**\--clean** [**\--create**] [**\--remove**] [**\--boot**] [*CONFIG*...] (since 4.6.0)
:   systemd-tmpfiles' age-based cleanup. For each **d**, **D**, **v**,
    **q**, **Q**, **C**, **e**, **x** or **X** line with an *AGE*, what
    is below its directory and older than *AGE* goes; the directory
    itself stays. *AGE* is a systemd time span (**10d**, **1h 30min**,
    **infinity**), optionally after **~** (what is directly in the
    directory stays, only deeper levels are cleaned) and an *age-by*
    list and a colon: letters of **abcm** for files and **ABCM** for
    directories, the access, birth, change and modification times an
    entry must all be older by (by default all four for a file and all
    but the change time for a directory, which emptying it changes). A
    directory goes only once it is empty and itself old by the times
    from before it was emptied; its times are put back after cleaning
    inside it. What **\--remove** leaves stays here too however old it
    is (other lines' paths, mount points, sticky files, live sockets,
    devices, locked files). A symlink at a line's path, literal or
    matched by a glob, is never followed, as in systemd: it is named on
    standard error and what it points to is not cleaned (since 4.21.0;
    before, a link root owned was followed). Where a directory was moved
    and a link left, name the real path. A **C** line whose source does
    not exist cleans nothing (since 4.21.0). Of several lines creating
    one path only the first is cleaned by, as systemd ignores the
    others: a second **d** with a shorter *AGE* cleans nothing. Runs
    after **\--remove** and before **\--create**. Not taken: **r** and
    **R** with an *AGE* (systemd 258), whose paths are left. **-** does
    not excuse a failure here.

**\--purge** [**\--boot**] *CONFIG*... (since 4.21.0)
:   Remove what the lines marked **$** create: the path of each **f**,
    **F**, **d**, **D**, **v**, **q**, **Q**, **p**, **L**, **c**, **b**,
    **C**, **w** or **e** line with a **$**, a directory with what is in
    it. A **$** on any other type is ignored. At least one *CONFIG* must
    be named: with none the default directories would purge every
    installed package's files, so it is refused (exit 2). **!** lines
    need **\--boot**.

    Below a purged directory the same stays as with **\--remove**: a
    path another line of the given files names, literally or by a glob
    (**x** and **X** included), with what is below it, unless that line
    has a **$** of its own; a mount point; a file with the sticky bit; a
    socket a process has bound; a device node; what another process
    holds a BSD lock on; anything more than 256 levels down. A directory
    in which something stayed stays too, and that is no error. The path
    of a **$** line itself goes whatever it is, a device node or a
    sticky file included.

    Not purged: a line that conflicts with an earlier one for the same
    path, as systemd ignores it; a **C** line whose source does not
    exist. Refused, and counted as a failure: a path in which a specifier
    expands to nothing (see CONFIG FORMAT), one with a *..* component,
    and */*. **-** does not
    excuse a failure here.

    When a line of a named file does not parse or is skipped for a
    machine or boot ID that does not exist yet, or a file cannot be read,
    nothing is purged, no other pass runs and the exit status is 1: that
    line may name what is to stay. systemd purges without it.

    Runs first, before **\--remove**, **\--clean** and **\--create**:
    with **\--create** what was purged is made anew. **\--dry-run**
    prints each path that would go.

**\--cat-config**, **\--tldr** (since 4.22.0)
:   Print the configuration files a run without arguments reads, in the
    order it reads them, and exit: each under a comment with its path,
    so it shows which of the directories' files of one name counts. An
    empty file or a link to */dev/null*, which only hides the file of its
    name in a directory of lower precedence, is named as a mask.
    **\--tldr** leaves out comments and empty lines. With **\--dirs**,
    of those directories. The credential *tmpfiles.extra* is not
    shown.

**-h**, **\--help**
:   Print a usage summary and exit.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# EXIT STATUS

**0**
:   All directives applied successfully.

**1**
:   At least one directive failed or did not parse, or a file could not
    be read. Each error is written to stderr;
    other directives and files are still attempted.

**2**
:   Unrecognised option.

# EXAMPLES

Bootstrap a service's runtime directory at boot:

    # /usr/lib/tmpfiles.d/myapp.conf
    d /run/myapp        0755 myapp myapp -
    f /run/myapp/state  0644 myapp myapp -
    L /var/log/myapp    -    -     -     - /var/log/myapp.d/current

Poke a sysctl-style knob without shelling out:

    w /proc/sys/net/core/rmem_max - - - - 8388608

Apply everything under an alternate tree (staging):

    slinit-tmpfiles --dirs=/staging/tmpfiles.d

# SEE ALSO

**slinit**(8), **slinit-sysusers**(8), **slinit-checkpath**(8),
**tmpfiles.d**(5), **systemd-tmpfiles**(8) — the systemd
counterpart this is modelled after.

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
