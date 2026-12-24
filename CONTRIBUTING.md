# Contributing to slinit

Thank you for your interest in contributing to slinit!

## How to Contribute

### Reporting Issues

- Use the GitHub issue tracker to report bugs
- Include steps to reproduce, expected behavior, and actual behavior
- Include slinit version, OS, and Go version

### Submitting Changes

1. Fork the repository
2. Create a feature branch (`git checkout -b feature/my-change`)
3. Make your changes
4. Run tests: `go test ./...`
5. Run functional tests if applicable: `./tests/functional/run-tests.sh`
6. Add a `[Unreleased]` entry to [CHANGELOG.md](CHANGELOG.md) if the
   change is user-visible (new feature, behavioural fix, security
   hardening). Internal refactors don't need one.
   If the change touches a surface listed in [STABILITY.md](STABILITY.md),
   check that it is allowed in the release it is aimed at.
7. Commit with a clear message
8. Push to your fork and open a Pull Request

### Proposing a Feature

Check first whether one of slinit's upstreams already has it — dinit
(the base: state machine, description format, `slinitctl` verbs), then
systemd, runit, s6-linux-init, OpenRC, upstart, finit, launchd, immortal
or sysvinit. If one does, match its name and semantics, and say where it
comes from; admins moving in keep their muscle memory, and the
behaviour is already worked out. A feature with no upstream analogue
can still go in, but has to justify the surface it adds. The feature
request template asks for the same.

A feature targets the next minor (4.1 and later). The 4.0 long-term-
support line takes fixes only, so a pull request for it should be a bug
or security fix — see [STABILITY.md](STABILITY.md#long-term-support).

### Code Style

- Follow standard Go conventions (`gofmt`, `go vet`)
- Keep changes focused and minimal
- Add tests for new functionality
- Update documentation if needed

### Development Setup

```bash
git clone https://github.com/sunlightlinux/slinit.git
cd slinit
go build ./...
go test ./...
```

### Testing

- **Unit tests**: `go test ./...` (~7270 tests across 146 Go dirs, 1517 _test.go files)
- **Functional tests**: `./tests/functional/run-tests.sh` (443 QEMU-based cases). `SLINIT_NO_KVM=1` forces software emulation, which is how CI runs them — reach for it when a case passes here and fails on the runner.
- **Acceptance tests**: `./tests/acceptance/ssh/run.sh` (218 SSH-driven cases against a live VM)
- **Performance harnesses**: `./tests/performance/ssh/run.sh` (93 SSH-driven perf cases) + `./tests/performance/demo/{cold-boot,minimal-boot,fork-exec-throughput,pid1-footprint,softreboot-cycle}.sh` (QEMU boot benchmarks) + `./tests/performance/runtime/` (Go microbenchmarks)
- **Fuzz targets**: 58 repo-wide — 29 under `tests/fuzz` (`go test -fuzz=FuzzConfigParse ./tests/fuzz`), 29 beside the code they exercise (`go test -fuzz=FuzzStateMachine ./pkg/service`, the runit, openrc, sysvinit and immortal converters, the sysusers/tmpfiles/killall5 parsers, `pkg/timedate`, `pkg/hostname`, `pkg/journal`, `pkg/process`, `pkg/config`, the `pkg/control` server and its shutdown-time parser, the PID-1 kernel command-line scan in `cmd/slinit`, journalctl's rendering of sender-chosen fields). CI fuzzes each package listed in `.github/workflows/tests.yml`; `go test ./tools/stats` fails if one with a target is missing. `grep -rl '^func Fuzz' --include='*_test.go' .` finds them all
- **Container**: `./tests/container/run.sh` (37 cases with slinit as real PID 1 under Docker or `CONTAINER_RUNTIME=podman`) + `./tests/container/soak.sh` (spawn+shutdown loop; `SOAK_BUDGET_SEC` bounds it by wall time)
- **Kubernetes**: `./tests/k8s/run.sh` (10 cases against a local `kind` cluster)
- **udev rules under eudev**: `./tests/udev/eudev.sh` (the rules in `data/udev/rules.d` through Void's eudev, which Sunlight runs, in a container; run it after changing them: a host's systemd-udevd accepts rule syntax eudev does not)
- Requires `qemu-system-x86_64` for functional tests, Docker for the container suite, `kind` + `kubectl` for the Kubernetes one
- A functional case whose precondition is missing calls `skip_case` and is counted as SKIPPED, not passed (since v2.7.1) — read all three numbers, since roughly one case in ten skips for want of cgroup v2, `chrt`, a machine-id, a TPM or NUMA (see `tests/functional/README.md`)

### Project Structure

- `cmd/` - Entry points: 62 directories, 61 Go binaries plus the
  `slinit-resource` shell agent (`ls cmd/` for the live list). The core
  is `slinit` (the daemon, PID 1 or not) and `slinitctl` (control CLI);
  [doc/tools.md](doc/tools.md) indexes the rest by purpose, the same
  grouping as here:
  - service execution and configuration: `slinit-runner` (post-fork
    hardening wrapper), `slinit-check` (linter), `slinit-supports`,
    `slinit-monitor`, `slinit-init-maker`
  - migration converters: `slinit-systemd-convert`,
    `slinit-openrc-convert`, `slinit-runit-convert`,
    `slinit-sysvinit-convert`, `slinit-immortal-convert`
  - journal: `slinit-journalctl`, `slinit-journald`,
    `slinit-journal-migrate`
  - system daemons: `slinit-logind`, `slinit-logouthookd`,
    `slinit-getty`, `slinit-watchdogd`, `slinit-mount`,
    `slinit-seedrng`, `slinit-inetd`
  - systemd look-alikes: `slinit-sysusers`, `slinit-tmpfiles`,
    `slinit-notify`, `slinit-sysctl`, `slinit-binfmt`, the D-Bus settings
    daemons and their CLIs (`slinit-timedated` / `slinit-timedatectl`,
    `slinit-hostnamed` / `slinit-hostnamectl`, `slinit-localed` /
    `slinit-localectl`), `slinit-loginctl`, `slinit-coredump` /
    `slinit-coredumpctl`, `slinit-inhibit`, `slinit-detect-virt`,
    `slinit-cat`, `slinit-escape`, `slinit-delta`, `slinit-ac-power`,
    `slinit-cgtop`, `slinit-systemd1-env` (the session bus's
    `systemd1` environment methods, for a user instance)
  - OpenRC shims and clones: `rc-service`, `rc-update`, `rc-status`,
    `slinit-start-stop-daemon`, `slinit-supervise-daemon`,
    `slinit-einfo`, `slinit-checkpath`, `slinit-fstabinfo`,
    `slinit-mountinfo`, `slinit-shell-var`, `slinit-svc-value`
  - sysvinit: `slinit-killall5`, `slinit-fstab-decode`
  - containers and HA: `slinit-nspawn`, `slinit-machinectl`,
    `slinit-resource`
  - shutdown and recovery: `slinit-shutdown`, `slinit-nuke`

  A new `cmd/<name>` also needs a man page with an entry in
  `doc/man/Makefile` and a row in doc/tools.md (nothing checks those),
  and, for a Go command, a `.slsa-goreleaser/` config and an entry in
  the release matrix of `.github/workflows/slsa-goreleaser.yml`
  (`go test ./tools/stats` fails without them).
- `pkg/` - Core packages: `autofs`, `bootmode`, `bpfbind`, `bpfdev`,
  `bpfip`, `catalog`, `checkpath`, `config`, `control`, `coredump`,
  `dbusservice`, `dinitwire`, `dissect`, `ebpf`, `einfo`, `envfile`, `eventloop`,
  `features`, `fstab`, `getopt`, `hooks`, `hostname`, `journal`,
  `journalbin`, `journald`, `locale`, `logging`, `machine`, `metrics`,
  `mounts`, `mountwatch`, `network`, `pathwatch`, `persist`,
  `platform`, `polkit`, `posixglob`, `power`, `process`, `recovery`, `rng`, `rusage`,
  `sdtime`, `seccomp`, `secscore`, `service`, `shutdown`, `snapshot`, `svcdirwatch`,
  `switchroot`, `timedate`, `unitname`, `utmp`, `watchdog` (54 total; run
  `ls pkg/` for the live list).
- `internal/` - `util` (path and parsing utilities), `atomicfile`
  (whole-file writes into place), `safepath` (directory resolution for
  privileged callers), `dirtrust` (which symlink on a service
  directory's path PID 1 and slinit-runner follow), `completion` (the shell completions of the
  companion tools, made from their `--help`), `confdir` (`--replace` and
  `--cat-config` of slinit-tmpfiles and slinit-sysusers), `crashguard`
  (how code in PID 1 starts a goroutine or a timer callback, and what a
  panic in one does), `ipcclean` (the IPC objects a user leaves behind,
  for `remove-ipc` and slinit-logind's `RemoveIPC=`), `killsweep` (the
  signal to every process before the machine goes down or switch-root
  leaves the initramfs), `lateexec` (the exec of a service under
  resource limits the Go runtime cannot live under), `nss` (user and
  group look-ups that can be given up on), `unixsock` (what slinit's own
  AF_UNIX listeners share), and test helpers: `dbustest` (a private
  dbus-daemon), `iouringtest`, `nstest` (a test re-run as root of a user
  namespace), `reftree` (finds upstream source trees to check against)
- `completions/` - Shell completions (bash, zsh, fish): `slinitctl`'s from its command table, the other tools' from their `--help` (`internal/completion`; `UPDATE_COMPLETIONS=1 go test ./cmd/TOOL` regenerates)
- `tests/functional/` - QEMU integration tests (443 cases)
- `tests/acceptance/ssh/` - SSH-driven live-VM cases (218)
- `tests/performance/` - performance harnesses (93 SSH + 5 QEMU harnesses + runtime microbenchmarks)
- `tests/fuzz/` - Fuzz targets (29; 29 more beside the code)
- `tests/container/` - slinit as PID 1 under Docker or Podman (37 cases + soak loop)
- `tests/k8s/` - the same image as a pod on a `kind` cluster (10 cases)
- `tests/udev/` - the shipped udev rules under eudev (`eudev.sh`)
- `demo/` - QEMU demo environment
- `doc/man/` - man pages in markdown, rendered to roff by go-md2man
  (`make -C doc/man`, which runs `go tool github.com/cpuguy83/go-md2man/v2`).
  A page starts with a one-line title, `% NAME SECTION "DATE" "slinit"
  "Sunlight Linux"`, which becomes the roff `.TH` line, and ends with an
  AUTHORS section

## License

By contributing, you agree that your contributions will be licensed under the Apache License 2.0.
