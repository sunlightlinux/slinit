% RC-UPDATE 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

rc-update - OpenRC-compatible runlevel membership tool for slinit

# SYNOPSIS

**rc-update** **add** *service* [*runlevel*...]

**rc-update** **del** | **delete** *service* [*runlevel*...]

**rc-update** **show** [*runlevel*]

**rc-update** **update**

# DESCRIPTION

**rc-update** lets administrators add and remove services from a
runlevel using the OpenRC argv shape. Internally it is a thin shim
over **slinitctl**(8) — runlevels are not a native slinit concept, so
they are modelled as ordinary services named *runlevel-NAME* whose
**waits-for** dependencies enumerate the runlevel members.

**rc-update add nginx default** therefore becomes
**slinitctl --from runlevel-default enable nginx**, which writes a
**waits-for.d/** symlink under the runlevel service's description
directory and, like any **enable**, starts the service. The change persists across reboots because slinit reads
the symlink on every load — there is no separate cache to rebuild.

# ACTIONS

**add** *service* [*runlevel*...]
:   Add *service* to *runlevel*, or to each of several (since 4.24.0).
    If *runlevel* is omitted, defaults to **default**. Translates to:
    **slinitctl --from** *runlevel-NAME* **enable** *service*.
    With several runlevels nothing is changed if one of them, or the
    service, does not exist.

**del**, **delete** *service* [*runlevel*...]
:   Remove *service* from *runlevel*, or from each of several. Defaults to **default** when
    omitted. Translates to:
    **slinitctl --from** *runlevel-NAME* **disable** *service*.
    With several runlevels nothing is changed if one of them does not
    exist.

**show** [*runlevel*]
:   Translates to **slinitctl graph** *runlevel-NAME* (*runlevel*
    defaults to **default**). **slinitctl graph** ignores its argument,
    so the output is the full dependency graph in Graphviz DOT; the
    runlevel's members are the targets of the edges leaving
    *runlevel-NAME*.

**update**, **-u**
:   No-op. Reports success and exits 0. OpenRC uses this verb to
    rebuild a boot-time dependency cache; slinit has no such cache
    (deps are resolved live from the service descriptions), so there
    is nothing to do.

Any other verb is a usage error (since 4.24.0; before, it was passed
through to **slinitctl**, so **rc-update stop** *service* stopped it).

# RUNLEVELS

The following OpenRC runlevel names are advertised by the family of
shims:

- **sysinit**
- **boot**
- **default**
- **nonetwork**
- **shutdown**

Each is just a service named *runlevel-NAME* in the slinit
service-description tree. Custom runlevels work the same way: define
your own **runlevel-myrunlevel** description and use it as the second
argument.

# OPTIONS

**-h**, **\-\-help**
:   Print a usage summary and exit.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# ENVIRONMENT

**SLINITCTL**
:   Path to the **slinitctl** binary. Defaults to **slinitctl** (resolved
    against **PATH**).

# EXIT STATUS

The exit status of the underlying **slinitctl** invocation is returned
verbatim. Additionally:

**0**
:   Returned for **rc-update update** with no further action taken.

**127**
:   **SLINITCTL** could not be located on **PATH**.

**0**
:   Also returned for **--help**, and when run with no arguments (the
    usage text is printed).

**2**
:   Usage error (bad argv shape, unknown verb, invalid service or runlevel name).

**1**
:   **slinitctl** was found but could not be executed.

# EXAMPLES

```
rc-update add nginx default
rc-update add cron boot
rc-update del legacyd default
rc-update show default
rc-update update             # no-op, returns 0
```

Define a custom runlevel by writing a service file
*/etc/slinit.d/runlevel-mymode* (type=internal) and use it like any
OpenRC runlevel:

```
rc-update add nginx mymode
```

# SEE ALSO

**slinit**(8), **slinitctl**(8), **rc-service**(8), **rc-status**(8),
**slinit-service**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
