# Container-mode tests

slinit as PID 1 of a real container (`slinit -o`), driven from the host
through the container runtime's CLI.

The other suites do not cover this. The functional suite boots slinit as
PID 1 of a VM, and acceptance case 69 runs `slinit -o` as a child of a
shell. So nothing exercised the combination a Docker or Podman user
actually gets: container mode *and* PID 1 of a PID namespace. The first
run of this suite found two bugs that only show up there (see below).

## Usage

```bash
./tests/container/run.sh                     # all cases (~1 min)
./tests/container/run.sh cases/06-*.sh       # some cases
VERBOSE=1 ./tests/container/run.sh           # print every check, not only failures

./tests/container/soak.sh                    # 100 spawn/shutdown cycles (~5 min)
CYCLES=500 ./tests/container/soak.sh

KEEP_IMAGE=1 ...                             # reuse the image from the last run
```

Requirements: Go, and a working `docker` or `podman` the user may talk to. The image
is `busybox:1.37-musl` plus statically built `slinit`, `slinitctl` and
`slinit-runner`, tagged `slinit-container-test:local` and rebuilt from
the working tree on every run unless `KEEP_IMAGE=1`.

`CONTAINER_RUNTIME=podman` selects Podman, and both runtimes are
exercised: 34/34 under Docker (2026-11-27), 22/23 under rootless Podman 6.0 (before cases 24-34 existed), where
`17-memory-limit` skips itself, and 35/36 under rootless Podman 6.1 on
AlmaLinux 10 with SELinux enforcing (2026-12-06), where it skips for
want of swap. On a SELinux host the suite runs its containers with
`--security-opt label=disable`: they bind-mount service directories
from `$TMPDIR`, which a confined container may not read. Rootless is the more searching of the two,
because the container's root is a mapped uid with no real CAP_SYS_ADMIN.

That one skip is the runtime's limit, not slinit's: applying `--memory`
needs the `memory` controller delegated to the user slice, and a host that
delegates only `pids` fails the container at creation, before slinit is
executed. The case probes for the cap and skips with that reason rather
than reporting assertions about a container that never started. A skipped
case is counted and explained separately in the summary — it is not folded
into the passes.

Kubernetes is covered separately by `tests/k8s/` (10 cases on a local
`kind` cluster), which starts a pod whose container runs `slinit -o`
against the same PID 1 contract these cases pin.

## What the cases pin

| Case | Contract |
|------|----------|
| 01-boot-and-stop | slinit is PID 1; `docker stop` exits 0 well inside the 10s grace period; results dir says `h` |
| 02-exit-code | the workload's exit code becomes the container's, including a workload that exits instantly |
| 03-signal-exit-code | a workload killed by signal N exits 128+N |
| 04-load-failure | a broken service tree exits 1 at once, with the reason in `docker logs` |
| 05-zombie-reaping | orphans reparented to PID 1 are reaped |
| 06-signals | SIGINT, SIGRTMIN+3/+4/+5 each exit 0 with haltcode `h`/`h`/`p`/`r` |
| 07-stop-timeout | a service ignoring SIGTERM is killed by slinit after its stop-timeout, not by the runtime |
| 08-escalation | a third SIGTERM forces the exit (acceptance 69, as real PID 1) |
| 09-control-socket | `docker exec … slinitctl start/stop/restart` work, with exit codes |
| 10-read-only-rootfs | boots and stops with only `/run` and `/tmp` writable |
| 11-shutdown-from-inside | `slinitctl shutdown halt/poweroff/reboot/softreboot` each exit 0 with their halt code |
| 12-restart-after-kill | a `restart = yes` service killed from outside comes back; the container stays up |
| 13-boot-target-lost | when nothing keeps the boot target up, the container ends with the reason logged |
| 14-runtime-log-visibility | `docker logs` keeps receiving events after boot, not only during it |
| 15-not-pid1 | works as PID 2 under `docker run --init` |
| 16-pause-unpause | survives `docker pause` without restarting services or wrong timeouts |
| 17-memory-limit | a service that hits `--memory` dies alone: slinit and the other services stay up |
| 18-pids-limit | PID 1 survives `--pids-limit` exhaustion and still stops cleanly |
| 19-process-tree-cleanup | stopping a service takes its background children and grandchildren with it |
| 20-sighup-noop | SIGHUP is claimed but acted on by nobody |
| 21-nginx-workload | nginx under slinit serving real HTTP through a published port, its access log visible in the container log, stopped on command |
| 22-shutdown-haste | the four degrees of shutdown haste (plain, `now`, `--fast`, `--superfast`) against a service that ignores SIGTERM |
| 23-metrics | the Prometheus endpoint scraped from outside the container; a service's restart counter moves after it is killed and does not reset; `/status` over TCP gives no PIDs (since 4.17.0) |
| 24-machine-id-variants | an empty, an `uninitialized` and a malformed `/etc/machine-id`: the container boots and survives service events; the first two do not even warn (v4.0.3 died at start, exit 111, on all three) |
| 25-pid1-argv | slinit's own argv as PID 1: `--syslog-socket=` (empty) switches /dev/log off while the default serves it, and `-t NAME` picks the boot service (guards 67bb49c: without it the empty value was ignored) |
| 26-pids-limit-cgroup-hidden | `--pids-limit 25` with an empty tmpfs over /sys/fs/cgroup, so slinit cannot read the limit: it boots on a small fixed thread reserve and stops cleanly (with only 0f1c71d, before 58d2b19, it died at start, exit 2) |
| 27-restart-keeps-container | five `slinitctl restart app` with the boot target depending on app: the container stays up and app is STARTED after each (4.0.3 ended the container at the first, `Error: EOF`) |
| 28-crash-after-stop-is-failure | after `slinitctl stop` of a side service, a crash of the workload ends the container non-zero; stopping the workload itself still exits 0 (4.0.3 exited 0 for the crash) |
| 29-non-root-pid1 | `--user 1000:1000` with `-p /tmp/ctl.sock`: the workload runs as 1000, slinitctl answers, a restart keeps the container, `docker stop` exits 0 and a crash exits non-zero (4.0.3 ended the container on the restart) |
| 30-restart-after-sigkill | the container is SIGKILLed and `docker start`ed twice: the old control socket left in /run does not keep slinit from coming up (fails if the stale socket is not removed before bind) |
| 31-console-service | `options = runs-on-console`: with `-t` the service's terminal is /dev/console; without a tty there is no /dev/console, and the service still starts with its output in `docker logs` (fails if a console that cannot be opened fails the start, or if the option is ignored) |
| 32-crash-loop | a workload crash-looping with `restart-delay` and `restart-limit-count = 3`, its boot target `restart = yes`: the container stays up through the delays and `docker stop` exits 0 in the middle; once the limit is used up (3 restarts, 4 runs) the container ends as a failure (4.0.3 never ended it: boot waited in STARTING for good; and it counted each exit twice, 3 runs) |
| 33-other-failure-loops | a bgprocess daemon crash-looping (boot `restart = yes`), a process with `smooth-recovery`, and a failed scripted setup step: each ends the container as a failure after the runs it is allowed (4, 4, 1) and the workload never starts after the failed setup (4.0.3 hung on the bgprocess loop after 3 runs) |
| 34-no-wait-restart-keeps-dependency | eight `slinitctl --no-wait restart app` with app the only holder of dep: app and dep are STARTED after each (4.0.3: app waited in STARTING for a stopped dep at the first) |
| 35-exit-action-status | `failure-action = exit` with `failure-action-exit-status = 42`, the same unset (the job's exit 3), and `success-action = exit` with status 5, beside a long-running workload: the container exits with 42, 3, 5; a job whose command does not exist exits 255, not success (4.5: exit refused as PID 1, the container ran on) |
| 36-unprivileged-boot-time | `slinitctl boot-time` run as nobody asks over the read-only socket `/run/slinit-ro.socket` and gets the system's boot report with no PIDs; the main socket and every other command over the read-only one stay closed to it (before 4.12.0 it reached no system manager); `--system list --json` and `status --json` of two services answer there with no PIDs (since 4.17.0) |
| 37-rlimit-above-hard | a service limit above the hard limit slinit itself has, for a service that runs as another user (`User=` with `LimitNPROC=infinity`), with `--ulimit` giving PID 1 the low hard limit: with `CAP_SYS_RESOURCE` the service gets what it asks for, without it the nearest the kernel allows, and the log says so; the instances of a `socket-accept` service get it through `slinit-inetd` (4.0.3 to 4.20.0: the service never started) |
| 38-writable-cgroup | a container whose cgroup is writable (`--systemd=always` with Podman, `writable-cgroups` with Docker; skipped where neither works): slinit and a service without a cgroup are in `init.scope`, a service in a slice has its `pids.max`, `exec` still enters the container, the stop is clean; a first service with a limit started through `exec` with another `exec` session open has it; and a run without the option starts the same service without the limit (before 4.24.0 the service in the slice did not start: "operation not supported") |

`soak.sh` runs the lifecycle over and over against a tree with a
worker, an orphan generator and a SIGTERM-ignoring service. It rotates
the stop method between `docker stop`, SIGINT and SIGRTMIN+4. A cycle
fails on a 10s readiness timeout, a non-zero exit, a runtime SIGKILL
(137), or a stop slower than `STOP_BUDGET_MS` (5000). It prints
p50/p95/max for readiness and stop time, and keeps the logs of failed
cycles in `_build/soak/`. Each such log starts with the host's load and
pressure, the time the stop was sent and the client returned, and the
runtime's `State.StartedAt`, `FinishedAt`, `ExitCode` and `OOMKilled`,
followed by the logs with the runtime's timestamps, so a late exit of
slinit can be told from a runtime that noticed it late.

## Getting an application's own logs out of a container

slinit discards a service's output unless told otherwise: the default
`log-type` is `none`, as it is in dinit. In a container that surprises,
because images log to stdout and expect the runtime to collect it —
nginx's access log is a symlink to `/dev/stdout`, and it ended up in
`/dev/null`.

Give the service slinit's own stdout:

```
options = runs-on-console
```

There is no `/dev/console` in a container without a tty, so the service
falls back to slinit's stdout, which is the runtime's log stream. Case
21 pins this. `logfile = /dev/stdout` does not work — opening it fails
with ELOOP — and `log-type = buffer` keeps the output inside the
container, readable with `slinitctl catlog`.

## Bugs this suite found

- **An instantly-exiting boot service hung slinit forever.** The service
  set created its inactive-notification channel lazily, when the event
  loop first asked for it, so a service that died before `Run` started
  had its notification dropped. Not container-specific: as bare-metal
  PID 1, the same boot never reached the recovery menu. Regression
  test: `pkg/eventloop/early_inactive_test.go`, plus case 02's
  `exit 7`.
- **Exit messages were lost.** `os.Exit` skips the deferred catch-all
  `Stop()`, so whatever was still in the catch-all pipe never reached
  the console. A container with a missing service exited 1 with nothing
  in `docker logs` but startup warnings. Case 04 checks for the reason.
- **`docker logs` went silent once boot finished.** slinit mutes the
  catch-all's console tee at boot-ready, because on real hardware that
  console is a serial line shared with getty. A container has neither,
  and `/run/slinit/catch-all.log` dies with the container, so everything
  after boot — a crash loop, a restart limit, the reason for an exit —
  was written nowhere an operator could reach. Not muted in container
  mode any more. Regression test: case 14, which fails on the old code.
