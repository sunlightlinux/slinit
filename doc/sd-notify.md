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

The sender is the pid in the message's `SCM_CREDENTIALS`. A process with
`CAP_SYS_ADMIN` may put any pid there, so on Linux 6.5 and later the
socket also asks for `SO_PASSPIDFD`, as systemd does: the kernel then
attaches a pidfd for the process that really sent the message, which no
sender sets. While that process lives the pidfd decides who sent it, and
a message whose credentials name another process is dropped. On an
older kernel, or once the sender has exited before slinit reads it,
the credentials are all there is.

A service can change who may send while it runs with `NOTIFYACCESS=`
(`main`, `exec`, `all` or `none`), as systemd allows: it applies from the
next message until the service is started again. `none` is then final for
that run, since no later message counts. `slinitctl show` reports the
value in force as `NotifyAccess=`.

A message that arrives while the service's socket is being closed —
the service has exited and slinit is tearing it down — is dropped, not
waited for: an `EXTEND_TIMEOUT_USEC=` sent on the way out has nothing
left to extend.

A message may carry up to 253 descriptors, the kernel's limit (32 before
4.22.0). slinit closes the ones it does not keep in the background, as
that can take as long as whoever made the file likes; with 64 such closes
of one service waiting, it takes no more descriptors from its socket until
some end.

Of a message longer than 4096 bytes, the lines that are whole in the first
4096 count.

## The keys

| Key | slinit | Since |
|---|---|---|
| `READY=1` | the service is STARTED; a `WATCHDOG=1` before it does not count | 4.1.0 |
| `STATUS=…` | logged when it changes; `slinitctl status` shows it as *Status:*, `show` as `StatusText=`; an empty one clears it, and one that is not UTF-8 is ignored (since 4.22.0) | 4.6.0 (shown) |
| `ERRNO=…`, `BUSERROR=…` | shown as *Error:* and `StatusErrno=` / `StatusBusError=`; `ERRNO=0` clears | 4.6.0 |
| `WATCHDOG=1` | keepalive for `watchdog-timeout` | 4.1.0 |
| `WATCHDOG=trigger` | the watchdog action now (watchdog signal, then the restart policy), with or without `watchdog-timeout`; once started (systemd also acts during the start) | 4.6.0 |
| `WATCHDOG_USEC=…` | the watchdog timeout for the rest of the run, from now; arms one where none was configured; `0` turns it off; kept however early it comes | 4.6.0 |
| `EXTEND_TIMEOUT_USEC=…` | the start, stop or abort timeout, `runtime-max-sec` and the watchdog fire no sooner than this from now; a `WATCHDOG=1` sent in that time does not shorten it (since 4.23.0; systemd counts `WatchdogSec=` from it) | 4.6.0 |
| `RESTART_RESET=1` | the `restart-steps` / `restart-delay-step` backoff starts over, and with it the count of `restart-max-consecutive` (since 4.24.0) | 4.6.0 |
| `FDSTORE=1`, `FDNAME=…` | the attached descriptors go to the fd store (`file-descriptor-store-max`) and come back on the next start; one that is already stored is not stored twice (since 4.22.0). A name that is not valid is ignored and the descriptor stored as `stored` | 1.10.55 |
| `FDSTOREREMOVE=1`, `FDSTOREWIPE=…` | remove stored descriptors by name or by glob | 3.6.0 |
| `BARRIER=1` | works: slinit closes every descriptor it does not store, which is what `sd_notify_barrier()` waits for | — |
| `STOPPING=1` | the service is ending by itself: `runtime-max-sec` and the watchdog fire no sooner than `stop-timeout` from now (with `stop-timeout = 0`, not at all), whether it goes on sending `WATCHDOG=1` or not. A process that `smooth-recovery` or `socket-activation = on-demand` launches next has `runtime-max-sec` again, all of it after `stop-timeout = 0`, and else what is left of the run's, as without `STOPPING=1`. The service stays STARTED until it exits, and the exit is judged as any exit is; systemd also kills one that has not ended by `TimeoutStopSec=`, slinit only one that has `runtime-max-sec` or a watchdog | 4.23.0 |
| `RELOADING=1`, `MONOTONIC_USEC=…` | with `reload-notify` (`Type=notify-reload`): `RELOADING=1` with a timestamp no older than the reload-signal, then `READY=1`, ends the reload `slinitctl reload-signal` waits for; `slinit-notify --reloading` adds the timestamp | 4.6.0 |
| `READY=0` | ignored | — |
| `MAINPID=…` | another process of the service becomes its main process: see below | 4.14.0 |
| `MAINPIDFDID=…` | with `MAINPID=`: the pidfd inode id (`st_ino`) of that process; a pid that has passed to another process is refused. On a kernel without such ids (before 6.9) and on 32-bit systems it is not checked | 4.23.0 |
| `MAINPIDFD=1` | the process of the one pidfd sent with the message becomes the main process, under the rules of `MAINPID=`, which it goes before | 4.23.0 |
| `NOTIFYACCESS=…` | sets `notify-access` until the next start (see *Who may send*) | 4.14.0 |
| `FDPOLL=0` | with `FDSTORE=1`: keep the descriptor even when its other end is gone. Without it, one that poll(2) reports `POLLHUP` or `POLLERR` for makes room in a full store; systemd drops it at once | 4.25.0 |
| `EXIT_STATUS=…` | ignored, as systemd ignores it from a service (it is for a manager telling its container's manager how it ended); the service's exit status is the one its main process exits with | — |
| `VARLINKERROR=…` | ignored | — |
| `X_*` | ignored, as systemd does with keys it does not know | — |

## MAINPID=: a new main process

A launcher that forks the daemon and exits tells slinit which process to
follow with `MAINPID=<pid>`; from then on that process is the service's
main process. Its exit is the service's exit, judged by the restart
policy like any other; stop, reload, pause and watchdog signals go to it
(to its process group too, as before, when it leads its own group or is
still in the one slinit created for the service; otherwise to it alone);
`slinitctl status` shows its pid. The launcher's own exit is then only
logged. When the new main process exits, what is left of the process
group and session slinit created for the launcher, and of the new main
process's own if it led one, is killed with it, as a launched main
process's group is (not with `signal-process-only`): a worker it forked
does not outlive the service. A `READY=1` in the same message counts, so a launcher can say
both at once:

```sh
mydaemon --foreground &
slinit-notify --pid=$! --ready     # waits until slinit has read it
```

Only a process of the service is accepted, since it is the process slinit
will signal and kill; `MAINPID=` naming anything else is refused and
logged with the sender's pid. The process named must be

- running: not a zombie, not a thread id, not gone;
- not PID 1 or slinit, and not a process slinit started and waits for
  itself (another service's process, a hook) — except the one it
  launched for the service, to which naming it hands the main process
  back;
- in a service with a cgroup of its own (`cgroup`, `slice`), in that
  cgroup or below it, which is systemd's rule; in one without, a
  descendant of the current main process, or in the process group or
  session slinit created when it launched the service.

systemd also accepts a process outside the service when the message was
sent as root; slinit does not, as most services run as root. The message
counts while the service is starting or started; during a stop, or while
one of its hooks runs, it is refused. slinit holds the new process by a
pidfd from before it checks it, so the checks and everything after are
about that process, never about another that took its pid number.

While the launcher still runs, it and its descendants may go on sending
messages beside the new main process (not with `notify-access = main`),
and it can take the main process back with its own pid (since 4.22.0;
before, only the new main process could hand it back).

Send `MAINPID=` from the launcher, or from a process that stays until
slinit has read it, as `slinit-notify` does by default and
`sd_notify_barrier()` provides. A daemon that sends it for itself and
whose launcher then exits is no longer the main process's descendant,
and its message is refused as a stranger's if slinit reads it after
that exit (the process group does not make a sender: it can be joined
from other services). Likewise, without a cgroup, a daemon that left the
launcher's process group and session (`setsid()`, a double fork) is the
service's only as the launcher's descendant, while the launcher lives.
A `MAINPID=` queued before the launcher exits is handled before its exit
is, as systemd reads its notify socket before reaping.

slinit as PID 1, or in a container (`-o`), is the subreaper the daemon is
re-parented to when its launcher exits, so it gets the daemon's exit
status. Running under another subreaper, the daemon is reaped by that
one, and the service sees only that it ended: the exit counts as a
failure (*exit status unknown*), as a `bgprocess` daemon's does.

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
