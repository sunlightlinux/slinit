# sd_notify under slinit

A service with `ready-notification = sd-notify` — and every systemd unit
with `Type=notify` or `Type=notify-reload` — gets `$NOTIFY_SOCKET`, and
talks to slinit with systemd's protocol: datagrams of `KEY=VALUE` lines,
sent with **sd_notify**(3) from libsystemd, with any of its
reimplementations, or from a shell with **slinit-notify**(1). This page
lists every key systemd documents and what slinit does with it. The
reference for each directive named here is
[slinit-service(5)](man/slinit-service.5.md).

## Who may send

The socket is writable by anyone; a message counts only when the kernel
credentials on it name the service's main process or, unless
`notify-access = main`, one of its descendants (a shell script's
`slinit-notify`, a worker). Anything else is dropped, descriptors
attached included. `notify-access = none` turns notification off.

A message that arrives while the service's socket is being closed —
the service has exited and slinit is tearing it down — is dropped, not
waited for: an `EXTEND_TIMEOUT_USEC=` sent on the way out has nothing
left to extend.

## The keys

| Key | slinit | Since |
|---|---|---|
| `READY=1` | the service is STARTED; a `WATCHDOG=1` before it does not count | 4.1.0 |
| `STATUS=…` | logged when it changes; `slinitctl status` shows it as *Status:*, `show` as `StatusText=` | 4.6.0 (shown) |
| `ERRNO=…`, `BUSERROR=…` | shown as *Error:* and `StatusErrno=` / `StatusBusError=`; `ERRNO=0` clears | 4.6.0 |
| `WATCHDOG=1` | keepalive for `watchdog-timeout` | 4.1.0 |
| `WATCHDOG=trigger` | the watchdog action now (watchdog signal, then the restart policy), with or without `watchdog-timeout`; once started (systemd also acts during the start) | 4.6.0 |
| `WATCHDOG_USEC=…` | the watchdog timeout for the rest of the run, from now; arms one where none was configured; `0` turns it off; kept however early it comes | 4.6.0 |
| `EXTEND_TIMEOUT_USEC=…` | the start, stop or abort timeout, `runtime-max-sec` and the watchdog fire no sooner than this from now | 4.6.0 |
| `RESTART_RESET=1` | the `restart-steps` / `restart-delay-step` backoff starts over | 4.6.0 |
| `FDSTORE=1`, `FDNAME=…` | the attached descriptors go to the fd store (`file-descriptor-store-max`) and come back on the next start | 1.10.55 |
| `FDSTOREREMOVE=1`, `FDSTOREWIPE=…` | remove stored descriptors by name or by glob | 3.6.0 |
| `BARRIER=1` | works: slinit closes every descriptor it does not store, which is what `sd_notify_barrier()` waits for | — |
| `STOPPING=1` | parsed, no effect: the exit that follows is judged as any exit is | — |
| `RELOADING=1`, `MONOTONIC_USEC=…` | with `reload-notify` (`Type=notify-reload`): `RELOADING=1` with a timestamp no older than the reload-signal, then `READY=1`, ends the reload `slinitctl reload-signal` waits for; `slinit-notify --reloading` adds the timestamp | 4.6.0 |
| `READY=0` | ignored | — |
| `MAINPID=…`, `MAINPIDFD=1`, `MAINPIDFDID=…` | ignored: slinit follows the process it started | — |
| `NOTIFYACCESS=…` | ignored: `notify-access` is set in the service file | — |
| `FDPOLL=0` | ignored: slinit does not poll stored descriptors | — |
| `VARLINKERROR=…`, `EXIT_STATUS=…` | ignored | — |
| `X_*` | ignored, as systemd does with keys it does not know | — |

## From a shell

```sh
slinit-notify --status="migrating schema"
slinit-notify EXTEND_TIMEOUT_USEC=30000000     # 30 s more, ask again before it runs out
slinit-notify --ready --status="serving"
slinit-notify WATCHDOG=1                        # from the main loop, at least every watchdog-timeout
```

`slinit-notify` waits until slinit has read the message (a `BARRIER=1`),
so a script that exits right after it does not race its own message.
Pass `--no-block` not to wait.

A `command =` line is expanded by slinit before the shell sees it, so a
shell variable needs `$$VAR` there; see *command* in slinit-service(5).

## Checking what a service said

```sh
slinitctl status mydaemon          # Status: "serving", Error: 5 (input/output error)
slinitctl show mydaemon | grep ^Status
```
