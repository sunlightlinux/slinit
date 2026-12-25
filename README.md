# slinit

[![Tests](https://github.com/sunlightlinux/slinit/actions/workflows/tests.yml/badge.svg?branch=main)](https://github.com/sunlightlinux/slinit/actions/workflows/tests.yml)
[![Release](https://img.shields.io/github/v/tag/sunlightlinux/slinit?sort=semver&label=release)](CHANGELOG.md)
[![Go](https://img.shields.io/github/go-mod/go-version/sunlightlinux/slinit)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

<sub>Part of **[Sunlight Linux](https://github.com/sunlightlinux)** · **slinit** · [slpam](https://github.com/sunlightlinux/slpam) · [slinstaller](https://github.com/sunlightlinux/slinstaller) · [slkernel](https://github.com/sunlightlinux/slkernel) · [slpkgs](https://github.com/sunlightlinux/slpkgs) · [slxbps](https://github.com/sunlightlinux/slxbps) · [sldist](https://github.com/sunlightlinux/sldist) · [sldocs](https://github.com/sunlightlinux/sldocs) · [.github](https://github.com/sunlightlinux/.github) · [slmanifests](https://github.com/sunlightlinux/slmanifests) · [ci](https://github.com/sunlightlinux/ci)</sub>

**A service manager and init system for Linux, written in Go.** Runs as
PID 1 or as an unprivileged per-user service manager, with a
dinit-compatible configuration format.

| Project | Details |
|---|---|
| **Latest release** | v4.23.1; long-term support: v4.0.6 — see [CHANGELOG.md](CHANGELOG.md) |
| **Compatibility contract** | [STABILITY.md](STABILITY.md) — control protocol v7 (min-compat v1); 4.0 is the first long-term-support line, fixes only |
| **Requires** | Go 1.25+ to build; Linux to run |
| **License** | [Apache 2.0](LICENSE) |

The core is a port of [dinit](https://github.com/davmac314/dinit), with
features layered in from [runit](http://smarden.org/runit/),
[s6-linux-init](https://skarnet.org/software/s6-linux-init/),
[OpenRC](https://github.com/OpenRC/openrc),
[upstart](https://code.launchpad.net/upstart),
[finit](https://github.com/finit-project/finit),
[launchd](https://github.com/apple-oss-distributions/launchd),
[immortal](https://github.com/immortal/immortal),
sysvinit and the service-manager
subset of [systemd](https://systemd.io/). Runlevels, where present, are
UX aliases over the dependency graph — slinit does not carry a second
state machine or config format to accommodate them.

**Deliberately out of scope:** systemd's unit object model on D-Bus, and
the ecosystem daemons a distribution already gets elsewhere (networkd,
resolved, homed). What *is* implemented from that side is the service
manager, a `journalctl` accepting all 28 short and 70 of 72 long options
of systemd v262's, with its own journal format, `slinit-logind` for
session and seat management, the `timedate1`, `hostname1` and
`locale1` daemons GNOME's settings panels call, and, opt-in for a user
instance, the environment methods of `systemd1`'s Manager on the session
bus that desktop sessions call (`slinit-systemd1-env`).

> **New here, or coming from systemd?** Start with the
> [operator's guide](doc/operators-guide.md): a systemctl ↔ slinitctl
> cheat-sheet, the handful of differences that change what you type,
> your first service, and troubleshooting.

## Install

```bash
go build -o bin/ ./cmd/...         # the daemon, slinitctl and 59 companion tools, into bin/
make -C lib/slinit-mlock install   # libslinit-mlock.so into /usr/lib/slinit, needed for `mlockall =`
make -C doc/man install            # the man pages, under /usr/local/share/man
```

`go build ./...` on its own only compiles: given several packages, Go
discards the binaries. Release builds also stamp the version, which
`--version` otherwise reports as `dev`:
`go build -ldflags "-X main.version=4.23.1" -o bin/ ./cmd/...`.
Shell completions for `slinitctl` are in [completions/](completions), or
printed by `slinitctl completion bash|zsh|fish`. The files there also cover
the companion tools: `slinit-journalctl`, `slinit-loginctl`, `slinit-inhibit`,
`slinit-check`, `slinit-hostnamectl`, `slinit-timedatectl`, `slinit-localectl`,
`slinit-coredumpctl`, `slinit-delta`, `slinit-monitor`, `slinit-cgtop`,
`slinit-machinectl`, `slinit-nspawn`, `slinit-supports`, the `slinit-*-convert`
tools and `rc-service`, `rc-update`, `rc-status`; the ones installed under a
systemd name (`journalctl`, `loginctl`, `hostnamectl`, `localectl`) complete
under both. They are made from each tool's own `--help` or flags by
`internal/completion`, and each tool's tests fail when a file is stale
(`UPDATE_COMPLETIONS=1 go test ./cmd/TOOL` rewrites it).

Three binaries matter most:

| Binary | Role |
|---|---|
| `slinit` | The daemon — PID 1, system manager, or user manager |
| `slinitctl` | The control CLI (over 100 verbs, aliases included) |
| `slinit-runner` | Post-fork exec wrapper; **required** by any service using LSM, seccomp or `restrict-*` (and, with `libslinit-mlock.so` from `lib/slinit-mlock`, by `mlockall`) |

slinit looks for `slinit-runner` (and `slinit-inetd`) in its own
directory first, then in `PATH`, then in `/usr/sbin`, `/sbin` and
`/usr/local/sbin`, so install them alongside `slinit`.

The rest are linters, converters from other init systems, drop-in
clones of OpenRC and systemd utilities, the journal pipeline and the
container helpers — see [doc/tools.md](doc/tools.md). Every binary has a
man page under [doc/man](doc/man).

Optional compatibility symlinks:

```bash
ln -s slinit-shutdown slinit-reboot        # also slinit-halt, slinit-soft-reboot
ln -s slinit /sbin/halt                    # slinit dispatches on argv[0]
ln -s slinit /sbin/poweroff
ln -s slinit /sbin/reboot
```

## Quick start

```bash
# User mode (default) — no privileges needed
slinit --services-dir ~/.config/slinit.d

# System mode
slinit --system --services-dir /etc/slinit.d

# As PID 1, starting several boot services
slinit -t network -t web-server -t database

# Container mode (Docker/LXC/Podman): SIGINT/SIGTERM become a graceful halt
slinit --container -t myapp
```

Then, from another terminal:

```bash
slinitctl list                 # what is loaded, and in what state
slinitctl start myservice
slinitctl status myservice
```

When `--services-dir` is not given, service descriptions are searched
in these directories, in order:

| Mode | Directories |
|---|---|
| System | `/etc/slinit.d`, `/run/slinit.d`, `/usr/local/lib/slinit.d`, `/lib/slinit.d` |
| User | `$XDG_CONFIG_HOME/slinit.d` (when set), `~/.config/slinit.d`, `$XDG_RUNTIME_DIR/slinit.d`, `/etc/slinit.d/user`, `/usr/lib/slinit.d/user`, `/usr/local/lib/slinit.d/user` |

The flags above are the common ones. [slinit(8)](doc/man/slinit.8.md)
documents every one; [doc/configuration.md](doc/configuration.md)
summarises them by topic.

## What it does

| Area | Capabilities |
|---|---|
| **Service types** | `process`, `scripted`, `bgprocess`, `internal`, `triggered` |
| **Dependencies** | 7 kinds — `depends-on`, `waits-for`, `wants`, `depends-ms`, `before`, `after`, `prepared-by`; two-phase transitions; cycle and depth checks. Relations by name that add no dependency: `part-of`, `conflicts`, `on-failure`, `on-success`, `upholds`, reload and stop propagation |
| **Lifecycle** | SIGTERM with per-service timeout then SIGKILL, restart policies with rate limiting and smooth recovery, `normal-exit` and `success-exit-status` codes, pause/continue, pinning |
| **Activation** | explicit, dependency-driven, socket activation (`LISTEN_FDS` with `LISTEN_FDNAMES`, Unix stream, datagram, sequenced-packet and abstract sockets, FIFOs, netlink, special files, TCP/UDP, `SO_REUSEPORT`, socket options and symlinks, `slinitctl list-sockets`), path activation via inotify, calendar and monotonic timers (several calendars per service, relative `start-on-active-sec` and `start-on-unit-inactive-sec`) that follow wall-clock steps and time zone changes (`slinitctl list-timers`), on-demand (lazy) socket activation |
| **Readiness** | `pipefd`/`pipevar` protocol, `ready-check-command` polling, D-Bus name readiness, `sd_notify` (with `MAINPID=` and `NOTIFYACCESS=`, senders authenticated by pidfd) |
| **Isolation & hardening** | filesystem sandbox (`private-tmp`, `private-devices`, `protect-system`, bind/read-only/inaccessible/no-exec paths), joining an existing network or IPC namespace, a user namespace of the service's own (`private-users`), seccomp with systemd's syscall groups, the `restrict-*` and `protect-*` clusters, eBPF device and IP filters on the service's cgroup, AppArmor/SELinux/SMACK transitions, capabilities, securebits — all fail-closed |
| **Resources** | cgroup v2 limits and weights (per-device io limits included, the device resolved at start), changed live with `slinitctl set-property`, slices and delegation, nice, ioprio, oom-score-adj, rlimits, CPU affinity, real-time scheduling per service (`sched-policy` fifo, rr or deadline, with `sched-priority`), PSI pressure watches, systemd-oomd's per-service kills on memory pressure or swap (`managed-oom-*`) |
| **Logging** | in-memory buffers, files with rotation/filtering/processors, consumer pipes, catch-all early-boot logger, `/dev/log` served into the journal for syslog(3) clients, and optionally systemd's native and stdout journal sockets, a full journal pipeline (`slinit-journalctl`: all 28 short and 70/72 long options of systemd v262's, FSS-sealed binary format, namespaces, message catalog) |
| **Control** | binary protocol over a Unix socket, goroutine per connection, push notifications for state and environment changes, runtime env and dependency edits, `--json` for `list` and `status`, Prometheus metrics endpoint |
| **PID 1 duties** | console setup, Ctrl+Alt+Del, child subreaper and orphan reaping, four degrees of shutdown haste, soft-reboot, kexec, `switch-root`, hardware watchdog, UPS power events, boot-failure recovery with an interactive rescue prompt |

systemd `.service` units load directly, with their drop-ins and their
`.socket`, `.timer` and `.path` units, and an instance of a template
(`getty@tty2` from `getty@.service`); every one of the 437 directives systemd defines for
them is either read or reported with the reason slinit does without
it, and a test fails the build on one that is neither. A user
instance (`slinit -u`) reads the systemd user units packages ship
(PipeWire, gpg-agent, dbus-broker ...) from the user unit search path. Most of the
sandbox, hardening, resource and timer directives mirror systemd's
under kebab-case names. Every upstart stanza that fits a
dependency graph (its event-driven `start on` / `stop on` model does
not), and the runit, s6, OpenRC, finit, sysvinit, launchd and immortal
feature sets are covered;
[doc/features.md](doc/features.md) is the generated list of every name
the parser and the control protocol accept — grouped by upstream where
the provenance has been traced, which is about three in five so far.
[doc/roadmap.md](doc/roadmap.md) tracks what is planned.

### Where each upstream shows up

| Upstream | What slinit takes from it |
|---|---|
| **dinit** | The base: description format, dependency types, state machine, `slinitctl` verbs — 1:1. Adds `prepared-by`; `slinitctl` also drives a live dinit daemon over dinit's own protocol |
| **runit** | `finish-command`, `ready-check-command`, `pre-stop-hook`, `env-dir`, `control-command-<SIG>`, `chroot`, `new-session`, `lock-file`, log rotation/filtering, down-file, `once` |
| **s6-linux-init** | catch-all logger, TAI64N/ISO timestamps, scheduled shutdown and cancel, wall messages, `/etc/shutdown.allow`, global boot rlimits, container exit codes and ready-fd, `slinit-init-maker` |
| **OpenRC** | `rc-service` / `rc-update` / `rc-status` shims, `/etc/rc.conf` + `/etc/conf.d/<svc>` sourcing, named-runlevel dispatch, init.d/LSB auto-detection, drop-in clones of eight utilities |
| **upstart** | `manual`, `normal-exit`, `reload-signal`, `umask`, `author`/`version`/`usage`, AppArmor stanzas, `debug`, `script … end script`, `start-on-path-*`, `.override` drop-ins |
| **finit** | `switch-root`, watchdog-driven reboot, `tty-path = @console`, `slinit.cond=` boot modes, `/etc/rc.local` runparts, `/etc/network/interfaces`, `slinit-getty`, `slinit-watchdogd` |
| **launchd** | `start-on-mount` (watches `/proc/self/mountinfo`, since inotify cannot see a mount), `socket-accept` (one instance per connection via `slinit-inetd`), `socket-multicast-group`, `standard-input-file`, `slinitctl rusage` |
| **immortal** | a supervised `output-logger` (slinit holds the pipe, so a dying logger cannot SIGPIPE its service), `logfile` and `output-logger` together, `stderr-logfile`, `hook-timeout`, `start-delay`, `follow-pid`, `slinit-immortal-convert` |
| **sysvinit** | `SIGPWR` power events, `slinit-killall5`, `slinit-fstab-decode`, `/etc/inittab` conversion |
| **systemd** | The service-manager subset — start predicates, managed service directories, the sandbox/seccomp/protect clusters, credentials, timers, `journalctl` parity, `logind`, the `timedate1`/`hostname1`/`locale1` daemons and their `*ctl` tools, `slinit-coredump` / `slinit-coredumpctl`, `slinit-inhibit`, `slinit-detect-virt`, `slinit-cat`, `slinit-escape`, `slinit-delta`, `slinit-ac-power` |

Two things are deferred by design rather than missing: finit's
`org.finit` D-Bus control API (slinit stays Unix-socket-first) and a
dlopen-style plugin ABI (Go's build model makes a stable C ABI
expensive; `hooks.d/*` scripts and env-generator binaries cover the same
ground).

## Service configuration

Service files are `key = value`, dinit-compatible. Four shapes cover
most of what people write:

```ini
# /etc/slinit.d/myservice — a long-running process
type = process
command = /usr/bin/myservice --config /etc/myservice.conf
stop-command = /usr/bin/myservice --stop
stop-timeout = 10
restart = on-failure
restart-delay = 2
restart-limit-count = 3
restart-limit-interval = 60
depends-on: network
waits-for: logging
log-type = buffer
log-buffer-size = 4096
```

```ini
# /etc/slinit.d/mydaemon — a daemon that forks and writes a pidfile
type = bgprocess
command = /usr/sbin/mydaemon
pid-file = /run/mydaemon.pid
stop-timeout = 15
depends-on: network
```

```ini
# /etc/slinit.d/myapp — output to a file instead of a buffer
type = process
command = /usr/bin/myapp
log-type = file
logfile = /var/log/myapp.log
logfile-permissions = 0640
logfile-uid = 1000
logfile-gid = 1000
```

```ini
# /etc/slinit.d/worker — process attributes, limits and confinement
type = process
command = /usr/bin/worker
run-as = worker:worker
nice = 10
oom-score-adj = 500
ioprio = be:4
cpu-affinity = 0-3
rlimit-nofile = 1024:4096
cgroup = /sys/fs/cgroup/workers
capabilities = cap_net_bind_service,cap_sys_nice
options = no-new-privs
env-file = /etc/worker.env
```

`depends-on: network` and `waits-for: logging` assume services of those
names exist: a dependency of any kind (`waits-for:` and `after:`
included) on a name with no description stops the description loading
at all. Check the names with `slinitctl list` first.

Templates (`name@argument` with `$1`), consumer pipes, socket and path
activation, shared loggers, console services, credentials and the rest
are in [doc/configuration.md](doc/configuration.md), with every
directive in [slinit-service(5)](doc/man/slinit-service.5.md).

`slinit-check <service>` validates a file offline — executables, paths,
dependencies — and `--online` checks it against the running daemon.

## slinitctl

```bash
# State
slinitctl list                          # every loaded service and its state
slinitctl status myservice              # one service, in detail
slinitctl is-started myservice          # prints the state; exit 0 iff started
slinitctl graph                         # dependency graph, Graphviz DOT
slinitctl list-dependencies myservice   # what it needs, as a tree with state marks
slinitctl list-unit-files               # the descriptions on disk: enabled / disabled / masked
slinitctl status                        # no service: the system's state, failed services, boot time
slinitctl list-sockets                  # the socket-listen listeners and their services
slinitctl list-paths                    # the start-on-path-* watches and their services
slinitctl whoami 1234                   # the service a process belongs to

# Lifecycle
slinitctl start|stop|restart myservice
slinitctl wake|release myservice         # start for dependents only / drop explicit activation
slinitctl once myservice                 # start with restart=never (until reload)
slinitctl signal HUP myservice
slinitctl signal --kill-whom=main HUP myservice   # the main process alone, not its process group
slinitctl pause|continue myservice       # SIGSTOP / SIGCONT
slinitctl run -- /usr/bin/thing          # transient service (systemd-run analogue)
slinitctl run -p MemoryMax=500M -p NoExecPaths=/ -- /usr/bin/thing   # systemd-run's properties work
slinitctl run --on-calendar 'Mon 03:00' -- /usr/bin/backup             # a transient timer

# Configuration, at runtime
slinitctl reload myservice               # re-read from disk, no restart
slinitctl edit myservice                 # checked before it is installed; --overlay edits a conf.d overlay
slinitctl revert myservice               # drop that overlay
slinitctl reload-all
slinitctl unload myservice                # drop a stopped service from memory
slinitctl enable|disable myservice        # persisted waits-for edge from boot; also starts/stops
slinitctl mask|unmask myservice           # refuse every start, as systemctl mask
slinitctl set-property myservice MemoryMax=1G   # resource limits of a running service, now
slinitctl add-dep|rm-dep myservice waits-for other   # either argument order
slinitctl setenv myservice KEY=VALUE      # per service; setenv-global for all
slinitctl --user import-environment DISPLAY WAYLAND_DISPLAY   # the session's variables, for its services

# Logs and attach
slinitctl catlog myservice                # the in-memory buffer
slinitctl attach myservice                # the service's virtual TTY, Ctrl+] detaches

# System
slinitctl shutdown poweroff|reboot|halt|kexec|soft-reboot
slinitctl shutdown reboot +5             # or HH:MM; `shutdown -c` cancels
slinitctl analyze                         # boot timing; `analyze plot` draws an SVG
slinitctl analyze security sshd           # exposure score, as systemd-analyze security
slinitctl analyze calendar 'Mon..Fri 09:00'   # normalized form and next elapse; also `analyze timespan`
slinitctl log-level debug                 # PID 1's log level, changed without a reboot
slinitctl boot-time
```

Every subcommand, its flags and its exit codes:
[slinitctl(8)](doc/man/slinitctl.8.md). `--system` and `--user` pick the
instance explicitly; a user's `slinitctl --system list` (or `status`)
reads the system's services through a read-only socket, without PIDs.

**slinitctl** also controls a live [dinit](https://github.com/davmac314/dinit)
daemon — it detects dinit at connection time and speaks dinit's own control
protocol for every command the two share; slinit-only verbs report that a
dinit daemon does not support them.

## Architecture

slinit keeps dinit's service-management design and expresses it in Go:

* **goroutines and channels** instead of dinit's dasynq event loop
* **interfaces and struct embedding** instead of C++ virtual dispatch
* **two-phase state transitions** (propagation, then execution) — the
  correctness property inherited from dinit
* **one goroutine per child**, with channel notification on exit
* **one scheduling lock** held across every transition; a transition
  that cannot finish is reported with a goroutine dump to
  `/run/slinit-stall.stack` rather than hanging silently
* **binary control protocol** over a Unix socket, goroutine per
  connection, with push notifications for state and environment changes

```
cmd/              62 directories: 61 Go binaries + a shell resource agent
pkg/service/      state machine, service types, the dependency graph
pkg/config/       dinit-compatible parser and the service loader
pkg/control/      the binary protocol, server and connections
pkg/process/      fork/exec, child monitoring, fd handling
pkg/seccomp/      cBPF compiler, syscall groups, the restrict-* cluster
pkg/journal/      journal readers, writers and the binary format
pkg/shutdown/     shutdown sequences, power events, soft-reboot
doc/man/          63 man pages — the reference for every binary
tests/            unit, functional (QEMU), acceptance and container suites
```

### PID 1 signal handling

| Signal | Action | Sent by |
|---|---|---|
| `SIGTERM` | reboot | busybox `reboot` |
| `SIGINT` | reboot | Ctrl+Alt+Del |
| `SIGQUIT` | poweroff | — |
| `SIGUSR1` | reopen the control socket | recovery, once the filesystem is writable |
| `SIGUSR2` | poweroff | busybox `poweroff` |
| `SIGPWR` | run the power hook | UPS daemons (nut, apcupsd) |
| `SIGHUP` | ignored | — |
| `SIGCHLD` | reap orphans | child exit |
| `SIGRTMIN+3…+6` | halt, poweroff, reboot, kexec | systemd-compatible containers |

The RT signals let `kill -s RTMIN+4 1` shut a container down cleanly
with no slinitctl in the image. On a PID 1 that is not a container,
signal-driven shutdown can be gated by `/etc/slinit/shutdown.allow`.
Once a shutdown is under way, a further shutdown signal is not gated:
it escalates the shutdown instead.

## Documentation

| Document | Contents |
|---|---|
| [doc/operators-guide.md](doc/operators-guide.md) | Start here if you run systems: systemd mappings, first service, troubleshooting |
| [doc/user-services.md](doc/user-services.md) | Per-user service managers: starting one, systemd user units (PipeWire and the like), the session's environment |
| [doc/sd-notify.md](doc/sd-notify.md) | The sd_notify protocol: every key systemd documents and what slinit does with it |
| [doc/elogind-migration.md](doc/elogind-migration.md) | Replacing elogind with slinit-logind: what carries over, what differs, what is not supported |
| [doc/configuration.md](doc/configuration.md) | Service examples by shape, directive tables by topic, daemon flags |
| [doc/tools.md](doc/tools.md) | Index of the companion tools, with usage examples |
| [doc/features.md](doc/features.md) | Generated list of every accepted directive and opcode, by upstream |
| [doc/roadmap.md](doc/roadmap.md) | Development history and what is planned |
| [doc/man/](doc/man) | 63 man pages — one per binary, plus slinit-service(5) |
| [STABILITY.md](STABILITY.md) | What will not break, and how deprecation works |
| [CHANGELOG.md](CHANGELOG.md) | Release history, with the reasoning behind each version number |
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to build, test and submit a change |
| [SECURITY.md](SECURITY.md) | How to report a vulnerability |

## Testing

```bash
go test ./...                             # ~7900 unit tests and 43 benchmarks
./tests/functional/run-tests.sh           # 467 cases, each in its own QEMU VM
./tests/functional/selftest.sh            # checks the harness can still fail a case
./tests/container/run.sh                  # 38 cases with slinit as a container's PID 1
./tests/udev/eudev.sh                     # the udev rules under Void's eudev, in a container
go test -fuzz=FuzzConfigParse ./tests/fuzz
```

The suites that need a live target take their host over SSH:

```bash
ACCEPTANCE_HOST=... ACCEPTANCE_PORT=... ACCEPTANCE_USER=root \
  ./tests/acceptance/ssh/run.sh           # 218 cases
ACCEPTANCE_HOST=... ACCEPTANCE_PORT=... ACCEPTANCE_USER=root \
  ./tests/performance/ssh/run.sh          # 93 cases; see tests/performance/README.md
```

70 fuzz targets in all: 29 under `tests/fuzz`, the rest beside the code
they exercise, so `./tests/fuzz` alone does not reach them —
`grep -rl '^func Fuzz' --include='*_test.go' .` finds every one. CI runs
the unit, functional, fuzz, performance and container suites (the last
under Docker and rootless Podman) and the udev rules check, plus a nightly
container soak; the SSH and k8s tiers run downstream against real targets.

A functional run reports passes, skips and failures separately: around
one case in ten skips for want of cgroup v2, `chrt`, a machine-id, a TPM
or NUMA in the VM. Read all three numbers.

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) has the build, test and review
expectations. The short version: `go build ./...`, `go vet ./...`,
`go test ./...`, and a functional case for anything that touches
behaviour as PID 1.

## License

[Apache License 2.0](LICENSE)
