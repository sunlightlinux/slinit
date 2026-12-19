% SLINIT-NOTIFY 1 "2026-11-28" "slinit" "Sunlight Linux"

# NAME

slinit-notify - send an sd_notify message to the service manager
(systemd-notify compatible)

# SYNOPSIS

**slinit-notify** [*OPTIONS*] [*VARIABLE*=*VALUE*...]

# DESCRIPTION

A service with **ready-notification = sd-notify** (see
**slinit-service**(5)), which is what a systemd unit with
**Type=notify** becomes, is started when it sends **READY=1** to the
socket named in **$NOTIFY_SOCKET**, and a **watchdog-timeout** is fed by
**WATCHDOG=1**. A daemon linked against libsystemd sends them through
**sd_notify**(3); a shell script runs **slinit-notify**, as it would run
**systemd-notify**(1), which a system without systemd does not have.
It takes the same options for the messages slinit acts on (since 4.1.0).

```
#!/bin/sh
prepare_cache
slinit-notify --ready --status="serving"
while serve_one; do slinit-notify WATCHDOG=1; done
```

# OPTIONS

**--ready**
:   The service is ready (**READY=1**): slinit marks it started.

**--status=***TEXT*
:   A status line (**STATUS=**), which slinit logs.

**--reloading**, **--stopping**
:   **RELOADING=1**, with **MONOTONIC_USEC=** the current
    *CLOCK_MONOTONIC* time as **systemd-notify** sends it, and
    **STOPPING=1**. With **reload-notify** (*Type=notify-reload*), a
    **RELOADING=1** stamped no earlier than the reload signal, then
    **\--ready**, ends the reload **slinitctl reload-signal** waits for
    (since 4.6.0). **STOPPING=1** has **runtime-max-sec** and the watchdog
    fire no sooner than **stop-timeout** from now, or not at all where that
    is 0 (since 4.23.0; see *doc/sd-notify.md*).

**--pid**[=*PID*]
:   **MAINPID=**: the parent's pid by default, or *PID*, *parent* or
    *self*. slinit then follows that process as the service's main
    process (since 4.14.0): a launcher that started its daemon in the
    background runs `slinit-notify --pid=$! --ready` and may exit. Only
    a process of the service is accepted; see *doc/sd-notify.md*. Keep
    the default barrier (no **--no-block**) when the daemon has left the
    launcher's process group and session: it is known to be the
    service's only while the launcher lives.

**--booted**
:   Exit 0 if the system runs systemd, which under slinit it does not:
    exit 1. Scripts use it to choose a code path.

**--fd**=*N*, **--fdname**=*NAME* (since 4.6.0)
:   Pass descriptor *N* (repeatable) to the service's fd store with the
    message (*FDSTORE=1*, *FDNAME=NAME*), as **systemd-notify --fd**: a
    shell service can keep a socket or a file open across its restarts
    (*file-descriptor-store-max* in **slinit-service**(5)), e.g.
    `slinit-notify --fd=3 --fdname=listener 3<&0`.

**--fdstore-wipe**=*GLOB* (since 4.6.0)
:   Remove the stored descriptors whose names match *GLOB*
    (*FDSTOREWIPE=*); not with **--fd**.

**--exec** ... **;** *COMMAND* [*ARG*...] (since 4.6.0)
:   Send the message, then replace slinit-notify with *COMMAND*: a
    service's command can be `slinit-notify --ready --exec ; mydaemon`,
    and the daemon is the service's main process. The **;** must be its
    own argument (quote it in a shell); a **--** after it is skipped.

**--no-block**
:   Return as soon as the message is sent. By default slinit-notify
    then waits on a barrier, as systemd-notify does: it sends
    *BARRIER=1* with a descriptor that slinit closes once it has handled
    the message, for at most 5 seconds (an unanswered barrier is an
    error, exit 1). While it waits the process is alive, which is what
    lets slinit tell it belongs to the service: one that exits at once
    may be gone when its message is read, and the message is then
    refused as a stranger's.

**--version**, **--help**

Any *VARIABLE*=*VALUE* is sent as it is: **WATCHDOG=1** feeds the
watchdog, **ERRNO=**, **EXTEND_TIMEOUT_USEC=** and the like are passed
on. Several options and assignments make one message, one line each.

**$NOTIFY_SOCKET** is a socket path, or an abstract socket written
*@name*.

# EXIT STATUS

0 when the message was sent. 1 when **$NOTIFY_SOCKET** is not set (the
service was not started with sd-notify readiness), the socket cannot be
reached, an argument is invalid, there is nothing to send, or for
**--booted**.

# SEE ALSO

**slinit-service**(5), **slinit**(8), **sd_notify**(3),
**systemd-notify**(1)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
