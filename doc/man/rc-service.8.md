% RC-SERVICE 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

rc-service - OpenRC-compatible service control shim for slinit

# SYNOPSIS

**rc-service** [*OPTIONS*] [**\--**] *service* *action*

**rc-service** **-e** | **--exists** *service*

**rc-service** **-l** | **--list**

**rc-service** **-r** | **--resolve** *service*

# DESCRIPTION

**rc-service** is a thin compatibility wrapper that accepts the
OpenRC-style argv shape and translates it into an equivalent
**slinitctl**(8) invocation. It exists so that automation, packages,
and operator muscle memory built around **rc-service nginx restart**
keep working unchanged on a slinit-managed system.

The translation is performed in-process; once an argv has been
mapped, **rc-service** **exec(3)**s **slinitctl** so the exit status
flows directly back to the caller. There is no daemon round-trip
beyond what **slinitctl** itself performs.

# ACTIONS

The following OpenRC verbs are recognised and translated:

**start**, **stop**, **restart**, **status**, **pause**, **continue**
:   Mapped 1:1 to the same-named **slinitctl** subcommands.

**status**
:   Prints **slinitctl status** *service*, then exits as OpenRC's
    status does: **0** started, **3** stopped, **4** stopping, **8**
    starting, **32** stopped on a failure (OpenRC's "crashed"), taken
    from **slinitctl is-failed**. slinit has no "inactive" state, so
    **16** is never returned. A service that cannot be loaded returns
    **slinitctl**'s own failure status.

**zap**
:   OpenRC's "force back to stopped regardless of current state".
    Translated to **slinitctl release** *service*, which removes the
    service's explicit activation, so it stops unless another service
    still requires it. Pins are not cleared; use **slinitctl unpin**
    for that.

**reload**
:   Translated to **slinitctl reload-signal** *service*: the daemon is
    sent the signal named by the service's **reload-signal** setting
    (see **slinit-service**(5)), as OpenRC's **reload** runs the
    script's **reload()**, which signals the daemon. Without a
    **reload-signal** setting it fails, as OpenRC does for a script
    with no **reload()**. To re-read the service description itself,
    use **slinitctl reload** *service*.

Any other action is passed through as **slinitctl** *action* *service*,
so OpenRC verbs that have a same-named **slinitctl** subcommand keep
working. Arguments after *action* are appended unchanged.

# OPTIONS

**-e**, **--exists** *service*
:   Runs **slinitctl query-name** *service* with its output
    discarded. Exit status 0 means the service exists (it resolves
    and loads), whatever its state; nonzero means it could not be
    found or loaded. Nothing is printed on standard output, as with
    OpenRC.

**-l**, **--list**
:   Translates to **slinitctl list**.

**-r**, **--resolve** *service*
:   Translates to **slinitctl query-name** *service*. OpenRC's
    **--resolve** prints an absolute init-script path; slinit has
    no equivalent of an init-script path, so **query-name** — which
    reports the canonical name slinit knows the service under —
    is the closest match.

The following, before *service*, make the action depend on something
(since 4.24.0). When a condition is not met, or one of several, nothing
is done and the exit status is 0, as with OpenRC.

**-i**, **--ifexists**
:   Only if there is such a service.

**-s**, **--ifstarted**; **-N**, **--ifnotstarted**
:   Only if it is started; only if it is not (starting and stopping
    count as not started). As in OpenRC, a service that crashed counts as
    started.

**-S**, **--ifstopped**; **-c**, **--ifcrashed**
:   Only if it is stopped and has not crashed; only if it crashed. A
    crash is a failure after the service had started; one whose start
    failed, or that a failed dependency kept from starting, is stopped.

**-I**, **--ifinactive**
:   Never does anything: slinit has no "inactive" state.

**-Z**, **--dry-run** (since 4.24.0)
:   Print the **slinitctl** command and do not run it. The conditions
    are looked at.

**-D**, **--nodeps** (since 4.24.0)
:   Accepted with a warning: slinit always follows the dependencies.

**-d**, **--debug**, **-q**, **--quiet**, **-v**, **--verbose**, **-C**, **--nocolor** (since 4.24.0)
:   Accepted, without effect.

**-h**, **--help**
:   Print a usage summary and exit.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# ENVIRONMENT

**SLINITCTL**
:   Path to the **slinitctl** binary. Defaults to **slinitctl** (which
    is then resolved against **PATH**). Absolute paths are passed
    through as-is. Distributions that install slinit under a non-default
    prefix can set this in the global profile so all OpenRC shims keep
    working.

# EXIT STATUS

The exit status of the underlying **slinitctl** invocation is returned
verbatim, except for **status** (see **ACTIONS**). Additionally:

**127**
:   **SLINITCTL** could not be located on **PATH**.

**2**
:   Usage error (bad argv shape).

**1**
:   **slinitctl** was found but could not be executed.

# EXAMPLES

```
rc-service nginx restart
rc-service postgres status
rc-service redis zap
rc-service --exists prometheus
rc-service --list
```

# SEE ALSO

**slinit**(8), **slinitctl**(8), **rc-update**(8), **rc-status**(8),
**slinit-service**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
