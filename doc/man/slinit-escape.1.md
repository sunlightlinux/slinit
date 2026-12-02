% SLINIT-ESCAPE 1 "2026-11-30" "slinit" "Sunlight Linux"

# NAME

slinit-escape - escape strings for unit and instance names
(systemd-escape compatible)

# SYNOPSIS

**slinit-escape** [*OPTIONS*] *STRING*...

**slinit-escape** [*OPTIONS*] **\--stdin**

# DESCRIPTION

**slinit-escape** turns a string into one that can be part of a unit
name, or back (since 4.10.0): systemd's **systemd-escape**(1), with the
same options, output and refusals, so a script that builds an instance
name, *fsck@$(systemd-escape -p /dev/sda1).service* say, gets the same
name. dracut and **e2scrub** call it. The package installs it as
**systemd-escape** too.

```
$ slinit-escape -p /dev/sda1
dev-sda1
$ slinit-escape --template=fsck@.service -p /dev/disk/by-label/data
fsck@dev-disk-by\x2dlabel-data.service
$ slinit-escape -u -p 'home-me-My\x20Documents'
/home/me/My Documents
```

Escaping turns */* into *-*, and a leading *.*, a *-*, a *\\* and every
byte that is not a letter, a digit, *:*, *\_* or *.* into *\\xNN*. With
**\--path** the string is a path: simplified first (repeated slashes and
*.* components go, and a *..* at its start), its leading and trailing
slashes dropped, and the root escaped as *-*; a path with *..* left in
it is refused, and one that is relative or not a valid path is escaped
with a warning that the escaping cannot be reversed.

Several strings give their results on one line, separated by spaces;
with **\--stdin**, each line read gives one line. A string that cannot be
escaped, unescaped or mangled ends the command with status 1, the
results before it written.

# OPTIONS

**\--suffix=***TYPE*
:   Append *.TYPE* (*service*, *mount*, *device*, *socket*, *timer*,
    *path*, *slice*, *scope*, *swap*, *target*, *automount*) to each
    result.

**\--template=***NAME***@.***TYPE*
:   Put each result into the template as its instance. With **-u**,
    unescape the instance of names of that template, refusing others.

**-u**, **\--unescape**
:   Undo the escaping: *-* becomes */*, *\\xNN* the byte. An escape that
    is not *\\x* and two hex digits, or one of a NUL, is refused.

**\--instance**
:   With **-u**, unescape only the instance of each unit name.

**-m**, **\--mangle**
:   Turn a string into a valid unit name as **systemctl** does with
    what it is given: a valid name as it is; an absolute path under
    */dev* or */sys* as its *.device* unit, any other as its *.mount*;
    anything else with the characters a name cannot hold escaped and
    *.service* added when it has no unit suffix. A name grown past 255
    characters is shortened and suffixed with a hash, as systemd does.

**-p**, **\--path**
:   Treat the strings as paths, when escaping and unescaping.

**\--stdin**
:   Read the strings from standard input, one per line, instead of the
    arguments.

**-h**, **\--help**, **\--version**
:   Print the usage or the version.

# COMPATIBILITY

The results are systemd's: the tests compare slinit-escape with
**systemd-escape** over every option and a few hundred inputs. One
difference with systemd before 263: an escaped NUL (*\\x00*) is refused
when unescaping, as systemd 263 refuses it, where earlier versions put it
into the result.

# EXIT STATUS

0 on success, 1 when a string is refused or the options are wrong.

# SEE ALSO

**systemd-escape**(1), **slinit-service**(5), **slinit**(8)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
