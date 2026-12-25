% SLINIT-SYSUSERS 8 "2026-07-18" "slinit" "Sunlight Linux"

# NAME

slinit-sysusers - declarative user and group creation at boot

# SYNOPSIS

**slinit-sysusers** [**\--dirs** *DIRS*] [**\--dry-run**]

**slinit-sysusers** **\--cat-config** | **\--tldr** [**\--dirs** *DIRS*]

# DESCRIPTION

**slinit-sysusers** applies **systemd-sysusers.d**(5) directives at
boot to create system users, groups, and group memberships. Reads
config from */etc/sysusers.d/\*.conf*, */run/sysusers.d/\*.conf*,
*/usr/local/lib/sysusers.d/\*.conf* (since 4.18.0) and
*/usr/lib/sysusers.d/\*.conf* by default. When the same basename
exists in more than one directory, */etc* overrides */run*, which
overrides */usr/local/lib*, which overrides */usr/lib* (as in
systemd). The surviving files from all
directories are read in alphabetical order of their basenames. When
*$CREDENTIALS\_DIRECTORY* holds a credential named *sysusers.extra*,
its lines are read after all of them, as **systemd-sysusers** reads it
(since 4.18.0).

As with **systemd-sysusers**, every file is read before anything is
created; then all groups are created, then all users, then all
memberships. A line may therefore name a group or user declared
later in the same file or in a later file. When the same user (or
the same group) is declared more than once, the first declaration
wins; a later one that differs is ignored with a warning naming
both lines.

The tool shells out to **useradd**(8), **groupadd**(8) and
**gpasswd**(1) for the actual account manipulation, so it inherits
whatever password-database backend those tools use. It is idempotent
by name: a user or group that already exists is left alone, whatever
its UID or GID — a mismatch is not detected or reported.

Typical use is boot-time bootstrap: a package's *.conf* declares the
service account it needs, and the account is present the next time
that service starts. Removes the manual "chown -R after install"
step.

# CONFIG FORMAT

Each line in a *.conf* file is one directive:

    TYPE   NAME    ID   GECOS           HOME         SHELL

Directives:

**u** *name* *uid*[:*gid*] *"gecos"* *home* *shell*
:   Create a system user (**useradd --system**). *uid* is a number, or
    **-** to let **useradd** pick one (passed to **useradd --uid**). As
    with **systemd-sysusers**, a number another account already has is
    a suggestion not taken: the tool says so and lets **useradd** pick
    (since 4.18.0; before, the user was not created).
    With the *uid*:*gid* form, *gid* (a number or a group name) becomes
    the user's primary group (**useradd --gid**); that group must
    already exist or be declared by a **g** line (or be the group of
    another **u** line) anywhere in the configuration. Without *gid*,
    a group named *name* — existing or declared by a **g** line —
    becomes the primary group, as with **systemd-sysusers**;
    otherwise it is created first, with **groupadd** (since 4.24.0;
    before, **useradd** was to create it, and with *USERGROUPS_ENAB no*
    in */etc/login.defs*, or without that file, put the user in its
    default group, the same one for all). An account that exists already
    keeps its group. The home directory is only
    recorded, never created (**useradd --no-create-home**); without
    *home* it is */*, as with **systemd-sysusers** (before 4.18.0
    **useradd** recorded */home/*name*), and a given *home* is
    simplified (repeated slashes, *.* components and a trailing slash
    removed). Without *shell* the shell is */sbin/nologin*. A *uid* that
    is a path takes the UID of that file when it is a free system UID
    (not 0, not anyone's yet, in one of the **r** ranges or, without
    any, between *SYS_UID_MIN* and *SYS_UID_MAX* of */etc/login.defs*, 101
    and 999 by default; before 4.24.0 only *SYS_UID_MAX* counted), and is
    allocated otherwise or when the
    file is missing (since 4.6.0). Nor is it taken when a group of
    another name has that number as its GID, so the user's own group
    can have it (since 4.18.0, as **systemd-sysusers**). The user's own
    group, if still to be made, takes the file's GID under the same
    conditions (since 4.24.0; before, it had the number of the UID). A user with
    neither a *gid* nor a group of its name gets one with the number of
    its UID, when no other group has that, and one without a *uid* gets
    the number of the group of its name, when no other user has that
    (since 4.21.0; **useradd** used to choose both). A given *uid* that
    is the GID of another group is not used for a user whose own group is
    still to be made (since 4.24.0, as **systemd-sysusers**): both get
    another number. *uid*:*gid* takes it.

**u!** *name* ... (since 4.6.0)
:   As **u**, for a fully locked account: the account also expires at
    once (**usermod --expiredate 1**, as **systemd-sysusers** sets day
    1), so logins without a password, by SSH key for one, are refused
    too. Until that is done the account has the shell */sbin/nologin*
    and the comment *account not yet locked (slinit-sysusers)*; a run
    that finds it with both, after a failure or a power cut, finishes it
    (since 4.24.0; before, it stayed unlocked). Any other account that
    exists is not touched, so one unlocked on purpose stays so. Before
    4.21.0 the expiry was given to **useradd**, which writes none for a system account; before 4.6.0 the line was an
    unknown type and the user was not created as declared.

**g** *name* *gid*
:   Create a system group. *gid* may be a specific number, **-**, or a
    path whose GID is taken (since 4.6.0). A number another group
    already has is not used, as for **u** (since 4.18.0).

**m** *user* *group*
:   Add *user* to supplementary group *group* (**gpasswd -a**), unless the
    group file lists it already (since 4.24.0; before, **gpasswd** ran each
    time, and failed where */etc* is read-only).
    If no **u** line declares *user*, it is created as with
    **u** *user* **-**; if no **g** or **u** line declares *group*,
    it is created as with **g** *group* **-** (as with
    **systemd-sysusers**).

**r** **-** *lo*-*hi*
:   Add the range (or a single ID *lo*) to the pool automatic IDs are
    taken from (since 4.21.0; before, accepted and ignored). With no
    **r** line **useradd** and **groupadd** choose, from
    *SYS_UID_MIN*..*SYS_UID_MAX* of login.defs. With one, a **u** or **g**
    line whose ID is **-** gets the highest free ID of the pool, free as a
    UID and a GID for a user whose group is created with it, and not one
    that another line names for an account still to be created. When no
    ID is left, the account is not created and the exit status is 1. The
    name field must be **-** and any column after the range **-** too; a
    bad range, or one that ends in 65535 or 4294967295, fails the line.

Any other type is an error for that line.

The name, ID, GECOS, home and shell may hold the specifiers **%%**, **%a**,
**%A**, **%b**, **%B**, **%H**, **%l**, **%m**, **%M**, **%o**, **%T**,
**%v**, **%V**, **%w** and **%W** (since 4.21.0); another **%** fails the
line. A word after the shell column fails it too (since 4.21.0): a GECOS
with spaces must be quoted, and a comment must be on a line of its own.

Fields are checked as **systemd-sysusers** checks them, and a line
that fails is reported and ignored (since 4.18.0; before, it was passed
to **useradd** as written, so a name such as *-D* became an option):
a user or group name starts with a letter or *_*, goes on with
letters, digits, *_* and *-*, and is at most 31 characters; a GECOS
has no *:* and no control character; a home or shell is an absolute
path without a *..* component, *:* or control character (a shell not
ending in */..*).

Comments start with **#**. Fields containing whitespace go in
single or double quotes, and a backslash takes the next character
literally, as with **systemd-sysusers** (single quotes since 4.18.0).
Missing fields at end-of-line are treated as **-**
(default).

*/etc/shadow* and */etc/gshadow* are made when they are missing and an
account or a group is to be created: empty and with mode 0000, as
**systemd-sysusers** makes them, and not readable by a group *shadow*
as on Debian, which is for the administrator to set (since 4.24.0; before, on a first boot
with an empty */etc*, no **u!** account could be locked).

# OPTIONS

**\--dirs** *DIRS*
:   Comma-separated list of directories to scan instead of the
    defaults, lowest precedence first: for the same basename, a later
    directory in *DIRS* overrides an earlier one. The default is
    equivalent to
    **\--dirs=/usr/lib/sysusers.d,/usr/local/lib/sysusers.d,/run/sysusers.d,/etc/sysusers.d**.
    Useful for testing (**\--dirs=./test/fixtures**) or
    for staged rollout (**\--dirs=/etc/sysusers.d.new**).

**-n**, **\--dry-run** (**-n** since 4.22.0)
:   Print each entry as **would u foo**, **would g bar**, etc., in
    the order they would be applied (including users and groups
    implied by **m** lines), without executing anything, and without checking whether the
    account already exists.

**\--inline** *LINE*..., *CONFIG*... (since 4.6.0)
:   **systemd-sysusers**' own forms, for package scripts: configuration
    files to read instead of all of them — a path, a basename looked up
    in the directories, or **-** for standard input — or with
    **\--inline** the configuration lines themselves. **\--replace**=*PATH*
    reads every configuration file, the one named *PATH* replaced by the
    configuration given (systemd's package macros pipe a package's
    snippet this way: `--replace=/usr/lib/sysusers.d/foo.conf -`).

**\--cat-config**, **\--tldr** (since 4.22.0)
:   Print the configuration files a run without arguments reads, in the
    order it reads them, and exit: each under a comment with its path,
    so it shows which of the directories' files of one name counts. An
    empty file or a link to */dev/null*, which only hides the file of its
    name in a directory of lower precedence, is named as a mask.
    **\--tldr** leaves out comments and empty lines. With **\--dirs**,
    of those directories. The credential *sysusers.extra* is not
    shown.

**\--root** *DIR* (since 4.23.0)
:   Create the accounts in the system under *DIR*, as **systemd-sysusers
    --root** does, for an installer or an image build: the directories
    are those under *DIR*, the account files and *etc/login.defs* are
    *DIR*'s own, and **useradd**, **groupadd**, **usermod** and
    **gpasswd** are run with their **--root** option. Names are not asked
    of the host's NSS, and an ID given as a path (**u foo /srv/x**) names
    that path inside *DIR*, links in it never leading out. Not with
    **\--dirs**, which keeps its directories as written.

**-h**, **\--help**
:   Print a usage summary and exit.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# EXIT STATUS

**0**
:   All directives applied successfully (or already existed).

**1**
:   At least one directive failed to apply, or a file could not be
    parsed (that whole file is then skipped). Each error is written to
    stderr; other directives and files are still attempted.

**2**
:   Unrecognised option.

# EXAMPLES

Bootstrap a service account from a package:

    # /usr/lib/sysusers.d/myapp.conf
    u myapp - "My App service" /var/lib/myapp /usr/sbin/nologin
    g myapp -

Apply everything under an alternate directory tree:

    slinit-sysusers --dirs=/staging/sysusers.d

Dry-run before rolling out:

    slinit-sysusers --dry-run

# SEE ALSO

**slinit**(8), **slinit-tmpfiles**(8), **sysusers.d**(5),
**useradd**(8), **groupadd**(8), **systemd-sysusers**(8) — the
systemd counterpart this is modelled after.

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
