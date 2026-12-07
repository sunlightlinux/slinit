# Changelog

All notable changes to slinit are documented here. Format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Development from **v2.0.0** onward focuses on three tracks:

- **New features** — targeted, additive; no gratuitous surface growth.
- **Security features** — hardening knobs, fail-closed contracts,
  supply-chain hygiene.
- **Code fixing** — regressions, upstream parity, quality, refactors
  that stay behind existing behaviour.

Pre-v2.0.0 history is summarised at the bottom; `git log v1.10.55` has
the full commit-level record.

Release tags through the 2.x line are lightweight. Seven of them (v2.1.0,
v2.2.1–v2.2.7) were annotated and were converted on 2026-10-01 for
consistency; the messages their tagger wrote are kept in
[doc/annotated-tag-archive.md](doc/annotated-tag-archive.md).
**From v3.0.0 onward tags are annotated and signed**, so a release can be
verified with `git tag -v`.

## [Unreleased]

### Fixed
- **slinit-openrc-convert dropped `command_args_background`.** These
  are the arguments that make a self-forking daemon fork
  (`--daemon`), which start-stop-daemon passes after `command_args`. A
  script with them and a `pidfile` became a `bgprocess` whose command
  stayed in the foreground, so its start waited for a launcher that
  never exited and timed out. They are now appended to `command` where
  the daemon forks itself, and left out where slinit keeps it in the
  foreground (`command_background=yes`, `command_args_foreground`,
  `supervisor=supervise-daemon`). Compat: converting such a script
  again writes a different `command`; a file already converted is
  unchanged.

## [4.15.0] — 2026-12-07

**systemd and elogind semantics, a stricter slinitctl, and a PID 1 that
a service's user cannot steer with a symlink.** The systemd side:
`SuccessExitStatus=`, `KillMode=process` and `mixed` as systemd means
them, an empty `CapabilityBoundingSet=`, `RestrictNamespaces=` with a
list, abstract, datagram, sequenced-packet, netlink, FIFO and special
listeners, several `EnvironmentFile=` and `OnCalendar=` lines,
`OnActiveSec=` and `OnUnitInactiveSec=`, `MakeDirectory=`, soft-reboot
and kexec actions, and an `Accept=yes` socket converted with its
template. slinit-logind: inhibitor locks that survive a restart,
lingering users, the lid checked again while it stays closed,
`io.systemd.Shutdown` over Varlink, `SleepOperation=`, and polkitd
asked about `Inhibit` and `SetWallMessage`. slinitctl: `COMMAND
--help`, `--json` for `list` and `status`, the reason and time of a
stop in `status`, `analyze security`, `calendar` and `timespan`,
systemctl's `show` keys, list filters and `enable --now`;
`slinit-journalctl FIELD=VALUE`; completions for 22 companion tools.
Security: PID 1 opens log files, lock files, socket and FIFO paths and
service directories one component at a time and follows no link a
service's user could have planted; a dynamic-user service's files no
longer pass to the next service given its UID; a service's mounts no
longer reach the host through `namespace-mount`; slinit-logind refuses
when polkitd fails rather than deciding itself; and bash completion no
longer runs what a service name says. Eight state-machine faults, most of
which left a service STARTING or STOPPING for good, are fixed; the
model check's new liveness pass found them. The control protocol stays at version 7: no
command or reply is added. What changes for an existing setup:

- A systemd unit loaded directly (not converted first) now gets what
  its lines mean under systemd: `SuccessExitStatus=` makes the listed
  exits clean (restart, actions, `OnFailure=`, `is-failed`);
  `KillMode=process` signals the main process alone and leaves the rest
  of its group running; resource directives without `Slice=` put it in
  `system.slice/<name>` rather than the shared `--cgroup-path` cgroup;
  `DynamicUser=yes` brings `protect-system = strict`.
- A native `kill-mode = process` or `mixed` line now does what
  slinit-service(5) said: `process` no longer signals the group, and
  `mixed` sends the stop signal to the main process alone. A service
  without the line is unchanged.
- A dynamic-user service gets a name-derived UID, usually the same at
  every start; its state, cache, logs and runtime directories are
  `root:<gid>` 0700 while it is stopped, and are re-owned in PID 1 at
  the first start after the upgrade.
- A `logfile`, `lock-file`, `socket-listen`, `fifo:` or `special:` path
  through a symlink that a non-root user owns or could have placed
  fails with an error naming the link and saying what to change; so
  does any symlink below the base of a state, cache, logs or runtime
  directory except one root made directly in the base. Root's links in
  directories only root can write (`/var/run -> /run`) work as before.
- `namespace-mount` no longer lets the service's mounts reach the host,
  and such a service, like one with `namespace-net`, now needs
  `slinit-runner`. `namespace-net` brings `lo` up.
- A `socket-listen` value starting `unix:`, `unixgram:`, `unixpacket:`,
  `fifo:`, `netlink:`, `special:` or `special-rw:`, and an
  `import-credential` pattern with a colon, were a relative path and a
  literal pattern; they now read as the new forms.
- A run that slinit itself judged failed (watchdog, health check,
  managed-oom, stop timeout) stays failed whatever the process then
  exits with. `tty-vhangup` also hangs the terminal up after each stop.
- slinitctl: an option a command does not take is a usage error (exit
  2) instead of a service name or nothing; `enable`, `disable`,
  `reload`, `unload`, `trigger`, `signal`, `reset-failed` and `show`
  act on every name given and exit 1 when one fails; `list NAME`
  filters; `list-unit-files --no-legend` drops the header and count;
  `status` prints `Reason:` and `Since:` lines and no `Exit: -1`; `run
  --setenv NAME` passes the caller's value.
- slinit-logind: with polkitd running, a call polkitd fails on or
  refuses is refused (also for an action it does not know, so install
  the shipped policy file); a `handle-*` lock of a background session
  no longer holds the keys and the lid back; a lid closed during the
  holdoff acts when it ends; a text console reads idle after
  `IdleActionSec=` rather than five minutes, and an ssh session can be
  idle; `UserRemoved` comes `UserStopDelaySec=` after the last logout
  and a lingering user stays listed; a second `TakeDevice` of a held
  device is `DeviceIsTaken`; five errors carry sd-bus's names;
  `Session.Audit` is the real audit session; the `SleepOperation`
  property is the configured list; an empty `Inhibit` what and a wall
  message with control characters are refused.
- `slinit-inhibit --list` sorts its rows and escapes control
  characters.

### Added
- **`slinit-inhibit --list` filters by `--what`, `--who`, `--why` and
  `--mode`**, as `systemd-inhibit --list` does: every word of `--what`
  in the lock's what, `--who` and `--mode` equal, `--why` a shell
  pattern with case ignored; in the table and in `--json` alike.
- **slinit-logind serves `io.systemd.Shutdown` and `io.systemd.service`
  over Varlink**, beside `io.systemd.Login`, on the same socket:
  `PowerOff`, `Reboot`, `Halt`, `KExec` and `SoftReboot`, decided by the
  function the D-Bus `*WithFlags` calls use (inhibitors, polkit actions,
  polkitd failure), with systemd's `BlockedByInhibitor` (who, why) and
  `AlreadyInProgress` errors; and `Ping` and `GetEnvironment` (root's).
  The shutdown methods are root's only: polkitd is asked about bus
  names, and a Varlink peer has none. `SetLogLevel`, `GetLogLevel` and
  `Reload` answer `MethodNotImplemented`. As systemd's socket unit does,
  `/run/systemd/io.systemd.Shutdown` is a symlink to the socket (made
  only where nothing else is, removed on exit only if still ours); its
  `/run/varlink/registry` links are not made.
- **Shell completions for the companion tools** (since 4.15.0): bash, zsh
  and fish files in `completions/` for `slinit-journalctl`,
  `slinit-loginctl`, `slinit-inhibit`, `slinit-check`, `slinit-hostnamectl`,
  `slinit-timedatectl`, `slinit-localectl`, `slinit-coredumpctl`,
  `slinit-delta`, `slinit-monitor`, `slinit-cgtop`, `slinit-machinectl`,
  `slinit-nspawn`, `slinit-supports`, the four `*-convert` tools and
  `slinit-systemd-convert`, `rc-service`, `rc-update` and `rc-status`.
  They complete verbs and options, service names (`rc-service`,
  `rc-update add`/`del`, `slinit-check`, `slinit-journalctl -u`) from
  `slinitctl list`, and session, user and seat ids for `slinit-loginctl`
  from its own `list-*` verbs, each bounded to two seconds and silent when
  the daemon is not there. `journalctl`, `loginctl`, `hostnamectl` and
  `localectl`, the names the docs say they are installed under, are
  registered too. The files are made from each tool's `--help` text (or,
  for the Go `flag` programs, the flags its source registers) by
  `internal/completion`, and each tool's test fails when a file is not what
  that produces: run `UPDATE_COMPLETIONS=1 go test ./cmd/TOOL` after adding
  an option or a verb.

- **`slinitctl COMMAND --help`** (and `-h`) prints the command's
  synopsis, what it does and its own options, and exits 0. It used to
  look for a service called `--help` and exit 1. The options come from
  the command table the completions are made from, so the bash, zsh and
  fish completions now offer each command's options after it (only
  `signal`'s `-l` was offered before), the global `-w`/`--wait` and
  `--dinit-compat`, and a service name after `reset-failed` and
  `rusage`. `slinitctl --help` lists `--dinit-compat` and `analyze`,
  which it left out.

- **`slinitctl status` says why a stopped service stopped, and since
  when.** `list --failed` showed `failer (exec-failed)`, but `status
  failer` only State, Target, Type and `Exit: -1`. A service that did
  not stop normally now has a line such as `Reason:  could not be run:
  executing command failed with ENOENT (no such file or directory)` or
  `Reason:  failed to start: exited with status 1`, and every service
  a `Since:` line with the time it entered its state and how long ago.
  `Exit: -1`, the wire's "no exit status" (running, killed by a signal,
  or never run), is no longer printed; a non-zero exit status still is.
  The reason and timestamps were already on the control protocol (the
  v6 status and `show`); status costs one more round trip for a service
  it asked no `show` keys of before, 18 to 81 microseconds of a 1.4 ms
  median in three runs of 200, within the run-to-run spread.

- **`slinitctl stop` names the services it stopped with the one asked
  for.** `stop db` took down web, which depends on db, and printed only
  `Service 'db' stopped.`; web being down was found later. A line
  `Also stopped: web` now follows, listing the services that were
  running and depended on it directly or through another (a
  `waits-for` dependent keeps running and is not listed). It is not
  printed with `--no-wait`, which does not wait for the outcome, or
  `--quiet`; the first line is unchanged. It is read with the
  dependents and status queries the protocol already has: one round
  trip more for a service nothing depends on.

- **`slinitctl list --json` and `status --json`**, so a script need not
  parse the aligned text, which STABILITY.md tells it not to rely on.
  `--json=pretty|short|off` and `-j`, spelled as in slinit-loginctl and
  slinit-hostnamectl; one JSON array per invocation, an object per
  service with lower-case keys, `state` in is-active's words
  (`active`, `failed`, ...), `since` in RFC 3339 UTC, and a key with no
  value left out rather than `null`. status's text and JSON are made
  from the same fields, so they cannot disagree. STABILITY.md now
  promises the keys as it does `show`'s. `show` keeps its `Key=Value`
  output: its keys are systemd's CamelCase, and a second, lower-case
  spelling of them was not made.

- **`slinitctl analyze calendar EXPR...` and `analyze timespan SPAN...`**,
  as systemd-analyze's, so a start-on-calendar expression or a unit's
  time span can be checked before it goes into a file: the normalized
  form, the next elapses (`--iterations N`, `--base-time TIME`), how far
  off. They use the parsers the daemon uses (`service.ParseCalendar`,
  `config.SystemdTimespan`), not a second one, and exit 2 with the
  parser's message on an expression it refuses. No daemon needed.

- **`slinitctl analyze security [NAME...]`**, as `systemd-analyze
  security`, from the descriptions on disk (native or systemd unit, with
  conf.d overlays; no daemon): systemd's 81 checks, weights, arithmetic
  and levels, each mapped to the slinit settings that satisfy it and
  credited only for what slinit enforces, so a score reads like
  systemd's. With no name, one line per service; `--json`, and
  `--threshold N` (systemd's tenths) to fail a build on an exposed
  service. The scoring is a pure package, `pkg/secscore`. slinitctl(8)
  says where the numbers stop being comparable (systemd 257 credits
  PrivateMounts= and KeyringMode= by default; slinit does not).
  `analyze verify` points to slinit-check and exits 2.

- **slinit-check reports every bad line of a description**, not only
  the first: `restart = maybe` and `stop-timeout = abc` in one file were
  one ERROR and "1 error(s) issued", and the second showed up only once
  the first was fixed. Each is its own ERROR with its line, includes and
  conf.d overlays too. The daemon's loader still stops at the first,
  with the same message; the loader collects the rest only for
  slinit-check (`DirLoader.ReportAllParseErrors`).

- **`slinitctl status -n/--lines N`**: how many log lines status shows
  (10 before, still the default; 0 for none, which also skips asking for
  them). A process, bgprocess or scripted service that keeps no log
  status can read now has a `Log:` line saying so, as catlog does,
  instead of nothing: no protocol change, it is catlog's existing NAK.

- **`capability-bounding-set = none`: an empty bounding set.** There was
  no way to say it: `none` was an unknown capability and an empty value
  is the directive left out, which drops nothing. So a systemd unit with
  an empty `CapabilityBoundingSet=` (systemd: drop every capability) was
  refused, rather than run with every capability — 9 of the 328 units
  on an AlmaLinux 10 host, among them `chrony-wait`, `systemd-localed`,
  `upower` and five `sssd-*` responders. The converter now writes
  `capability-bounding-set = none` and the unit loads. The empty set
  reaches `slinit-runner` as a flag of its own, `--bounding-set-empty`,
  never as an empty keep-list, so a missing flag cannot drop everything
  and an empty list cannot keep everything; the runner refuses it
  beside `--bounding-cap`. An ambient capability outside the set fails
  the start, as it already did for a keep-list that left it out, and as
  under systemd.

- **`restrict-namespaces` takes a list of namespace types**, systemd's
  `RestrictNamespaces=net ipc` (allowed) and `~user mnt` (refused).
  It was yes or no, so the converter turned any list into `yes` with a
  WARN ("stricter than the unit asks"), refusing even the type the unit
  needs: on an AlmaLinux 10 host `rsyslog` and `systemd-sysupdate` allow
  `net`, and `colord` refuses every type but `time`. The filter follows systemd's `seccomp_restrict_namespaces` rule
  for rule: a type not allowed is refused to `unshare`, `clone` (its
  second argument on s390) and `setns`; `setns` with nstype 0 is
  refused; `clone3` is ENOSYS; unless `mnt` is allowed the other ways to
  a mount namespace are refused. The converter folds a unit's lines as
  systemd does, and no longer warns. The runner gets the allowed types
  as `--restrict-namespaces-allow`; without it none is allowed, so a
  lost value makes the filter stricter, never laxer. `restrict-namespaces
  = yes` now refuses `setns` whatever its nstype, as systemd does, where
  it refused only a namespace flag or 0 (anything else the kernel
  rejects with EINVAL anyway). `slinitctl show` prints
  `RestrictNamespaces=` as systemd does: `no`, `yes` when no type is
  allowed, or the allowed types (`cgroup net`); the key is unchanged,
  its value for a list is the new form.

- **`namespace-net` brings the namespace's loopback up.** A new network
  namespace starts with `lo` down, and slinit left it so: a service with
  `namespace-net` (`PrivateNetwork=yes`) could not reach itself on
  127.0.0.1 or ::1, where under systemd it can. `slinit-runner` now
  brings `lo` up (`--loopback-up`) before the credential drop and the
  seccomp filters; like systemd's `loopback_setup` it logs a failure
  and starts the service anyway. A joined namespace
  (`network-namespace-path`) is left as it is, as systemd leaves it.
  The converter's NOTE ("unlike systemd, slinit leaves the namespace's
  loopback interface down") is gone. A service with `namespace-net` now
  goes through the runner; without one it starts with `lo` down and a
  message on the console.

- **The converter folds several `ExecStopPost=` lines into the one
  `finish-command`.** Only the first line was kept, the rest dropped with
  a warning (nfs-server). They now run in turn from one shell, each only
  if the one before succeeded unless it has `-`, as the `ExecStartPre=`
  lines are folded.

- **`import-credential` renames what it imports, and the converter
  carries `ImportCredential=GLOB:NEWNAME`.** A pattern could only import
  credentials under the names they had, so a unit renaming them
  (console-getty) was converted without the rename and warned. `GLOB:NEW`
  now names a match `NEW` followed by what the glob matched past its fixed
  part, as systemd's `load_credential_glob` does; a renamed name that is
  no credential name is skipped, and the first of a name wins.
  Compat: a pattern with a colon in it used to be matched whole, so it
  could import only a file with a colon in its name, which systemd allows
  no credential. Such a value now renames; one that is no rename
  (`x?:y`, `a[b]:c`, a bad new name) is warned about and left out, as it
  matched nothing before, and the service still loads.

- **`start-on-path-make-directory` creates the watched directories, and
  the converter carries `MakeDirectory=` and `DirectoryMode=`.** A path
  unit's `MakeDirectory=` was reported as not carried and the directory
  had to come from a `tmpfiles.d` line (systemd-ask-password-*). Every
  `start-on-path-changed`, `-modified` and `start-on-directory-not-empty`
  path is now created, parents included, before it is watched, with the
  mode (`yes` is 0755, as systemd's default); `start-on-path-exists`
  paths are left alone, as in `path_spec_mkdir`. Directories are made
  one component at a time under `internal/safepath`'s rule, so a
  symlink a service's user planted on the path does not have root make
  directories in its target.

- **`env-file` can name several files, and the converter carries every
  `EnvironmentFile=`.** A service read one env-file, and a second
  `env-file` line replaced the first. `env-file +=` now adds a file after
  the ones named so far; they are read in order, a later one overriding
  an earlier, and one that cannot be read is logged and skipped, as the
  only file always was. `env-file =` still replaces, so no existing file
  changes meaning. `slinit-systemd-convert` kept the last `EnvironmentFile=`
  of a unit and warned about the others (rpcbind lists three); it now
  writes `env-file =` and `env-file +=` lines, in the unit's order, and the
  warning is gone. `slinit-check` tests every file.

- **A timer's several `OnCalendar=` lines, `OnActiveSec=` and
  `OnUnitInactiveSec=` are carried.** `start-on-calendar` took one
  expression, so a `.timer` with several kept the first and warned about
  the rest; `OnActiveSec=` and `OnUnitInactiveSec=` were reported and
  left out, since slinit's timers counted only from the boot and from the
  service's last start. `start-on-calendar +=` now adds an expression
  (`=` still replaces them all), and the service starts at the earliest
  next time of any, as systemd does. `start-on-active-sec` starts it once,
  that long after the service was loaded, not again on a reload;
  `start-on-unit-inactive-sec` starts it that long after it last stopped,
  again and again (a scripted job counts from when its command last
  finished, as every other timer runs a finished job again; a process
  from its stop), at least a second as `start-on-unit-active-sec`
  is. A timer on a `RemainAfterExit=yes` oneshot is warned about, since
  slinit runs a finished job again at every elapse and systemd does not
  start a unit still active. `slinit-systemd-convert` and the loader's `.timer` reading carry
  all three, and `slinitctl list-timers` and `show` list them. One
  `OnCalendar=` slinit cannot read is now left out alone, where all were.

- **`socket-listen` opens abstract, datagram and sequenced-packet Unix
  sockets and FIFOs, and the converter carries them.** A path was a Unix
  stream socket and nothing else, so a socket unit's
  `ListenStream=@name` (rpcbind, mariadb, multipathd, iscsid on a stock
  host), `ListenDatagram=/path` (systemd-journald),
  `ListenSequentialPacket=` (udevd) and `ListenFIFO=` (dm-event,
  cloud-init, initctl) were left out with a warning, and the daemon was
  started without the socket it expects as `LISTEN_FDS`. Four forms are
  added, a path alone meaning what it always did: `unix:@name`,
  `unixgram:` and `unixpacket:` with a path or `@name`, and `fifo:path`.
  A FIFO is made with the socket mode, opened read-write and non-blocking
  without following a symlink and refused unless it is a FIFO, as
  systemd's `fifo_address_create` does, and kept when the service stops.
  A FIFO already there is used only if it has the owner and mode a new
  one would have (the process's own uid and gid, or `socket-uid` and
  `socket-gid`), as that function checks, so one pre-created in a
  directory a user can write is refused, not chowned; it is the one
  difference that systemd would refuse its own FIFO at a restart under
  `SocketUser=`.
  An abstract socket has no mode or owner, which the manual page says,
  so `socket-permissions`, `socket-uid` and `socket-gid` do nothing for
  it and any local user in the network namespace can connect (systemd
  is the same, and silent): loading a service where one of them is set
  and would have kept other users out warns, naming the abstract
  listeners when there are others they apply to, and `slinit-check`
  shows it; what is opened is unchanged.
  `socket-accept` refuses `unixgram:` and `fifo:`, as it did `udp:`.
  `ListenNetlink=` and `ListenSpecial=` are carried too (next entry).
  `slinitctl list-sockets` names the new kinds. Compat: a `socket-listen`
  value starting `unix:`, `unixgram:`, `unixpacket:` or `fifo:` was a
  relative path before, bound relative to slinit's working directory
  (`/` for an init) under a directory named so, which nothing is known to
  have used; it now reads as the form, and `unix:` with a path is a load
  error that says to use `@name` or a plain path. `slinit-check` still
  checks the directory of a path holding a colon. `fifo:` takes an
  absolute path only, as `special:` does: a relative one is a load error
  rather than a FIFO in slinit's working directory (systemd ignores a
  relative `ListenFIFO=`, and the converter leaves one out with a
  warning).
- **`slinit-inhibit --list --json=pretty|short|off`**, as
  `systemd-inhibit --json`: the locks as a JSON array keyed by the column
  names, uid and pid as numbers, no legend; no locks print nothing, as
  there. The flag is spelled as in slinit-loginctl and the other tools.
  **`slinit-loginctl list`** is elogind's shorthand for `list-sessions`.

- **`success-exit-status`** (since 4.15.0): exit codes and signals that
  count as a clean exit, as exit code 0 does — systemd's
  `SuccessExitStatus=`. A listed exit is clean wherever slinit asks:
  `restart = on-failure` does not restart after it and `on-success` does;
  `failure-action` and `on-failure` do not fire, `success-action` and
  `on-success` do; `chain-to` follows it; `is-failed` says no (through the
  status flag that already existed, so the protocol is unchanged); a
  scripted start that ends with it has started, and a bgprocess launcher
  has launched. As in systemd it covers `pre-start-command`,
  `post-start-command`, `stop-command`, `finish-command` and
  `reload-command` too. `normal-exit` keeps its meaning — it only keeps a
  service from restarting — and `slinit-systemd-convert` now maps
  `SuccessExitStatus=` here instead of folding it into `normal-exit` with
  a note that the exit still counted as a failure. `slinitctl show`
  prints the lists as `SuccessExitCodes=` and `SuccessExitSignals=`.
  Compat: a systemd unit loaded directly (not converted first) with
  `SuccessExitStatus=` changes on upgrade, since the line now means what
  it means under systemd: after a listed exit, `Restart=always` or
  `on-success` restarts the service where it did not, `failure-action`
  no longer fires and `success-action` does, `OnFailure=` units are not
  started and `OnSuccess=` units are, and `is-failed` says no. A
  converted file keeps its `normal-exit` line and is unchanged.

- **A session's `Audit` is its leader's kernel audit session** on
  D-Bus, as `AUDIT=` in `/run/systemd/sessions/ID` and as `Audit` in the
  Varlink runtime; it was always 0. Read once from
  `/proc/LEADER/sessionid` at creation, as systemd does; 0 for none
  (4294967295), for anything but a plain number, and inside a
  container. Session ids stay `c<N>`. Compat: readers of `Session.Audit`
  and of `AUDIT=` now see the real id; none is still 0 on D-Bus, where
  systemd sends 4294967295.

- **`slinit-journalctl FIELD=VALUE`** (since 4.15.0): journalctl's
  matches. `_PID=1234`, `_UID=1000`, `_COMM=sshd`, `PRIORITY=3`,
  `_TRANSPORT=kernel`, `SYSLOG_IDENTIFIER=x` or any field an entry carries;
  matches on different fields AND, on the same field OR, a `+` between
  them ORs the groups, and all of it ANDs with `-u`, `-p`, `-g`, `-S` and
  the other filters. An absolute path to an executable matches its
  `_EXE=`, to a script its `_COMM=` and its interpreter's `_EXE=`; a
  device node is refused, as the journal records no `_KERNEL_DEVICE=`.
  The field names and values are those `-o export` prints, from the same
  accessor (`PRIORITY=3`, not `err`), so a match finds what `grep` finds
  in export; a field the journal does not record (`_SYSTEMD_UNIT`,
  `_SYSTEMD_SESSION`) matches nothing, as in journalctl, and a malformed
  match is a usage error. They used to be refused as unknown arguments.
  The live query carries them to PID 1 under a new `matches` key of its
  JSON request, bounded there (256 terms, the journal's own name and
  value lengths); an older PID 1 ignores the key, so with matches the
  client sends `limit` 0, filters again and keeps the last `-n` itself,
  and sends the `-n` as `match_limit` too, which a 4.15.0 PID 1 applies
  after the matches, so only N entries cross the socket. `--file`,
  `--directory`, `-F` and `-f` apply them too.

- **`slinit-loginctl user-status -n N`** (since 4.15.0) ends with the
  user's last N journal lines, as loginctl's does; `-n` used to be accepted
  and ignored. They are the system journal's lines whose `_UID` is the
  user's, since the user logged in (`slinit-journalctl --system -n N
  --since LOGIN _UID=UID`): slinit's journal records no slice, unit or
  session per entry, so loginctl's selection by the user's slice is not
  available, and `session-status -n` still shows none, as `seat-status`
  does in loginctl. Without `-n` nothing changes: loginctl shows 10 lines
  by default, slinit-loginctl none, so a script reading today's output
  does not get extra lines. Root's own lines cannot be selected (a uid of 0
  is not recorded), and only root may query the system journal.
- **`socket-listen` opens netlink sockets and special files, and the
  converter carries them** (since 4.15.0). `ListenNetlink=` (udevd's
  `kobject-uevent 1`) and `ListenSpecial=` (systemd-rfkill's
  `/dev/rfkill`) were left out with a warning, so the daemon was started
  without the descriptor it expects as `LISTEN_FDS`. `netlink:FAMILY
  [GROUP]` opens a raw netlink socket of one of systemd's family names
  (or a number) bound to the multicast group, with `SO_REUSEADDR` and the
  socket options as systemd applies them (`socket-pass-packet-info` is
  `NETLINK_PKTINFO` there). `special:PATH` opens a regular file or
  character device read-only, `special-rw:PATH` read-write (what
  `Writable=yes` asks), non-blocking and without following a symlink in
  the last component, refused unless the descriptor opened is one of the
  two kinds, as systemd's `special_address_create` checks; a relative
  path, or one with a `..` component, is a load error. The converter
  simplifies `ListenSpecial=` and `ListenFIFO=` paths as systemd's
  `path_simplify_and_warn` does and leaves out one with `..` with a
  warning (a `ListenFIFO=/run/f/` was carried with its slash, and failed
  to open); a native `fifo:` with `..` still loads, and `slinit-check`
  warns about it. Neither accepts, so `socket-accept` refuses them.
  Under `socket-activation = on-demand` a regular file, always readable,
  launches the process once and is not watched while it runs, as systemd
  stops watching a socket while its service runs; when the launch limit is
  reached with processes that exited 0 without reading it, the service
  fails, as systemd's socket does (trigger-limit-hit), rather than being
  launched 10 times a second for ever. Compat: a
  `socket-listen` starting `netlink:`, `special:` or `special-rw:` was a
  relative Unix socket path before, which nothing is known to have used.
  `slinitctl list-sockets` names the kinds Netlink and Special; `slinitctl
  show` lists a netlink listener in `SocketPaths=` as
  `netlink:FAMILY:GROUP`, one word like every other listener.
- **`soft-reboot` and `kexec` as `failure-action`, `success-action`,
  `start-limit-action` and `job-timeout-action` values** (since 4.15.0).
  They ask for what `slinitctl shutdown softreboot` and `slinitctl
  shutdown kexec` ask for, through the same path the `reboot` action
  takes, so a soft-reboot keeps its snapshot of service intents and a
  kexec with no kernel loaded reboots, as the verbs do. The converter
  used to warn that slinit had no such action and drop `SuccessAction=`
  (systemd-soft-reboot.service, systemd-kexec.service) and
  `FailureAction=`/`StartLimitAction=`/`JobTimeoutAction=`, or, in the
  `[Service]` section, write a full reboot; it now writes the action, and
  `soft-reboot-force` and `kexec-force` become the orderly action with
  the note `reboot-force` always had, since slinit's actions all stop the
  services first. A user instance leaves the two out with a warning at
  load, as systemd's user manager ignores every action but exit. No
  existing value changes meaning.
- **`slinit-systemd-convert` converts an `Accept=yes` socket with its
  template** (since 4.15.0). Given `foo@.service` or `foo.socket` (or
  both) where `foo.socket` has `Accept=yes` and the template is in the
  unit directories, beside it or among the inputs, it writes the service
  `foo` the loader already made of that pair: the template's command
  under `socket-accept` on the socket's listeners, with
  `MaxConnections=`/`MaxConnectionsPerSource=`. A template used to be
  refused ("instantiate first") and a socket ("only .service"), so
  `sshd.socket` + `sshd@.service` (`sshd -i` on stdin and stdout) could
  not be converted at all. Where there is a `foo.service` (installed and
  not masked, or converted in the same run) it is the service `foo`, as
  in systemd and the loader: it keeps the name and its warning, and the
  socket or template given is refused as before, with a note naming it,
  rather than written over `foo`. A template without
  `StandardInput=socket` is now warned about, here and when the loader
  reads the pair: systemd also passes the connection as fd 3
  (`LISTEN_FDS=1`), and `slinit-inetd` only on stdio.


- **`slinitctl show` prints the keys systemctl's scripts read.**
  `show -p ActiveState --value X` printed nothing and exited 0, so a
  script ported from systemctl compared an empty string and went on. The
  keys now come last, after every key show had, so no existing line
  moves: `NRestarts` (from the daemon), then `ActiveState`, `SubState`,
  `LoadState`, `Result`, `MainPID`, `ExecMainCode`, `ExecMainStatus`,
  `UnitFileState` and `Names`, in systemd's vocabulary. `ActiveState` is
  the word `is-active` prints, from the same function, so the two cannot
  disagree; `SubState` is `running`, `exited`, `start`, `stop`, `failed`
  or `dead` as systemd's service states map onto slinit's; `Result` is
  `success`, `exit-code`, `signal`, `core-dump`, `timeout`, `resources`,
  `dependency` or `protocol`; `UnitFileState` is `is-enabled`'s word. All
  but `NRestarts` are worked out by slinitctl from the status replies the
  protocol already has, so no protocol change; a `show -p` of slinit's own
  keys asks nothing more than before. With several names, `show` shows
  each, a blank line between them, as systemctl.

- **systemctl's list filters.** `list` (`list-units`) takes PATTERN
  operands (shell globs on the name; `NAME.service` matches `NAME`),
  `--state=STATE[,...]` over the same `ActiveState`/`SubState`/`LoadState`
  words, and `-t`/`--type`: `service` lists every service, other unit
  types none (exit 0), a load state is a state, anything else a usage
  error; they also apply to `--json`. `-t help` and `--state=help` print
  the words each takes, one per line, as systemctl's do; `-t` or
  `--state` with no value is a usage error. `list-unit-files` takes
  PATTERN, `--state=` over its STATE column, `-t`, and `--legend=BOOL`.
  `list-timers`, `list-sockets` and `list-paths` take PATTERN. Compat:
  `list --state=`/`--type=`, and every option of these on
  `list-unit-files`, were refused (exit 2) and now filter. The patterns
  were accepted and ignored: `list NAME`, a name where a pattern now is,
  printed every service and now prints the ones that match, nothing
  when none does (still exit 0); the same for `list-timers`,
  `list-sockets` and `list-paths`.

- **systemctl's `enable --now` and `disable --now`**, refused before:
  enable or disable, then start (stop) the service if it is not already
  started (stopped). slinit's `enable` starts the service already when
  the service it is enabled from is up and it was not enabled before;
  `--now` also covers the other cases, as systemctl's does. Offline
  (`-o`), `--now` is refused: there is no daemon to start anything.

- **`slinitctl reset-failed` with no service** clears every service, as
  systemctl's does (`--all`); it was a usage error.

- **systemctl's `check`, `condreload`, `reload-or-try-restart` and
  `help`.** `check` is `is-active`, the other two
  `try-reload-or-restart`, as systemctl maps them; `help` prints the
  command list, `help COMMAND` the command's help. `help NAME` is
  systemctl's way to show a unit's documentation; a name that is not a
  command is a usage error.

- **systemd-run's short forms for `slinitctl run`**: `-u` (`--unit`),
  `-E` (`--setenv`), `-G` (`--collect`), `-q`/`--quiet`, and
  `--service-type=`: `simple` and `exec` are a process service, `oneshot`
  a scripted one; `forking`, `notify`, `notify-reload`, `dbus` and `idle`
  are refused with the reason. `-r`/`--remain-after-exit` is taken with
  `oneshot` only, where a scripted service already stays started. `run
  --help` and slinitctl(8) say where `--wait` and `--collect` differ from
  systemd-run's. `-E NAME` and `--setenv NAME`, a name with no `=`, pass
  the caller's value of NAME, the empty string when the caller has none,
  as systemd-run's do; `-E` does not take `--` or an option as the name.
  Compat: `--setenv NAME` used to write a line the env-file reader
  skips, so the service did not get NAME at all; it now gets the
  caller's value, or NAME set to the empty string.

- **`slinitctl kill --kill-whom all`** and `--kill-who all`, the value
  as its own argument; `main` and `control` are still refused, now
  saying why (`signal` reaches the process group, or the main process
  alone with `options = signal-process-only`).

- **`reload --help` says what slinit's reload is**: it re-reads the
  description, and tells the process nothing; systemctl's reload is
  `reload-signal` (or `reload-or-restart`) here. Nothing changes at run
  time.

### Changed
- **A systemd unit with resource-control directives gets a cgroup of
  its own.** `MemoryMax=`, `CPUWeight=`, `TasksMax=`, `IOWeight=` and
  the other directives that write a cgroup value, in a unit without
  `Slice=`, now bring `slice = system.slice` (`app.slice` with
  `slinit-systemd-convert -user`), where systemd puts such a service,
  in the converter's output and in a unit loaded directly. Before, the
  converter warned, and the values went to the daemon's shared
  `--cgroup-path`, where a `MemoryMax=` meant for one service capped
  every service without a cgroup of its own together, or, without
  `--cgroup-path`, nowhere. A `ManagedOOM*=kill` beside them is now kept
  on that cgroup rather than dropped. Native service files are
  unchanged: a cgroup of their own would change more than the limit
  (what a control-group kill, `slinitctl freeze` or `delegate` reaches),
  so the loader and `slinit-check` now warn about a `cgroup-*` or
  `startup-*` value in one with neither `slice` nor `cgroup`, saying
  where it goes. Compat: a directly loaded unit with such a directive
  now runs in `/sys/fs/cgroup/system.slice/<name>` (created at start;
  where the cgroup file system is not writable, as in many containers,
  the start goes on without it, as for any `slice`), so its limit
  applies to it alone, and everything that needs a cgroup of the
  service's own now works for it: `KillMode=control-group` and
  `slinitctl freeze` act on that cgroup, `KillMode=mixed` ends with a
  SIGKILL to everything left in it, `OOMPolicy=` watches it for OOM
  kills, `ExitType=cgroup` waits for it to empty, `MemoryPressureWatch=`
  (and the CPU and IO ones) watch its pressure files, and `Delegate=yes`
  really delegates it, chowned to the `run-as` user (with none of its
  own, all of these did nothing). A delegation that cannot be made on
  such an added cgroup (a read-only cgroup file system) is warned about
  and the service starts without it, as it did before, and is treated
  as not delegated until its next start (guess-main-pid looks in the
  cgroup itself, not a `DelegateSubgroup=` never made; `slinitctl show`
  says `Delegate=no (skipped at start...)`); with a `Slice=`
  of the unit's own, or a native `slice`/`cgroup`, it fails the start
  as it always has. It is no longer in the `--cgroup-path` cgroup with
  the other services. Units without such directives are not moved. In
  a user instance the warning suggests `slice = app.slice`; in one
  without a delegated cgroup, where no slice can be made, a service with
  resource values (its own `slice`, the one the mapping added, or none)
  is reported once at load as having no cgroup of its own, instead of
  falling back to the instance's cgroup in silence.
- **slinit-systemd-convert applies `protect-system = strict` for
  `DynamicUser=yes`**, forced over the unit's own `ProtectSystem=` as
  systemd's `unit_patch_contexts` forces it, with the rest of the
  sandbox `DynamicUser=` implies (`remove-ipc`, `restrict-suidsgid`,
  no-new-privs, `private-tmp`, `protect-home = read-only`), which it
  already applied. It was left out with a WARN saying `protect-system =
  strict` would leave the service no write access to its state-, cache-
  and logs-directory; that has not been so since 4.6.0, which made them
  writable under every level, so the WARN was wrong, and wrong twice
  over for a unit that sets `ProtectSystem=strict` itself (chrony-wait,
  cockpit), which got the line and the WARN. Not with `RootDirectory=`,
  where slinit refuses the sandbox; the WARN there now names it.
  Compat: a converted or directly loaded `DynamicUser=yes` unit now runs
  with `/` read-only but for its own runtime, state, cache and logs
  directories, its `ReadWritePaths=` and the API file systems, as under
  systemd; one that wrote anywhere else its transient UID could (a
  world-writable directory outside `/tmp`) now gets `EROFS` there.
- **`slinit-inhibit --list` sorts its rows** by uid, then who, what and
  why, as `systemd-inhibit` sorts them; it printed them in the order
  logind sent them. The columns, the count, `--json`'s keys and the
  exit status are unchanged; a script that relied on the line order
  sees another one.
- **An option a slinitctl command does not take is a usage error.**
  After the command, an argument that starts with `-` and is not one of
  its options was taken as a service name (`status -x web` printed
  web's status, then `service '-x' not found`, exit 1; `status
  --lines=5 web`, before status took `--lines`, ended in `unexpected
  reply: 52`), or ignored (`list --yaml` printed the plain list and
  exited 0). It now stops before the daemon is asked anything, with
  `slinitctl: status: unknown option -x (see slinitctl status --help)`
  and exit 2. `--` ends the options, so a
  service whose name starts with `-` is still reachable (`slinitctl stop
  -- -odd`); a lone `-` (`activate-profile -`) is an argument as before.
  Every option the commands took keeps working where it worked,
  including the lifecycle flags after `start`/`stop`/`restart`/`wake`/
  `release` and `-q`/`--no-block` after the systemctl verbs, which the
  lifecycle verbs now take too (`start -q x`, `stop --no-block x` were
  refused as service names), as the restarting systemctl verbs take
  `--no-wait`, `--pin` and `--force`. After `--` nothing is taken for a
  flag: `stop -- --pin` stops a service called `--pin`.
  systemctl's options that only shape its output are accepted and do
  nothing: `--no-pager`, `--no-legend`, `--plain`, `--no-ask-password`,
  `-l`/`--full` where the command has no such option, `-a`/`--all` after
  the listing commands, and `--system` unless the instance is a user's.
  **Compat:** these used to exit 0 and exit 2 now, because they choose
  what systemctl acts on and slinitctl cannot honour them: `list`
  (`list-units`) with `--user`, or a `--type=` naming no systemd unit
  type (`--type=` and `--state=` themselves now filter the list, see
  Added), and any other option that a command
  which took no options ignored (`list`, `reload-all`, `start-all`,
  `service-dirs`, `list-profiles` and the like). Drop the option, or
  for `--user` put it before the command.

- **slinit-logind: `SleepOperation=` and the `sleep`, `kexec` and
  `soft-reboot` handler actions** (systemd 256's). `SleepOperation=` in
  logind.conf lists the sleeps the `sleep` action and `Manager.Sleep`
  may perform; they are tried in systemd's fixed order
  (suspend-then-hibernate, hybrid-sleep, suspend, hibernate) and the
  first that sleep.conf allows and the machine supports is performed, as
  that method, its authorization included. `Sleep` always suspended
  before, whatever was configured. The default is `suspend`, not
  systemd's `suspend-then-hibernate suspend hibernate`, so `Sleep` does
  what it did. `HandleLidSwitch=` and the other handlers accept `sleep`,
  `kexec` and `soft-reboot`, which they reported as unknown and treated
  as `ignore`; `factory-reset` still is. Compat: the `SleepOperation`
  property reports the configured list, as systemd's does, where it
  listed what `/sys/power/state` offered (`suspend hibernate` on most
  machines, `suspend` now by default); `Sleep` on a machine that cannot
  suspend is `SleepVerbNotSupported` before authorization, as in
  systemd.

- **slinit-logind: `KEY_POWER2` is a power key**, handled by
  `HandlePowerKey=` and `HandlePowerKeyLongPress=` as in systemd-logind.
  It did nothing before.

- **slinit-logind: inhibitor and lid properties emit
  `PropertiesChanged`.** `BlockInhibited`, `BlockWeakInhibited`,
  `DelayInhibited` and `NCurrentInhibitors` are signalled as a lock is
  taken or let go, and `LidClosed` as the lid moves while the button
  watcher runs (a lid action is configured). They were declared as
  changing without notice, so a client had to poll them. `LidClosed`
  keeps that annotation, since with no lid action nothing watches the
  lid; while the watcher runs it reports what the lid switch said.

- **`kill-mode = process` signals the main process alone, and `mixed`
  sends the stop signal to it alone**, as `slinit-service(5)` said they
  did and as systemd's `KillMode=` does (`unit_kill_context`). `process`
  was slinit's default under another name: the stop signal, the final
  kill and a sweep after the main process exited all reached its process
  group. Written out, it now reaches the main process alone, at every
  step, and leaves the rest of the group running; `mixed` sends the stop
  signal (and `SIGHUP`, `SIGCONT`, a start's interrupt and timeout,
  `SIGABRT`) to the main process alone and keeps its final kill to the
  group and the cgroup; `timeout-stop-failure-mode = abort`'s `SIGABRT`,
  which reached the whole cgroup under `mixed`, goes to the main process
  alone too (`kill-all-on-stop` and `control-group` still send it to the
  cgroup). A service without `kill-mode` is unchanged, and
  `slinitctl show` still says `KillMode=process` for it. With either
  value and a cgroup of the service's own, a start that finds processes
  still in it warns, `left-over process PID (COMM) in control group while
  starting`, five at most, as systemd's `unit_warn_leftover_processes`
  does; nothing is killed.
  `slinit-systemd-convert` drops its note that `KillMode=process` signals
  the group, and notes instead that slinit acts on `kill-mode` for
  `type = process` only. Compat: a service with `kill-mode = process`
  whose stop relied on the group getting the signal — a shell script
  that starts its workers in the background — leaves them running now;
  remove the line to get the old behaviour back. That includes systemd
  units loaded directly with `KillMode=process` (sshd, docker,
  containerd and the like): a child still in the main process's group —
  one forked without `setsid` — now survives a stop, and is no longer
  sent the final kill, as under systemd (children that started their
  own session, as sshd's sessions do, were never reached). One with `kill-mode =
  mixed` whose children ended on the stop signal now end at the main
  process's exit, by `SIGKILL`, and with `timeout-stop-failure-mode =
  abort` they no longer get `SIGABRT` (no core dump from each worker);
  they get the final kill after `timeout-abort-sec`.

- **`tty-vhangup` hangs the terminal up after the service too**, each
  time it stops, as systemd's `TTYVHangup=` does (it hangs `TTYPath=` up
  on the way to dead, `exec_context_revert_tty`); before, only before
  the service started. A process the service left holding the terminal
  loses it then rather than at the next start. Best-effort and silent,
  as the first hangup is; without `CAP_SYS_ADMIN` (a user instance),
  which the hangup needs, the tty is not touched after the stop, so
  closing a serial line with output pending cannot hold slinit up. It
  is done before the service is marked stopped, so a restarted getty
  is never hung up by it. `slinit-systemd-convert` no longer notes that
  slinit hangs up before only. Compat: something that kept the terminal
  open after the service stopped, and relied on still having it, gets a
  hangup; leave `tty-vhangup` out to keep it.

### Security
- **A dynamic-user service's files no longer pass to the next service
  that gets its UID.** `dynamic-user = yes` takes a UID from the pool at
  each start and gives it back at stop, and the pool handed out the
  smallest free UID, so the order services started in decided who got
  which. The state, cache, logs and runtime directories stay, and only
  the directory itself was re-owned at start (its contents were not): a
  second dynamic service that drew the first one's old UID owned the
  files it had left (a 0600 secret under `/var/lib/NAME` included,
  reachable through the 0755 directory), and the first, started again
  under another UID, could no longer read its own. Now, as systemd does
  (`path_chown_recursive` from `setup_exec_directory`; it keeps the
  directories under a root-only `/var/lib/private`): at stop each of
  these directories becomes root's, 0700, before the UID is released,
  and when one cannot be closed (another running service names it, or
  the change fails) the UID stays reserved for the service instead of
  going back to the pool; at start, when the directory is owned by
  another UID, it is closed for the walk, then what in it belongs to
  the service (the previous owner's, a pool UID's) is re-owned to the
  new UID, by descriptor and without following a symlink, dropping
  setuid/setgid bits and POSIX ACLs, while files of other users are
  left alone; an entry that cannot be re-owned, or a tree over 512
  levels deep, fails the start and leaves the directory closed for the
  next start to walk again. The pool now prefers the UID a service held
  last, then one hashed from its name, so the re-own is the exception.
  Not covered: after a power loss the directories were never closed,
  and until their service starts again another dynamic service may be
  given their UID (systemd's `/var/lib/private` covers this); the
  last-held preference is lost when slinit restarts or re-executes.
  Compat: for an existing dynamic-user service, the files in those
  directories owned by its previous UID or by a pool UID are re-owned
  to its UID at the first start that finds the directory owned by
  another; while the service is stopped its directories are
  `root:<its gid>` mode 0700, so another user or service reading
  `/var/log/NAME` or `/var/lib/NAME` of a stopped dynamic service
  (systemd never allowed it) is refused until it starts again; a
  dynamic service sharing a directory with a running service keeps its
  UID reserved across the stop, and an unloaded service whose directory
  cannot be closed keeps its UID reserved until slinit restarts; a
  dynamic service now usually gets the same UID on every start rather
  than the smallest free one, which means that at the first start after
  the upgrade an existing dynamic service gets a different,
  name-derived UID, and each one re-owns its directories once then,
  walking them in PID 1 before it starts. Static `run-as` services and
  the configuration directory are unchanged.
- **A service's user can no longer steer root's log-file writes with a
  symlink.** PID 1 opened `logfile` (and `stderr-logfile`,
  `alert-file`) with `O_NOFOLLOW` on the last component only, and
  rotation renamed and pruned by path. With `logfile =
  /var/log/foo/sub/out.log` under a directory the service's `run-as`
  user owns (`logs-directory = foo`, or an administrator's
  `/home/alice/logs/...`), that user could make `sub` a symlink to
  `/etc`: root then created `/etc/out.log` (chowned to `logfile-uid`),
  and rotation renamed `/etc/out.log` and deleted `/etc/out.log.<stamp>`
  files. The path is now resolved one component at a time under
  `internal/safepath`'s rule (the one slinit-tmpfiles and checkpath
  use): a link is followed only if root (or a user instance's own
  user) owns it or it is its directory owner's and stays in that
  owner's files; the file is opened, renamed and pruned relative to the
  resolved directory. *Compat:* a log-file path with a symlink owned by
  another non-root user, or an absolute symlink a non-root user owns in
  their own directory (for PID 1), now fails the open with an error
  naming the link and saying what to change, as does a symlink root
  owns inside a non-root user's directory (an administrator's
  `/var/lib/foo/logs -> /srv/foo-logs` with `/var/lib/foo` the
  service user's): with fs.protected_hardlinks off that user can
  hard-link any root-owned symlink into their directory, so its owner
  proves nothing there. Point the directive at the link's target
  (`/srv/foo-logs/...`), or make the link in a directory only root can
  write. So does a directory a second non-root user owns
  inside the first's (bob's inside alice's), and, with
  fs.protected_hardlinks off, a log file with more than one hard link in
  a directory a non-root user owns or that is group- or other-writable
  (`root:foo 0770`, sticky `/tmp`), where that user could have linked
  it to a file they cannot write (a hard link in a directory only root
  can write still opens; checkpath and slinit-tmpfiles refuse every
  hard-linked file), and, likewise with it off, a symlink of root's
  with more than one hard link in a group- or other-writable directory
  (slinit-tmpfiles and checkpath refuse that one too), which that user
  could have hard-linked there from elsewhere; root's links
  (`/var/run -> /run`), plain
  paths in sticky `/tmp`, a root-owned directory inside a service
  user's (a socket directory under its `state-directory`; not one on a
  FUSE filesystem, whose daemon reports any owner it likes, so a
  directory there that says it is root's below a user's is refused), and a
  container PID 1's directories below ones its user namespace shows as
  the overflow uid (65534, an unmapped root filesystem) work as before.
  A symlink the overflow uid owns is not trusted, though: on such a root
  filesystem `/var/run -> ../run` is refused on the way into the
  container's own `/run` (`/var/run/foo.log` fails, `/run/foo.log`
  opens), as the overflow uid also stands for every other unmapped
  user; name the path without the link.
- **A service's user can no longer have root replace another socket
  through a symlink.** For a `socket-listen` path (and `fifo:`,
  `unixgram:`, `unixpacket:` paths and `socket-symlinks` links) PID 1
  ran `MkdirAll` on the directory, removed the old socket by path and
  bound, chmod'ed and chown'ed by path. A `sub` symlink planted in a
  directory the service's user can write let that user make root
  delete a socket of the same name elsewhere (another daemon's, such
  as `/run/dbus/system_bus_socket` for a matching name), bind its own
  there, and set its mode and owner; a FIFO or link could be made in
  any directory. The directory is now resolved and made under the same
  `safepath` rule as log files, the stale socket removed with
  `unlinkat` and the mode and owner set relative to it; `bind(2)` still
  binds the path as named (so `getsockname` is unchanged), and the
  start fails unless the file of that name in the resolved directory is
  the one the socket was bound to: the kernel names that file
  (`NETLINK_SOCK_DIAG`'s unix_diag, by the socket's inode; where that
  is a module, the first query of a boot waits for modprobe); on a kernel
  without `CONFIG_UNIX_DIAG`, or where its device differs from `st_dev`
  (btrfs subvolumes), the file must also be owned by slinit's euid;
  either way it must have a single link. A socket of the same name the
  service's user bound in a directory renamed from under PID 1 is thus
  not taken for root's, and gets no mode or owner. On a refusal the
  listening socket is closed and nothing is unlinked, chmod'ed or
  chown'ed. Accepted residual: a directory on the path swapped for a
  link between the resolution and `bind(2)` leaves a stray root-owned
  socket in the link's target, which slinit cannot remove safely (it
  would have to follow the user's link to reach it) and leaves for the
  administrator; nothing already there is replaced. *Compat:* such a
  link on a socket path now fails the start with an error naming it, as
  for `logfile`; a socket file found with more than one hard link right
  after the bind fails the start.
- **`lock-file` and `special-rw:` no longer follow a service user's
  symlink.** PID 1 opened `lock-file` with `O_CREAT` and a `special:`
  / `special-rw:` path with `O_NOFOLLOW` on the last component only: a
  `sub` symlink planted in a directory a service's user can write had
  root create an empty file of the lock's name anywhere (`/etc/nologin`
  for a lock named `nologin`), or handed the service a read-write
  descriptor root opened to any file. Both are now opened through
  `safepath` as log files are. *Compat:* as for `logfile`.
- **Bash completion no longer runs what a name says.** The scripts in
  `completions/` (slinitctl's and the companion tools') passed service,
  session and user names through `compgen -W`, which expands each word:
  a service named `$(cmd)` or `` `cmd` `` (from a package, or a user's
  own instance when root completes `slinitctl --user`), or an NSS user
  name in loginctl, ran `cmd` as whoever pressed Tab, and the completed
  name went onto the command line unquoted, to run or split when the
  line did. Names are now read a line each, so one with a space is one
  candidate and a glob is not expanded, and inserted shell-quoted
  (`printf %q`; a prefix typed quoted matches too), so the word on the
  line is the name; zsh and fish already quoted it. The socket path given with
  `--socket-path` reaches slinitctl as one word. fish drops a name with
  a tab (it would read the rest as a description) and zsh adds
  slinitctl's service names with `compadd` rather than `_describe`,
  which split them at a colon; neither ran a name before.
- **The left-over process warning escapes the process's name.** A
  process names itself (`PR_SET_NAME`), so the COMM in `left-over process
  PID (COMM)` could carry an escape sequence, a carriage return or a
  newline that PID 1 wrote as is to the console, the ring buffer and
  syslog: a service could rewrite the console or forge a log line. Control
  characters, newline included, are now written as `\xHH`; printable
  text, UTF-8 included, is unchanged.
- **slinit-check and slinit-systemd-convert escape what they quote.**
  slinit-check reports every bad line of a file, line included, and the
  converter's warnings and notes quote the unit's values: an escape
  sequence or a carriage return in a file of doubtful origin acted on
  the terminal of whoever checked or converted it, root's too. Both
  tools now write their reports with control characters as `\xHH`, as
  slinit-journalctl writes a message, also into a pipe or a file; their
  own line breaks, tabs and printable text, UTF-8 included, are
  unchanged. The converted file itself is written as is.
- **PID 1 follows no symlink below the base of a service directory,
  except a root-made link directly in the base for a directory that is
  not the leaf, when it creates, chmods, chowns or removes one.** Creating them followed a
  symlink in any directory only root could write, which a root service's
  own `/var/lib/foo` is, or a root-owned parent several services share:
  with `sub -> /var/cache/victim` there, `state-directory = foo/sub/x`
  had PID 1 chmod an existing `victim/x` to the configured mode, create
  directories at the target and chown them to the service's `run-as`
  user, also for another service naming a path through the link. Only a
  root service (confined by mounts, not by its user) or a root-owned
  shared parent could plant such a link. Removing a runtime directory at
  stop, and every directory `slinitctl clean` removes, went through
  `os.RemoveAll(path)`, which follows a symlink in a parent: a non-root
  `run-as` user with a nested runtime directory three levels deep
  (`runtime-directory = foo foo/a/b`) could point `/run/foo/a` at `/etc`
  and have PID 1 delete `/etc/b`, recursively, at the next stop. Below
  the base (`/run`, `/var/lib`...) every component is now opened with
  `O_NOFOLLOW`, and removal walks the tree by descriptor
  (`unlinkat` relative to the opened parent), never crossing a symlink;
  a symlink inside the tree is removed as a link, as before. A symlink
  in the base itself (`/var/log` on another disk) is still followed,
  and so is one root made directly in the base, for a directory that is
  not the leaf (`ln -s /data/foo /var/lib/foo` with `state-directory =
  foo/bar`), as systemd follows it, provided only root can write the
  base: the directory is then made, and removed, in the link's target.
  Compat: any other symlink below the base of a service directory now
  fails the start, and its removal fails with an error naming the link;
  the leaf itself as a link stays refused, as since 3.10.0.
- **slinit-runner follows no symlink in a service's own directory when
  protect-system keeps it writable, except a root-made link directly in
  the base for a directory that is not the leaf.** The runtime-, state-, cache- and
  logs-directory were passed to the runner as read-write paths and bound
  by path, so a symlink below the base was followed: PID 1 follows one
  in a directory only root can write, which a root service's own
  `/var/lib/foo` is, and with `state-directory = foo/sub/x` a `sub` the
  service had pointed at `/etc` made `/etc/x` writable under
  `protect-system = strict` at its next start (a non-root service's
  link was already refused). A link swapped in between PID 1's check and
  the runner's bind was followed for any user. The runner now gets them
  as `--service-dir`, opens each component below the base
  (`/var/lib`...) with `O_NOFOLLOW` and binds the directory onto itself
  through its descriptor, before anything is made read-only, so
  protect-system and protect-home pass over it and the mounts below it
  keep the host's flags, as systemd binds them. Where systemd binds the
  directory by path, slinit is stricter. A root-made link directly in a
  base only root can write, for a directory that is not the leaf, is
  followed by the same rule as in PID 1. Compat: under protect-system,
  any other symlink below the base of a service directory fails the start
  (`slinit-runner: service directory /var/lib/foo/sub/x: sub is a
  symbolic link, in the service's own part of the path`). Under a
  `temporary-filesystem` or `bind-paths` mount above a service
  directory the directory is now bound again inside it, on a mount point
  made there (for `bind-paths`, a directory created in its source), as
  systemd does; before, the start failed where the path did not exist
  under the mount, and where it did the service got that directory
  instead. A `bind-read-only-paths` mount above it, from a tree without
  it, now fails the start. A
  symlink in the base itself (`/var/log` on another disk) is followed as
  before; `read-only-paths` and `bind-read-only-paths` on or below the
  directory and `inaccessible-paths` on or above it win as before, and
  a read-only path or bind above it leaves it writable.
- **`slinit-inhibit --list` escapes control characters** in its table
  (as `\xHH`, tab and newline included): a lock's who and why are the
  taker's, and an escape sequence in them acted on the terminal of
  whoever listed the locks, root's too, and outlived a logind restart
  now that locks persist. logind still accepts them, as systemd-logind
  does; `--json` is unchanged. The escaping is slinit-journalctl's,
  moved to `internal/util` for both.
- **slinit-logind's Inhibit fails closed on a class without a polkit
  action.** `mayInhibit` skipped such a class, which granted it; every
  class Inhibit accepts has an action today, so nothing changes for a
  caller, and a test keeps the two lists aligned.
- **A service's mounts no longer reach the host through
  `namespace-mount`.** The mount namespace was a bare `CLONE_NEWNS`:
  every mount kept the propagation it had on the host, so where `/` is
  shared — a host systemd booted, many containers — a mount the service
  made appeared on the host, which is what a private mount namespace is
  there to prevent. `slinit-runner` now makes `/` a slave first, then
  shared again inside the namespace, as systemd's `PrivateMounts=`
  does (`--private-mounts`), before anything else is mounted. The
  converter's WARN for `PrivateMounts=` and `MountFlags=` on such a host
  ("/ is a shared mount on this host and slinit does not make the
  namespace slave") is gone; `MountFlags=slave` and `=private` get a
  NOTE that the namespace ends shared inside.
  **Compat:** a service that relied on its mounts showing up on the
  host must drop `namespace-mount`. A service with a mount namespace
  now goes through `slinit-runner`, and without the runner it fails to
  start (it is confinement, as the sandbox is). On a host slinit booted
  `/` is not shared and nothing reached the host before either; the
  one difference there is that mounts the service makes now reach the
  mount namespaces it creates itself. With a `namespace-user` whose map
  leaves out host root the runner may not remount; it then checks that
  the kernel already made every mount a slave and the namespace stays
  slave, and fails the start if a mount is still shared.

- **The bounding set is narrowed to the kernel's last capability even
  where `/proc` is hidden.** `slinit-runner` read that number from
  `/proc/sys/kernel/cap_last_cap` and took 40 when it could not, which
  after `proc-subset = pid` left any capability past 40 of a newer
  kernel in the bounding set of a service whose
  `capability-bounding-set` leaves it out. It asks the kernel with
  `PR_CAPBSET_READ` instead, once, before any sandbox.

- **slinit-logind asks polkitd about `Inhibit` and `SetWallMessage`.**
  `Inhibit` applied polkit's defaults for
  `org.freedesktop.login1.inhibit-*` itself and never asked polkitd, so
  a site's rule for those actions (no `handle-power-key` lock for a
  kiosk user, say) had no effect; `SetWallMessage` was root's alone,
  where systemd-logind asks `org.freedesktop.login1.set-wall-message`.
  Both now ask polkitd as systemd does: `Inhibit` once for each class
  the lock names (`inhibit-block-*` for `block` and `block-weak`,
  `inhibit-delay-*`, `inhibit-block-idle`, `inhibit-handle-*`), after
  checking its arguments, and refuses the lock if any is refused;
  `SetWallMessage` only for a call that changes something. Root is not
  asked. Interaction is allowed when the call's header allows it. When
  polkitd is not on the bus, the built-in defaults decide as before:
  anyone for a delay lock or an idle block, a local session's user for
  the others, root for the wall message. The shipped policy file now
  declares the ten `inhibit-*` actions and `set-wall-message`, with
  systemd's defaults. A wall message, set either way, may no longer hold
  a control character other than newline and tab (it is written to every
  terminal) and keeps its 4096-byte limit, as systemd checks it.
  Every question to polkitd is now bounded at 25 seconds, sd-bus's
  timeout for a call, for slinit-logind, slinit-timedated,
  slinit-hostnamed and slinit-localed alike: a polkitd that stopped
  answering held each caller indefinitely (a screen locker taking its
  delay lock at login, among them). Past the bound the call is refused,
  as is any other failure of polkitd's. Compat: with polkitd running and a rule that refuses an
  inhibit action, a lock it used to grant is refused; a user whom a rule
  grants `set-wall-message` may now set the message; a wall message with
  an escape or other control character is refused with `InvalidArgs`.

- **slinit-logind fell back to its built-in rule whenever polkitd
  failed, not only when it was absent.** The power and sleep calls,
  `ScheduleShutdown` and `CancelScheduledShutdown` (since 4.5.0), and
  the boot-loader and firmware-setup calls applied polkit's defaults
  themselves after any error from polkitd: a user of the active local
  session whom a site rule answers `auth_admin` could leave the
  password prompt unanswered (or run an agent that never answers) until
  the call failed, and was then let through. systemd's
  `bus_verify_polkit_async` falls back only when polkitd is not there
  (`ServiceUnknown`, `NameHasNoOwner`), and refuses on anything else; so
  do these calls now, `Inhibit` and `SetWallMessage` with them, and the
  `Can*` answers say `no` for a call that would be refused. Compat: with
  polkitd running, a call polkitd fails on is refused with
  `AccessDenied`, among them one for an action polkitd does not know
  (the shipped policy file not installed), which the built-in rule used
  to decide.

### Fixed
- **`StateDirectory=NAME:ALIAS` made a directory called `NAME:ALIAS`,
  silently.** systemd reads the colon form (also on the runtime, cache,
  logs and configuration directories) as a directory `NAME` with a
  symlink `ALIAS` to it, or with flags (`NAME::ro`). slinit takes the
  token whole. `slinit-systemd-convert` and the loader of a `.service`
  file now warn about each such name and say what to write. The
  directory itself is unchanged, so a unit already running this way
  keeps its data where it is.
- **Many handle-* locks from one process slowed the lid and power-key
  handling.** For each such lock whose holder was in the background,
  slinit-logind read every session record and `/proc/PID/cgroup`, once
  a second while the lid stayed shut; a local user may hold thousands
  of `handle-lid-switch` locks. Each holder is now looked up once per
  check, still at check time, as systemd does.

- **Every lingering user's manager was started at once at start-up.**
  slinit-logind ran one `slinitctl start user-manager@UID`, a process
  and a request to PID 1's control socket, per lingering user, all at
  the same moment; with hundreds of lingering users (`set-self-linger`
  is anyone's) that was hundreds of processes at boot. At most four of
  those starts run at once now. A login's own start and every stop
  take no slot, so a login is not queued behind them, and starts still
  waiting when the daemon exits are not made. A user has at most one
  such start queued or running, so `set-self-linger yes` repeated does
  not hold up the other users; a repeated call once it has returned
  starts the manager again, as systemd's does.

- **`finish-command` on a scripted or bgprocess service was ignored
  silently**; loading one now warns, `finish-command = ... ignored: it
  is run for type = process only`, in the daemon's log and as a
  `slinit-check` WARNING. It still does not run there: running it would
  change what such a service does on upgrade. slinit-service(5) now
  names the type limit.

- **A run slinit itself judged failed stays failed, whatever the process
  exits with.** When the watchdog expired, a health check failed, the
  managed-oom monitor killed the service, or a stop overran
  `stop-timeout`, the verdict was still read from the exit status the
  process left in answer to slinit's signal. A service that traps
  `SIGTERM` and exits 0 (or with a status `success-exit-status` lists)
  after `watchdog-signal = SIGTERM` or a failed health check was a clean
  finish: `success-action` fired instead of `failure-action`,
  `is-failed` said no, `chain-to` followed it, and `restart = on-failure`
  did not bring it back (outside the watchdog's and health check's own
  restart decision). The run now counts as failed, as
  `slinit-service(5)` says ("stopped as having failed") and as systemd
  keeps `SERVICE_FAILURE_WATCHDOG`, `_TIMEOUT` and `_OOM_KILL` once set;
  the next start begins clean. A signal the operator sends
  (`slinitctl signal`, `kill`) is not a verdict: the exit it causes is
  judged as before. `runtime-max-sec`, a start timeout and
  `job-timeout-sec` already counted as failures and still do. A
  stop-command killed by the stop-timeout escalation is logged as failed
  even when its signal is listed (it was only when its own timer killed
  it). Compat: such a stop after a watchdog expiry or failed health check
  that ended with `SIGTERM` now also counts as a failure for
  `dependency-fails` dependents, where `SIGTERM` was taken as an
  administrative stop.

- **`slinitctl is-enabled` named one directory of the several it
  searched.** For a service it found nowhere it said `service 'web' not
  found in /usr/local/lib/slinit.d/user`, the last directory only, which
  read as though that was the only one it looked in, and, run with `-p`
  against a daemon started with `-d`, as though it had asked that
  daemon. It names every directory now, and says that it reads them
  rather than the daemon and that `-d DIR` names another. Where it
  looks is unchanged: is-enabled and list-unit-files read the
  directories on disk (`-d`, else the defaults), never the daemon, so
  they work with none running.

- **slinit died at start as PID 1 of a rootless container whose cgroup
  is hidden, under a small pids limit.** When no pids cgroup can be read
  outside PID 1 of a machine, the start-up thread reserve is meant to be
  8 threads. A finite `RLIMIT_NPROC` was counted as a limit that had
  been read, so root of a rootless container (an ordinary uid, to which
  the rlimit applies) kept the full GOMAXPROCS+16: under `podman run
  --pids-limit 25 --tmpfs /sys/fs/cgroup` on 6 CPUs slinit stopped
  before its first service with `failed to create new OS thread (have
  27 already; errno=11)`, exit 2. The rlimit still caps the reserve, but
  no longer stands in for the pids cgroup. Docker's root is exempt from
  the rlimit and was not affected.

- **slinit-logind dropped every inhibitor lock when it restarted.** The
  locks were pipes held in the daemon's memory, so the restart the
  supervisor makes after a crash left no lock held, a screen locker's
  delay lock included: the next suspend did not wait for the lock
  screen, and the locker had no way to know it should take its lock
  again. Each lock is now a FIFO and a state file in
  `/run/slinit-logind/inhibitors`, as in systemd-logind: the client holds
  the write end, and a restarted daemon reloads the locks whose holder
  still has it, drops the others, loads at most `InhibitorsMax=`, and
  removes anything else in the directory. The directory is created 0700
  (one left 0755 by an older version is tightened) and is trusted only
  if it is a real directory owned by root that group and others cannot
  write; otherwise nothing in it is read, a message says so, and the
  locks are kept in memory as before. Each uid's locks may keep at most
  1 MiB of state there, since `/run` is memory and anyone may take a
  lock; past that a lock still holds but is kept in memory only, and
  one user cannot use up another's share. Compat: the descriptor `Inhibit`
  returns is the write end of a FIFO rather than of a pipe; both are
  `S_IFIFO`, and closing it releases the lock as before.

- **slinit-logind acted on the lid only as it closed.** A lid closed
  inside the holdoff window (`HoldoffTimeoutSec=`, 30 s after start-up
  and after each resume), while docked, or while a lock held the action
  back was never acted on, and a laptop shut in those moments stayed
  awake with its lid closed. The lid is now checked again while it stays
  closed, as in systemd-logind: when the holdoff ends, when the machine
  is undocked, when the lock goes, and when the lid read closed at
  start-up. `lock` and `secure-attention-key` still act on the closing
  event only. A re-check reads the lid switch before acting, so a wake
  by opening the lid, whose event is still queued, does not suspend the
  machine again with `HoldoffTimeoutSec=0`; it opens no input device
  (the dock switch is followed on the watcher's own devices); and a
  sleep it starts that fails is logged, once for the same failure in a
  row. The holdoff now also follows a sleep asked for over D-Bus,
  not only one the lid or a key started, so the re-check does not send a
  machine woken with its lid shut straight back to sleep. The defaults
  are unchanged: every lid action is `ignore` until logind.conf sets one.
  Compat: with `HandleLidSwitch=` set, a lid closed during the holdoff
  now acts when the holdoff ends.

- **A `handle-*` lock held by a session in the background still held
  the keys and the lid back.** A desktop takes `handle-lid-switch` or
  `handle-power-key` to handle the key itself; once another user had
  switched to their own session, the first desktop no longer saw the key
  and slinit-logind did not act on it either, so nobody did. Such a lock
  now counts only while its holder's session is in the foreground, or
  its holder is in no session, as in systemd-logind; one whose taker is
  unknown no longer counts. Locks on `shutdown`, `sleep` and `idle` are
  unchanged. Compat: with a handler configured, a key or lid that a
  background session's lock used to swallow is acted on.

- **`TakeDevice` on a device the session already held handed out a
  second descriptor.** systemd-logind refuses it with
  `org.freedesktop.login1.DeviceIsTaken`, because `ReleaseDevice` is not
  counted: the first release closed the device under the second copy.
  slinit-logind now refuses it the same way. Compat: a compositor that
  took the same device twice now gets `DeviceIsTaken` the second time,
  as it would under systemd or elogind, and should `dup()` its first
  descriptor instead.

- **slinit-logind's five errors of its own carry the names
  systemd-logind's sd-bus sends.** systemd has no login1 error for these
  failures and answers with the errno, which sd-bus names; slinit-logind
  sent names of its own under `org.freedesktop.login1.Error.`, which an
  sd-bus client such as libseat reads back with
  `sd_bus_error_get_errno()` as `EIO` instead of the cause. Now, old →
  new: `TakeDevice` on a device that is not a session's
  `org.freedesktop.login1.Error.NoSuchDevice` → `System.Error.ENODEV`;
  `org.freedesktop.login1.Error.DeviceOpenFailed` (the open or the DRM
  master failed), `.Error.CgroupSetupFailed`, `.Error.SessionAllocFailed`
  and `.Error.SessionPersistFailed` → the errno's name as sd-bus gives
  it: `org.freedesktop.DBus.Error.AccessDenied` for `EACCES`/`EPERM`,
  `FileNotFound` for `ENOENT`, `InvalidArgs`, `NoMemory`, `IOError` and
  the others in sd-bus's table, `System.Error.<ERRNO>` for the rest, and
  `org.freedesktop.DBus.Error.Failed` where there is no errno. The
  Varlink `CreateSession` still answers a cgroup failure with
  `io.systemd.Login.UnitAllocationFailed`. Every
  `org.freedesktop.login1.*` error slinit-logind sends is now one of
  systemd's, and a test checks it. Compat: a client that matched one of
  the five old names must match the errno names; nothing in Sunlight
  did.

- **A text session's `IdleHint` went stale.** The session, user and seat
  idle properties were the values the `IdleAction` loop last stored, so
  without `IdleAction=` or `StopIdleSessionSec=` configured a text
  console read not idle for good. They are now computed on every read,
  as systemd-logind's getters compute them (`session_get_idle_hint`),
  for `self`/`auto` too: one `lstat` of the terminal per text session.
  The rule is systemd's current one, not the fixed five minutes slinit
  had copied from older releases: a `tty` session (or one with no type,
  a terminal and no display, which systemd types `tty`) is idle once its
  terminal has gone the shorter of `IdleActionSec=` (default 30 min) and
  `StopIdleSessionSec=` unused, never with both off; `IdleSinceHint` is
  the terminal's access time; a session opened without a terminal (an
  ssh login), or whose terminal cannot be read, is read from its
  leader's controlling terminal, once the
  leader is checked to be the same process; the terminal must be under
  `/dev` and a link there is not followed; sessions of other types and
  classes are never idle; and a user, seat or the machine that is not
  idle reports the earliest busy session's time, the machine with no
  session the daemon's start. Compat: a text console now reads idle
  after `IdleActionSec` rather than five minutes, so `IdleAction=` and
  `StopIdleSessionSec=` fire that much sooner than before (they waited
  for five minutes plus their own time); an ssh session can now be idle,
  and is ended by `StopIdleSessionSec=` as under systemd.

- **A lingering user who was not logged in did not exist on
  slinit-logind.** Their service manager ran, but there was no User
  object, no `ListUsers` entry, no `/run/systemd/users/UID` record, so
  `loginctl user-status` and `sd_uid_get_state()` said they were not
  there; and every user was removed the moment their last session ended,
  while their service manager ran on for `UserStopDelaySec=`. A user now
  exists as in systemd-logind: from start-up and from `enable-linger`
  for a lingering user (`UserNew`), past the last logout while they
  linger, and otherwise until `UserStopDelaySec=` has run out (for good
  with `infinity`), then removed with `UserRemoved`. `User.State` and
  the record's `STATE=` follow systemd's `user_get_state`: `active`,
  `online`, `lingering` with no session and linger, `closing` with no
  session within the delay; sessions of the service manager's own
  classes (`manager`, `manager-early`) no longer count. A user left
  `closing` by a restart waits a full delay again. Who is killed at
  logout, the user slice's removal and `RemoveIPC=` are unchanged.
  Compat: `UserRemoved` comes `UserStopDelaySec=` (10 s) after the last
  logout instead of at it, and not at all for a lingering user, and a
  lingering user is listed while logged out.

- **`Inhibit` granted a lock on nothing to anyone.** A `what` naming
  no class (`""`, `":"`) passed the argument check, and with no class
  there was nothing to authorize, so any caller got a lock that
  inhibited nothing but counted against `InhibitorsMax`. It is refused
  with `InvalidArgs`, as systemd refuses it. Compat: a client passing an
  empty `what` now gets an error instead of a useless descriptor.

- **`slinit-journalctl -I` and `--list-invocations` chose the invocation
  among the lines `-p` and `-g` kept.** `-u X -I -p err` showed the last
  invocation that logged an error rather than X's last invocation, and
  `--list-invocations -p err` left out those that logged none. journalctl
  finds the invocation from the unit and the boot alone, before any other
  filter; so does slinit-journalctl now, and the same holds for its new
  field matches. `-t`, `-T`, `-S`/`-U` and `-k` still narrow that search.

- **slinitctl verbs that used only the first service named act on every
  one.** `enable`, `disable` (also with `-o`), `reload`, `unload`,
  `trigger`, `signal`/`kill`, `reset-failed` and `show` took the first
  name and ignored the rest without a word, exiting 0: `enable a b`
  enabled only `a`. They now act on each, as `start` and `stop` do and as
  systemctl does, and every per-name error is printed (`start` and the
  other verbs that already took several names printed only the first).
  `enable` checks every name before it enables any, as systemctl does:
  one that cannot be loaded enables nothing (`disable` goes on past a
  name it cannot disable, as systemctl's does); with `--now`, the
  services are started (stopped) once all are enabled (disabled). An
  option after a name was ignored with it and still is: `signal CONT
  web -l` signals web, `reset-failed web --all` resets web alone.
  Compat: when a name after the first cannot be acted on (not found,
  refused), the command now exits 1 where it exited 0 — it had silently
  done only part of what it was asked. These went from exit 0 to 1, a
  name after the first that cannot be had (`A nosuch`): `show A nosuch`,
  `reload A nosuch`, `trigger A nosuch`, `signal SIG A nosuch` and `kill
  [-s SIG] A nosuch`, `enable A nosuch` (online and `-o`, which now
  enables nothing), `disable A nosuch` (online; `-o` says the name is
  not enabled and still exits 0), `reset-failed A nosuch` and `unload A
  nosuch`. With one name nothing changes.

- **`slinitctl list-unit-files --no-legend` printed the header and the
  count.** It was accepted as one of systemctl's no-ops; it now leaves
  them out, as systemctl's does, and the columns are as wide as the
  names. Compat: a script that skipped the first line and the last two
  of `list-unit-files --no-legend` output now loses a service line;
  without `--no-legend` the output is unchanged.

- **A service waiting for a dependency pinned started, but released
  while it was starting, stayed STARTING.** `slinitctl start --pin db`,
  `slinitctl release db` while db was still starting, then a start of a
  service that needs db, or is ordered `after` it: db came up and,
  pinned, stayed up, but the dependent was never told, and stayed
  STARTING — no start-timeout runs while a service waits for its
  dependencies — and its `slinitctl start` with it, until db was
  unpinned. It starts as soon as db is up now; the unpin still stops db
  as before. dinit has the same gap.

- **`slinitctl unpin` left a restarting dependency STOPPING for
  good.** A service still starting, its start not interruptible, while
  a hard dependency restarted, then started with `--pin`
  (`slinitctl restart db` while app was starting, then `slinitctl start
  --pin app`): app came up, and db waited for it to stop, as the pin
  wants. The unpin did not then restart app with db, so db stayed
  STOPPING, its `slinitctl restart` client waited, and every other
  service that needs db stayed STARTING, until the shutdown. The unpin
  now restarts app with db, or stops it if db is stopping for good.

- **A service could stay STARTING, waiting for a `waits-for`
  dependency that was not coming.** A start stopped while it waited for
  one that would not start (pinned stopped) left the wait marked on the
  link. Started again in the same activation, which does not ask for
  that dependency again, the service still counted the mark as a wait,
  and nothing cleared it: it stayed STARTING, and what needs it, until
  the shutdown.

- **A restart did not wait for a service it is ordered `after` that was
  still starting.** Since 4.0.3 a restart (an auto-restart, `slinitctl
  restart`, a stop taken back) skipped every soft link the service did
  not hold, and an ordering edge (`after`, `before`) is never held: the
  service was brought up while the one it is ordered after was still
  STARTING. A first start waited; a restart now waits too.

- **A start could wait for good on a dependency stopped for good that
  it, or another service on its way down, still held.** Two ways: a
  service pinned started, told to stop with its dependency and started
  again while it still could not stop (`slinitctl stop --pin db`, then
  `slinitctl start --pin app` again); and a dependency still held by a
  service on its way down (`slinitctl wake db` attaches such a one),
  which a new start counted itself into without starting it, since a
  dependency was started only when its first holder came. The start
  stayed STARTING until the shutdown. It now asks for the dependency
  again, as a first start does (a `manual = yes` one only if it was
  started explicitly), and fails, as a restart does, if the dependency
  failed, is pinned stopped or marked down.

- **`slinitctl start app` right after `slinitctl stop app` could leave
  both app and its dependency stopped.** When the stop came while app
  was still waiting for a dependency that was itself still starting,
  the dependency, whose start cannot be interrupted, was told to stop
  once up; the second start counted itself in without taking that
  back, so the dependency stopped as soon as it came up and took app
  down with it, and `slinitctl start app` reported "start of service
  'app' was cancelled". The start now wants up again a dependency its
  dependents let go; a stop asked of the dependency itself (`slinitctl
  stop`, with `--pin` or `--force` too, or a stop of what it needs)
  still stands, as before.

- **A path- or mount-activated service could hold a shutdown until its
  timeout.** `start-on-path` and `start-on-mount` started their service
  whenever they fired, a shutdown or not, and a path watch fires again
  when its service stops while the path is still there: the shutdown's
  own stop of the service started it again, with its dependencies, and
  nothing stopped them, so the shutdown waited out its emergency
  timeout and the final kill took them. They start nothing once a
  shutdown has begun, as an auto-restart, `upholds`, a calendar timer
  or `on-failure` already did not.

- **A service ordered `after` another could be started while that one
  was still starting.** A stop, a `slinitctl restart` or a forced stop
  of a service whose start cannot be interrupted is put off until it
  is up, but it let go at once of the services ordered after it
  (`after`, `before`), which were brought up while it was still
  STARTING; when the stop was a restart, or a start or `slinitctl wake`
  took it back, the service then came up as usual with the order
  already broken. They now wait for it to be up, or for the stop that
  follows.

### Tests
- **The container suite runs under rootless Podman on a SELinux host**
  (AlmaLinux 10, Podman 6.1: 35 of 36, `17-memory-limit` skipped). It
  switches SELinux labelling off for its containers where SELinux is
  enforcing, since `container_t` may not read service directories
  bind-mounted from `/tmp`; `17-memory-limit` skips, with the reason,
  on a host without swap, where the kernel OOM-kills slinit itself;
  `29-non-root-pid1` reads the numeric uid instead of the name `ps`
  prints; `31-console-service` accepts the pty `/dev/console` links to.

- **CI runs the container suite**, under Docker and rootless Podman, on
  every push and pull request (`container` job in `tests.yml`). Until
  now only its soak loop ran, nightly; the cases themselves, the one
  that caught the fix above included, were checked by no workflow.

- **The state-machine model check also checks liveness**, on every
  seed: after every held start and stop has completed, no service may
  wait for an event that has already come (a dependency that is
  STARTED, dependents that have all stopped), and once every pin is
  taken away none may be left STARTING or STOPPING. Before, it looked
  only after the shutdown, which stops whatever is left and so hid a
  wedge. The opt-in `MC_LIVENESS=1` that looked before it failed within
  the first 60 seeds, and with `MC_NOPIN=1` left three `wake` seeds in
  100000 unanalysed; it now tells a pin holding a stop (the dependent
  pinned started) from a lost event. The fixes above came out of it;
  it now passes over 900000 seeds with pins and 600000 without. An
  opt-in ordering probe (`MC_ORDER=1`) fails a start made while a
  service it is ordered after is still starting; five seeds of the
  default run still do, as before these fixes. The default run takes
  about 1.2 s, from 0.6 s.

## [4.14.1] — 2026-12-05

**Fixes only: about forty bugs from one pass over the tree, the worst
of them in PID 1 and shutdown.** A signal anyone with root could send (`kill -ABRT
1`) ended PID 1, a kernel panic; a terminal stopped with Ctrl-S, or a
lock on `/run/utmp`, held a reboot back, the first for ever; `slinitctl
stop --force` restarted a `restart = yes` service; five sequences left
a dependency graph in STARTING or STOPPING for good; one long log line
cut every journal query short; and a tenth login session cost the user
their seat. No new settings, commands or options; the control protocol
stays at version 7. What changes for an existing setup:

- The shutdown hook and the system-shutdown scripts start with SIGHUP,
  SIGINT and SIGTERM at their defaults, not ignored: a script that
  relied on surviving them must `trap` them itself.
- A service whose start cannot be interrupted, started again while a
  stop of its dependency was put off, takes its dependencies back and
  then restarts or stops with a hard dependency that waited for it, as
  an interruptible dependent already did.
- `WorkingDirectory=-/path` of a systemd unit is decided when the unit
  is loaded: a directory that appears later is not used until a reload.
- An unreadable `ioprio` (`be:9`, an unknown class) is left out with a
  warning; `be:9` used to run at level 0.
- With `--format=jsonl`, an event too long for a journal line is
  dropped rather than written; the binary journal is not affected.
- `logfile-rotate-time` leaves an empty logfile alone.
- `slinit-tmpfiles` creates the missing parents of a `d`/`D` path with
  mode 0755, as systemd-tmpfiles does, not with the line's mode.
- logind's `GetSeat` answers `NoSuchSeat` for a seat that does not
  exist.

### Fixed

Found in one pass over the tree (2026-12-04), each with a test that
failed before.

**PID 1 and shutdown**

- `kill -ABRT 1` ended PID 1, a kernel panic, and so did a sent SIGSYS,
  SIGTRAP, SIGSTKFLT, SIGSEGV, SIGBUS, SIGFPE or SIGILL: Go's default
  for them is to crash, and its runtime has a handler for every signal,
  so the kernel delivers them to init. PID 1 claims them now.
- A bad value for `--rlimits`, `--securebits`, `--sys`, `--wait-fd`, or
  `--version` on init's command line made PID 1 exit. The host's PID 1
  reports and ignores it.
- A terminal stopped with Ctrl-S held the shutdown message, and with it
  PID 1 before `reboot(2)`, for ever: any logged-in user could keep the
  machine from rebooting.
- A user holding a read lock on `/run/utmp` stalled a shutdown by 10 s
  per logged-in session. The logout records get 5 s in all.
- The shutdown hook and the system-shutdown scripts started with SIGHUP,
  SIGINT and SIGTERM ignored, so `trap` and `timeout` did nothing in
  them. They start with the defaults.
- Cancelling a scheduled shutdown as its timer fired said "cancelled"
  and shut down.
- A soft reboot lost its snapshot when the old command line spelled
  `--run-mode remount` (or `-run-mode=`) rather than `--run-mode=`.
- `reboot -f` and `slinit-shutdown -f` never returned when the reboot
  syscall was refused.
- Stopping the control server could wait 5 s on a read-only-socket
  connection accepted just as it stopped (also why
  `TestReadOnlySocketStop` failed now and then).

**Services**

- `slinitctl stop --force` restarted a `restart = yes` service instead
  of stopping it.
- Five ways a dependency graph stayed STARTING or STOPPING for good:
  a dependent in its restart delay when its dependency is stopped; a
  service started again while it was starting; a milestone dependency
  not reached yet; two overlapping restarts on a chain; a release put
  off by a start pin (shutdown then waited its whole timeout).
- An output-logger command that had exited was sent SIGKILL by pid
  after the restart delay, killing whichever service had got that pid.
- A suspended `slinitctl attach` that had pasted input froze the
  service's output until the service was stopped.
- Pruning the rotated files of logfile `app` deleted another service's
  `app.log`. `logfile-rotate-time` no longer rotates an empty file,
  which with `log-max-files` pushed out real history.

**Journal**

- One log line over 64 kB cut every `slinit-journalctl` query and
  follow session short; the message is cut to fit a packet.
- `slinit-journalctl -f` lost what was logged while it received the
  backlog.
- A message of `<` characters made a JSONL journal line longer than the
  reader accepts, hiding the rest of that file (`--format=jsonl` only).
- `--vacuum-time` and `--vacuum-size` overflowed silently.

**logind**

- From the tenth session on (`c10`), a greeter sharing the VT counted
  as the active session: the user lost power actions, VT switching and
  the seat's devices.
- A VT held by two sessions was reset to text mode when the first one
  let go.
- `GetSeat` answered a path for any name; `""`, `self` and `auto` are
  the caller's seat.

**Unit files and settings**

- Keys under a section systemd would ignore (`[X-Vendor]`, `[Foo-Bar]`)
  were applied to the section before it.
- `${VAR-default}` was empty when the default held a colon.
- `WorkingDirectory=-/path` kept its `-`; an empty `SocketMode=`,
  `SocketUser=` or `SocketGroup=` did not reset; a timer span over
  292 years became "at once".
- `ioprio = be:9` ran the service at level 0, the highest of its
  class, and an unknown class set nothing, both in silence. Such a
  value is now left out with a warning in the daemon log and from
  `slinit-check`; the description still loads.

**Tools**

- `slinit-start-stop-daemon` and `slinit-supervise-daemon` dropped
  bundled short flags (`-Sq`, `-Ko`, `-qS`).
- `slinit-tmpfiles` `d`/`D` created missing parents with the line's
  mode instead of 0755.
- `slinit-immortal-convert` let slinit expand `$` at load, and squeezed
  spaces inside quoted arguments.

**Tests**

- The functional VM image could not be built from a fresh checkout:
  Alpine had replaced the pinned `nginx-1.26.3-r5`. The pin is bumped
  and a dead pin now falls back to the current build with a warning.

## [4.14.0] — 2026-12-02

**systemd and elogind parity, and four PID-1 fixes.** systemd's `.path`
units, timer clock/zone triggers and stable delays, `MAINPID=`, the
rest of the socket unit settings, `PassEnvironment=`,
`WantsMountsFor=`, managed-oom kills and the user units of a
`slinit -u` instance; elogind's sleep.conf (`SuspendByUsing=`,
`HandleNvidiaSleep=` ...), logind.conf drop-ins and limits; and
slinitctl's `whoami`, `list-paths`, `list-sockets`, `log-level`, a
checked `edit` and `status` for users. The fixes: two systemd alias
links naming each other overflowed PID 1's stack (a kernel panic); a
hook or sleep program that ran `kill 0` sent PID 1 SIGTERM, a reboot;
a sleep program or hook could be reached through a directory or link a
user controlled; and every service started with Ctrl+Z and the tty
signals ignored. The control protocol stays at version 7: the new
commands and replies are additive, and dinit's clients see what they
saw. What changes for an existing setup:

- A user instance keeps `state-`, `cache-`, `logs-`, `runtime-` and
  `configuration-directory` under the XDG roots (`~/.local/state` ...),
  not `/var/lib` and the like, unless it has none, and reads its
  conf.d overlays from `~/.config/slinit.conf.d`.
- Services, hooks and gettys get SIGTSTP, SIGTTIN and SIGTTOU at their
  default (SIGPIPE stays ignored); container mode keeps them ignored.
- The daemon refuses a forced stop of a pinned service, as dinit does;
  `slinitctl --force` then removes the pin and stops it.
- A systemd alias symlink loads its target under the target's name
  (`dbus` is `dbus-broker`), a native description first.
- A systemd service with a `.path` unit beside it and no `[Install]`
  loads as `manual = yes`, as with a `.timer`.
- slinit-logind writes `/sys/power/disk` on hibernation (systemd's
  `HibernateMode=` default), reads elogind's leftover drop-ins, and
  computes a seat's `CanGraphical` from its devices.
- The sleep, power and shutdown hooks run in a process group of their
  own; a SuspendUsing program or hook-directory script reached through
  procfs, a user's link or directory, or a FUSE or nosuid filesystem
  is refused.
- Any local user may list the system's services and see one's state
  over `/run/slinit-ro.socket` (no PIDs, commands or logs), within
  per-user bounds.

### Added
- **`slinit-systemd1-env`, opt-in: the session bus's systemd1
  environment methods for a user instance.** It owns
  `org.freedesktop.systemd1` on the session bus and answers
  `SetEnvironment`, `UnsetEnvironment` and `UnsetAndSetEnvironment` of
  its Manager by setting the instance's global environment, so
  `dbus-update-activation-environment --systemd`, gnome-session and
  plasma hand their variables to the user's services as under systemd.
  Every other method is unknown; it is never D-Bus-activated, and
  refuses to start beside a systemd --user.
- **slinitctl says why a service could not be loaded.** A load-error
  reply now carries the reason (the setting at fault, the alias loop,
  the dependency cycle) after the opcode, and slinitctl prints it:
  `service 'x' could not be loaded: ...`. Before, only PID 1's log had it.
- **`socket-set-environment`, and a socket unit's
  `ExecStartPost=systemctl --user set-environment`.** `dbus.socket`
  publishes `DBUS_SESSION_BUS_ADDRESS` that way, `gcr-ssh-agent.socket`
  `SSH_AUTH_SOCK`; the line was reported and dropped, so a user
  instance's services did not find the session bus unless the session
  set it by hand. slinit now makes the assignments in the manager's
  environment when it opens the sockets.
- **`slinitctl whoami [PID...]`**, systemctl's: the service each
  process belongs to (by its cgroup, or as the main process or one of
  its descendants); with no PID, slinitctl's own.
- **`slinitctl list-paths`**, systemctl's: every `start-on-path-*` watch
  of the loaded services (a `.path` unit's, too), with the condition in
  systemd's names, the service and its state.
- **A user can list the system's services.** `slinitctl --system list`
  (and `list --failed`, `status` with no service, `is-system-running`)
  run by a user other than root now ask the system manager's read-only
  socket, as `boot-time` has since 4.12.0, and print what
  `systemctl list-units` shows any user: names, states and how each
  service last stopped, without PIDs. `slinitctl --system status NAME`
  too: a loaded service's state, target, last stop and description
  (never loading one), still no PID, command, file or log. Before, the control socket
  (root's alone) refused them. Without `--system`, a user's slinitctl
  still talks to the user's own instance. A system manager older than
  4.14.0 answers only `boot-time` there; slinitctl then says so and
  suggests running it as root, instead of `unexpected reply: 52`.
- **`inherit-environment`, and `PassEnvironment=` in units.** The new
  setting names the variables of slinit's own environment a service
  inherits; its `environment`, `env-file`, `env-dir` and `setenv`
  variables are untouched. A unit's `PassEnvironment=` now becomes it.
  Before, it was reported and dropped, since `pass-environment` also
  filters `EnvironmentFile=` variables, which systemd always passes, and
  the service inherited all of slinit's environment. In a user
  instance it is left out, with a note: systemd's user manager passes
  its whole environment, the session's variables, whatever it says.
- **User units for user instances.** `slinit -u` now loads the systemd
  units packages ship for the user manager (pipewire, wireplumber,
  gpg-agent, dbus-broker, xdg-desktop-portal ...), from systemd's user
  unit search path: `~/.config/systemd/user`, `$XDG_CONFIG_DIRS`,
  `/etc/systemd/user`, `$XDG_RUNTIME_DIR/systemd/user`,
  `/run/systemd/user`, `~/.local/share/systemd/user`, `$XDG_DATA_DIRS`,
  `/usr/local/lib/systemd/user`, `/usr/lib/systemd/user`. Their units
  read as `systemd --user` reads them: `%t %S %C %L %E` are
  `$XDG_RUNTIME_DIR`, `~/.local/state`, `~/.cache`, `~/.local/state/log`
  and `~/.config` (their XDG variables when set), `%h %s %u %U %g %G %D`
  the user's own; `User=`/`Group=` naming the user are left out and
  another user, or `DynamicUser=yes`, refuses the unit; a unit without
  `WorkingDirectory=` runs in the home directory;
  `WorkingDirectory=-~` with no home directory is left out;
  `WantedBy=default.target` points at `slinitctl --user enable`.
  `slinit-check --user` and `slinitctl --user cat` read units the same
  way, and `slinit-systemd-convert --user` converts for the caller's
  user instance.
- **`slinitctl log-level [LEVEL]`** prints the running daemon's log
  level, or changes it (systemd's `systemctl log-level`), over a new
  additive control command, `CmdLogLevel` (opcode 70). Getting debug
  output from PID 1 no longer takes a reboot with `--log-level=debug`.
  The change is logged at notice. The logger's levels are now atomic, so
  the change is safe while services log.
- **`PermissionsStartOnly=yes` in systemd units is carried.** It is
  systemd's deprecated form of `+` on every command but `ExecStart=`; it
  was reported as having no equivalent and dropped, so units that use it
  (lvm2-lvmpolld, mariadb, multipathd) ran their pre-start, stop and
  reload commands as the unprivileged `User=`. Those commands are now
  written with slinit's `+`, wherever the setting stands in the unit or
  its drop-ins.
- **`slinitctl run` takes more of systemd-run's flags:**
  `--on-calendar SPEC` (load a transient unit whose start-on-calendar
  runs it, instead of running it now; the next time is printed),
  `--working-directory DIR`, `--same-dir`/`-d`, and `--uid`/`--gid` as
  another spelling of `--run-as`. Contradictory combinations
  (`--on-calendar` with `--wait`, `--run-as` with `--uid`, a relative
  directory) are usage errors.
- **`slinitctl edit` checks the edit before it installs it.** The
  editor works on a copy, which is parsed as the daemon parses a
  description; one that does not parse is not installed (on a terminal
  the editor is offered again), an unchanged copy reloads nothing, and
  a changed one replaces the file atomically. Until now the editor
  wrote the live file, so a typo reached the file PID 1 loads at the
  next boot, and the reload only then reported it. `edit --overlay`
  (`--drop-in`) edits an `/etc/slinit.conf.d/NAME` overlay instead of a
  packaged description, and **`slinitctl revert NAME`** removes it.
  A systemd unit is checked as the loader reads it, through the unit
  translation with its drop-ins, and `--overlay` refuses one (the
  loader applies overlays to native descriptions only), pointing at a
  `NAME.service.d/` drop-in. A description that is a symlink is edited
  through the link, so the link stays. The editor's copy keeps the
  file's name.
- **`slinitctl status` with no service** prints the system's overview,
  as `systemctl status` does: the `is-system-running` state, the failed
  services, how many are loaded and started, and the boot's duration.
  With several services it shows each (it showed only the first).
- **`slinitctl import-environment [VAR...]`**, systemctl's: copies the
  named variables (names or globs) from the caller's environment into
  the daemon's global one, as desktop session scripts and
  `dbus-update-activation-environment --systemd` expect of a user
  service manager.
- **`slinitctl list-sockets`**, systemctl's: the `socket-listen`
  listeners of the loaded services with the service each is passed to
  and its state.
- **slinit-logind reads `logind.conf.d/` and `sleep.conf.d/` drop-ins.**
  Only the main file was read, so a `logind.conf.d/*.conf` override
  (`HandleLidSwitch=`, `KillUserProcesses=`, …) was silently ignored.
  The drop-ins are read as systemd reads them — `*.conf` under `/etc`,
  `/run`, `/usr/local/lib` and `/usr/lib`, for slinit's namespace and
  elogind's; a same-named file in a higher directory hides lower ones, a
  symlink to `/dev/null` masks; applied after the main file in file-name
  order — at start-up, on `SIGHUP` and on `Reload`. The main file is
  looked up as before. An existing file that cannot be read is now
  reported instead of skipped.
- **slinit-logind: `SessionsMax=` and `InhibitorsMax=`** in logind.conf.
  Sessions had no limit at all, and the inhibitor cap was a fixed 8192.
  Both default to systemd's 8192; past `SessionsMax=` *CreateSession*
  fails with `org.freedesktop.DBus.Error.LimitsExceeded`, Varlink with
  `io.systemd.Login.TooManySessions` (now in the interface description).
  The `SessionsMax` and `InhibitorsMax` properties report the configured
  limits; `InhibitorsMax` the one in force, which the descriptor-limit
  ceiling may hold lower than configured.
- **slinit-logind: `RuntimeDirectorySize=` and
  `RuntimeDirectoryInodesMax=`** size the tmpfs on `/run/user/UID`
  (systemd's syntax: a percentage of RAM or a base-1024 size; a
  base-1024 inode count). They were fixed at 10% of RAM and one inode
  per 4 KiB of it, still the defaults. `pkg/config` exports
  `SystemdPermyriad` for the percentage.
- **slinit-logind: `DesignatedMaintenanceTime=`** (systemd 257) in
  logind.conf. A shutdown scheduled for "the next maintenance window"
  (`ScheduleShutdown` with `UINT64_MAX`, `systemctl reboot --when=auto`)
  waits for the next time it names instead of a minute; none left is
  `DesignatedMaintenanceTimeNotScheduled`, and the property reports it.
- **slinit-logind reads the rest of systemd's and elogind's sleep.conf.**
  `SuspendState=` is systemd's list (repeated it adds, empty it resets
  to the default) and drops `disk` with a warning; one left empty offers
  no suspend instead of PID 1 suspending to `mem`. `HibernateMode=`
  defaults to systemd's `platform shutdown`, and `suspend` in it is
  warned about. `CanSuspend`, `CanHibernate`, `CanHybridSleep` and
  `CanSuspendThenHibernate` answer `na` when the kernel lists none of
  the configured `MemorySleepMode=`/`HibernateMode=`, as systemd's
  `sleep_supported`. The keys both upstreams removed (`SuspendMode=`,
  `HibernateState=`, `HybridSleepState=`, `HybridSleepMode=`) are
  reported with systemd's message; `SuspendEstimationSec=` and elogind's
  `Allow*Interrupts=yes` and `Broadcast*Interrupts=` are reported as
  having no effect (no battery estimation; hook scripts are PID 1's and
  never cancel). Each was silently ignored before.
- **slinit-logind: elogind's `SendPrepareForSleep(b)`**, which emits
  `PrepareForSleep` for a sleep someone else performs. Root's alone, as
  in elogind, and the signal only: no inhibitor, `PreparingForSleep`
  unchanged.
- **elogind's `HandleNvidiaSleep=`** in sleep.conf, for an NVIDIA driver
  too old to ship its own sleep script: each sleep parks the console on
  VT 63, tells `/proc/driver/nvidia/suspend` `suspend` or `hibernate`,
  and after the wake `resume`, giving the VT back. A driver file that
  cannot be opened refuses the sleep, as in elogind; a driver that does
  not answer within 60 seconds refuses it too (elogind waits for ever)
  and is told `resume` when it does answer. It was not read.
- **elogind's `SuspendByUsing=` and `HibernateByUsing=`.** sleep.conf
  can name programs to run instead of writing `/sys/power/state`; they
  are tried in turn, the state written when none exits 0, as in
  elogind. PID 1 runs them between its sleep hooks, so the hooks still
  bracket the sleep: `slinitctl suspend --no-coordination
  --using=PROGRAM`, a new additive control command `CmdSuspendUsing`
  (opcode 71); an older PID 1 answers it as unknown, and `slinitctl`
  then writes the state and says so. Each program must be an absolute
  path, owned with its directory by root and writable by no one else;
  one running past 5 minutes awake is killed and fails the sleep
  without a write. `slinitctl suspend -i STATE` is no longer refused
  as two states.
- **slinit-logind: the `SessionCgroupPrefix` property**, elogind's
  (read-only, `s`): the cgroup under which sessions are made, which a
  prefix-aware libelogind strips before reading a process's session. It
  is `""`, true for slinit-logind, which makes sessions at the cgroup
  root. logind.conf's `SessionCgroupPrefix=` is accepted when empty; a
  prefix is reported at load and ignored, not silently dropped.
- **`slinit-loginctl daemon-reload`**, as elogind's loginctl has it:
  calls the login manager's `Reload`, which re-reads logind.conf and
  sleep.conf with their drop-ins.
- **`start-on-path-exists`, `-changed`, `-modified` and
  `start-on-directory-not-empty` are lists, and mix.** A service could
  have one of the four, with one path, so it could not wait on a file
  and a directory at once, and a systemd path unit naming several paths
  kept the first. Each directive now takes `+=` to add a path, `=`
  replacing the paths it named before (another directive's are kept);
  any one path meeting its condition starts the service, once per
  arming, under one trigger limit. `slinitctl show` adds
  `StartOnPathExists`, `StartOnPathChanged`, `StartOnPathModified` and
  `StartOnDirectoryNotEmpty`; `StartOnPath` and `StartOnPathTrigger`
  still show the first. A reload that changes any of the paths, not
  only the first, re-arms the watch.
- **A service's systemd `.path` unit is read with it.** `cups.path`,
  `ca-certificates.path`, `lvm-devices-import.path` and the like were
  dropped without a word, so the service never started when its path
  did what the unit waits for. `foo.path` is now read with
  `foo.service`, as `foo.timer` is: `PathExists=`, `PathChanged=`,
  `PathModified=` and `DirectoryNotEmpty=` become the matching
  `start-on-path-*` directive, `PathExistsGlob=` without a wildcard
  becomes `start-on-path-exists`, and `manual`, the path unit's
  conditions and `[Install]` are handled as for a timer. Every path
  the unit names is carried (`ca-certificates.path` names four). What
  slinit cannot carry is reported: a glob, `MakeDirectory=`, a trigger
  limit other than systemd's default. An unknown `[Timer]` or `[Path]` key is now
  reported too, and a test checks every key systemd defines for both
  sections against the readers (`tools/systemddirectives` writes
  `testdata/systemd-trigger-directives.txt`).
- **sd_notify `MAINPID=`**: a service names another of its processes as
  its main process, as with systemd, and slinit follows it: its exit is
  the service's exit (restart policy included), stop, reload, pause and
  watchdog signals go to it, and the launcher's own exit is only logged;
  when it exits, what is left of its group, and of the launcher's, goes too.
  Accepted only for a running process of the service: in its cgroup when
  it has one, otherwise a descendant of the main process or in the
  process group or session slinit launched it in; never PID 1, slinit,
  or a process slinit started itself. The process is held by a pidfd from
  before it is checked, so pid reuse cannot redirect a signal. Unlike
  systemd, a root sender does not lift the rule. A refusal is logged with
  the sender. A `MAINPID=` queued before the launcher's exit is handled
  before that exit. Process services (the ones with `$NOTIFY_SOCKET`).
- **sd_notify `NOTIFYACCESS=`** sets `notify-access` until the service's
  next start; `slinitctl show` reports the value in force.
- **managed-oom: systemd-oomd's per-service kills, in PID 1.**
  `managed-oom-memory-pressure = kill` SIGKILLs the service's cgroup
  when its memory pressure (`full avg10` of `memory.pressure`) stays
  above `managed-oom-memory-pressure-limit` (default 60%) for
  `managed-oom-memory-pressure-duration` (default 30s);
  `managed-oom-swap = kill` makes it a candidate when memory and swap
  are both more than 90% used, the one using the most swap going first;
  `managed-oom-preference = avoid|omit` orders or exempts it. One
  monitor samples every second; the kill uses `cgroup.kill`, with a
  pid walk on kernels before 5.14, is logged with the measured values,
  and shows in `slinitctl show` (`ManagedOOMKills`,
  `ManagedOOMLastKill*`) and `slinitctl status`; the restart policy then
  applies. A kill needs a cgroup of the service's own and is refused at
  load without one. systemd units' `ManagedOOM*=` settings are now
  translated (`OOMRules=` remains a gap); see slinit-service(5),
  "Managed OOM kills".
- **Timers: stable delay and offset, clock and zone triggers.**
  `start-on-calendar-fixed-random-delay = yes` takes the randomized
  delay from systemd's own hash of the machine ID, the manager's kind
  and uid and `<service>.timer`, so it is the same at every time and
  every boot, and the one systemd gave that timer on the same machine
  (checked against systemd 262 to the microsecond); it applies to
  `start-on-boot-sec` and `start-on-unit-active-sec` too.
  `start-on-calendar-randomized-offset = <duration>` moves every
  calendar time by a stable offset from the same hash, reckoned from
  before the offset so a late start skips nothing.
  `start-on-clock-change` and `start-on-timezone-change` start the
  service when the wall clock is set or the time zone changes, with or
  without a calendar. A `.timer` unit's `FixedRandomDelay=`,
  `RandomizedOffsetSec=`, `OnClockChange=` and `OnTimezoneChange=` are
  carried onto them; `AccuracySec=` and `DeferReactivation=yes` are no
  longer reported, as slinit already meets them; `WakeSystem=yes` and
  `RemainAfterElapse=no` are reported with what is left out.
  `slinitctl list-timers` and `show` reflect the offset and the fixed
  delay.
- **`wants-mounts-for = <path>...`, systemd's `WantsMountsFor=`.** The
  weak form of `assert-mounts-for`: at each start, a mount point
  `/etc/fstab` names on the way to a path that is not mounted is logged
  as a warning, naming it, and the service starts anyway, as systemd
  starts the unit when a wanted mount is missing. slinit mounts nothing
  for a service and leaves the ordering to the boot graph. A unit's
  `WantsMountsFor=` is carried onto it instead of being reported as
  having no equivalent; `slinitctl show` lists it as `WantsMountsFor`.
- **`socket-fdname` names the listeners in `LISTEN_FDNAMES`**, systemd's
  `FileDescriptorName=`: one name for every `socket-listen`, or one per
  `socket-listen` with `+=`. Names are checked as systemd checks them
  (1 to 255 printable ASCII characters, no `:`). A systemd socket unit
  read with its service now names its listeners after itself
  (`foo.socket`) or its `FileDescriptorName=`, as systemd does, instead
  of leaving them unnamed with a note. A service without the directive
  is passed its sockets as before.
- **Socket options: `socket-pass-credentials`, `socket-pass-security`,
  `socket-pass-packet-info`, `socket-keepalive`, `socket-receive-buffer`,
  `socket-send-buffer` and `socket-backlog`**, systemd's
  `PassCredentials=`, `PassSecurity=`, `PassPacketInfo=`, `KeepAlive=`,
  `ReceiveBuffer=`, `SendBuffer=` and `Backlog=`: `SO_PASSCRED`,
  `SO_PASSSEC`, `IP_PKTINFO`/`IPV6_RECVPKTINFO`, `SO_KEEPALIVE`,
  `SO_RCVBUF`/`SO_SNDBUF` (the `FORCE` variants past the sysctl cap, as
  systemd does) and the `listen(2)` backlog, set on every listener of
  the service. As in systemd, an option the kernel refuses is logged
  and the socket passed without it. A systemd socket unit read with its
  service carries them instead of dropping them.
- **`socket-symlinks`**, systemd's `Symlinks=`: symlinks to the
  service's Unix socket, made after bind and removed on close. Nothing
  already at a name is replaced (a file, a directory, a symlink
  elsewhere stays and the failure is logged), and on close only the
  symlinks made at open that still point to the socket are removed,
  whatever a reload changed meanwhile. The service needs exactly one
  Unix `socket-listen`; any other number is a load error.
- **`socket-max-connections` and `socket-max-connections-per-source`**,
  systemd's `MaxConnections=` and `MaxConnectionsPerSource=`: with
  `socket-accept`, slinit-inetd's `--max-concurrent` and
  `--max-per-source` for the service (defaults 64 and no cap, as
  systemd's). An Accept=yes socket unit carries them. Without
  `socket-accept` they are a load error.

### Changed

- **User instances use the XDG roots** for `runtime-directory`,
  `state-directory`, `cache-directory`, `logs-directory` and
  `configuration-directory`, as systemd --user does, root's included:
  `$XDG_RUNTIME_DIR`, `~/.local/state`, `~/.cache`, `~/.local/state/log`
  and `~/.config` rather than `/run`, `/var/lib`, `/var/cache`,
  `/var/log` and `/etc`. Where an instance has no such root (no
  `$XDG_RUNTIME_DIR`, no home) it keeps the system one, as before. A
  service of a user instance that kept state in a directory an admin
  created for it under `/var/lib` now starts with an empty one under
  `~/.local/state`: move the data, or name the directory explicitly. A
  root setup that ran `slinit` without `-s` (user mode) and relied on
  the system roots should pass `-s`: such an instance also makes no
  slices now (`slice` is ignored, its cgroup not being delegated to a
  user), reads its conf.d overlays from `~/.config/slinit.conf.d` and
  falls back to the user unit directories for systemd units.

### Fixed

- **Release-review fixes.** A path watch that could not be set up
  (`ELOOP`, no inotify watches left) was retried only after some other
  event reached the watcher, though its warning said "every 1s"; a
  `smooth-recovery` service killed once by the managed-oom monitor was
  not watched again until a full restart; and a service sending
  refused `MAINPID=` values without end made PID 1 check and log each
  one (now 10 per 10 s, then ignored for the rest of the window).

- **`slinitctl boot-time` failed with thousands of services.** The
  report is one packet, at most 64 KiB, and a larger one could not be
  written: the connection closed and `boot-time`, `analyze` and the
  `status` overview failed with a read error (about 2500 services and
  up). It now goes in parts when it must, which slinitctl joins.

- **Services started with Ctrl+Z and the tty signals ignored.** PID 1
  ignored SIGTSTP, SIGTTIN and SIGTTOU, and an ignored signal stays
  ignored across exec, so every service, hook and getty began with them
  ignored (`SigIgn: 0x381000`): job control in a console shell did not
  stop anything. PID 1 now catches them instead, so its children get
  the default, as under systemd; SIGPIPE stays ignored, systemd's
  default for services too. Container mode keeps them ignored: a
  container's slinit may sit in a background process group of a
  terminal, where a caught SIGTTOU makes its own tty ioctls restart for
  ever.

- **A user instance read the system's overlays.** `slinit -u` applied
  `/etc/slinit.conf.d`, so an overlay written for a system service
  changed every user's service of that name, and `slinitctl --user edit
  --overlay` tried to write there. A user instance now reads its own,
  `$XDG_CONFIG_HOME/slinit.conf.d`, and `edit --overlay`, `revert` and
  `cat` use it with `--user`. Also: a notify service exiting during
  startup no longer logs "readiness pipe not readable" first.

- **A hook or sleep tool's `kill 0` reached PID 1.** The sleep, power
  and shutdown hooks and the new SuspendByUsing= programs ran in PID 1's
  own process group, so `kill 0` (or `trap 'kill 0' EXIT`) sent it
  SIGTERM: a reboot. Each now runs in a group of its own, and a timeout
  kills the whole group, not just the first process.

- **`slinitctl --force stop` of a pinned service hung.** The daemon
  skipped the pin check under force and ACKed, but the forced stop
  leaves a start-pinned service up, so nothing stopped and slinitctl
  waited for good. The daemon now refuses a forced stop of a pinned
  service, as dinit does (dinitctl and the protocol unchanged), and
  slinitctl's `--force` answers that by removing the pin, saying so,
  and stopping the service. A pin carried from a pinned dependent is
  not removed; the refusal names it.
- **By-name relations ignored aliases.** `part-of`, `stop-propagated-from`,
  `conflicts`, `upholds` and `reload-propagated-from` compared the
  service's own name only, so `PartOf=dbus.service` never matched the
  service that `dbus` loads (dbus-broker, through its alias), nor a
  `provides` name. They now match any name the set resolves to the
  service; a name that is a loaded service's own still means that
  service only, not another one's `provides` of the same name.
- **A restart sent as one request did not restart a service with hard
  dependents.** `slinitctl --no-wait restart` and a dinitctl restart
  (the stop's restart flag) send the start while the stop still waits
  for the hard dependents to go; the start took the stop back, so the
  service kept its old process and was never restarted, while its
  dependents were stopped. The stop half of a restart can no longer be
  taken back, as in dinit, whose restart forces the stop; the service
  stops once its dependents have and starts again. The default
  `slinitctl restart`, which waits for the stop, was not affected. Also,
  a restart that folded into a start still under way no longer leaves
  the service marked restarting, which made its next stop
  uninterruptible and kept its fd store through a final stop.
- **`slinitctl is-enabled` said "not found" for an enabled systemd
  unit.** It looked only for native descriptions, so a unit loaded from
  the systemd unit directories was reported missing (4) even after
  `slinitctl enable` had linked it from `boot`. It now finds the unit in
  the instance's unit search path and answers from the link.
- **A systemd alias loaded a second copy of its unit.** A unit file that
  is a symlink to another unit (`/etc/systemd/user/dbus.service` →
  `dbus-broker.service`, as packages and `systemctl enable` make them)
  was loaded under the alias name as a service of its own, without the
  target's drop-ins, and a service naming the target as well got a
  second copy. The loader now loads the target under its own name and
  registers the alias for it (two links naming each other are refused
  as a loop; an alias met again among the target's dependencies is
  not one), and an alias no longer outlives its service on unload or
  reload. A unit's `Alias=` is not a name by itself: as in systemd it
  counts where its symlink exists, so a native description of that
  name still wins.
- **A user instance's slices went to the system's cgroup root.**
  `slice = session.slice` (and a user unit's `Slice=`) made
  `/sys/fs/cgroup/session.slice/NAME`, which a user cannot create: the
  start warned every time and the service ran without its cgroup. A user
  instance now makes slices under its own cgroup when it was delegated
  (moving itself into `init.scope` first, as systemd --user does), and
  otherwise ignores them, saying so once at start. Delegated means owned
  by the instance's user: root's instance and one started inside
  another manager's `init.scope` get no slices.
- **Shell completion knew a third of the commands.** The completion
  scripts were hand-written twice (built into `slinitctl completion` and
  again in `completions/`), had fallen behind (`run`, `edit`, `freeze`,
  `reset-failed`, `start-all`, `clean`, `suspend` and today's commands
  were never completed), and differed: only the shipped files followed
  `--user`/`--socket-path` when listing services. The shipped scripts are
  now templates built into `slinitctl`; their command lists come from
  its command table and their descriptions from `--help`, and a test
  fails when `completions/` is not what `slinitctl completion` prints.
- **A user instance resolved names against the system's units.**
  `slinit -u` searched `/etc/systemd/system`, `/usr/lib/systemd/system` and the
  init.d directories, as PID 1 does, so a name with no description of
  its own ran a system service (or init script) unprivileged under the
  user's name, and specifiers in it meant the system's (`%t` was `/run`).
  It now searches the user unit directories only. `slinit-check -u` had
  the same search.
- **`runtime-directory` and its siblings in a user instance were made
  under `/run`, `/var/lib`, `/var/cache`, `/var/log` and `/etc`**, which
  a user cannot write, so the start failed. They are made under the
  user's XDG directories, as systemd's user manager makes them; one whose
  root is unknown (no `$XDG_RUNTIME_DIR`) refuses the load.
- **systemd socket units: `%n` named the service, and `Listen*=` took no
  specifiers.** In a `.socket` unit `%n` is the socket unit's own name;
  the translator expanded it to `foo.service`, which now reaches
  `FileDescriptorName=` and `Symlinks=`. And `ListenStream=%t/foo.sock`,
  common in packaged units, was refused as a relative path: `Listen*=`
  values are now expanded as systemd expands them.
- **A SIGKILL to a service's cgroup could kill nothing.** `KillCgroup`
  wrote `cgroup.kill` with `O_CREAT`: on a path that is not a cgroup (no
  cgroupfs there, a wrong `cgroup-path`) it created a regular file, took
  the write as success and never signalled the processes listed in
  `cgroup.procs`. It now opens `cgroup.kill` without creating it, and
  falls back to signalling each process when it is not there.
- **A notify message's sender could be forged by a privileged process.**
  The notify socket took the sender from `SCM_CREDENTIALS`, whose pid a
  process with `CAP_SYS_ADMIN` may set to the service's main process. It
  now also asks for `SO_PASSPIDFD` (Linux 6.5+), as systemd does, and a
  message whose credentials disagree with the kernel's pidfd for the
  real sender is dropped.
- **`slinitctl status` listed processes that were not the service's.**
  For a service without a cgroup of its own it listed the whole cgroup
  its main process sat in: the daemon's, or for a user instance the
  entire login session. It now lists the main process and its
  descendants in that case, and the whole cgroup only for a service with
  its own (`ControlGroup` in `show`), walking its subtree, so a
  delegated service (`user-manager@UID`, whose instance sits in
  `init.scope`) lists its processes. When the journal has nothing to
  show, status prints the last lines of the service's buffered output
  instead of nothing, with control characters masked.
- **A path that did not exist when its service loaded was never
  watched.** `start-on-path-changed`, `-modified` and
  `start-on-directory-not-empty` refused a missing path ("requires
  existing path") and `start-on-path-exists` a missing parent, with one
  warning at load and no watch from then on, so a service waiting for
  `/run/foo/ready` or a spool directory created later never started.
  pathwatch now waits for the path as systemd does: the nearest
  existing directory on the way is watched for the next component, and
  the watch follows the path down as directories appear and back up as
  they go. Each step adds the watch before it looks, and is bounded; a
  component that cannot be watched (a file where a directory belongs, a
  directory a `--user` instance may not read) is waited on, not polled.
  As in systemd, a changed/modified path appearing or going away fires
  it. A removed directory is followed at once instead of being retried
  every second, an inotify queue overflow re-checks every path (an
  appearance missed in it fires), and a watch the kernel refuses is
  logged once and retried every second.
- **Two services watching the same path: the second got no watch.**
  pathwatch kept one registration per path, so the second service
  logged "already registered" and never started on it, and unloading
  either service removed the path's watch by name. Watches are now
  registered per service, sharing inotify watch descriptors with a list
  of users; a service's unload removes its own registration only, and
  the kernel watch goes with its last user.
- **slinit-logind: a seat's `CanTTY` and `CanGraphical` were always
  true**, on D-Bus, over Varlink and in `/run/systemd/seats/`, so a
  headless server or a VT-less kernel told display managers to start a
  greeter. They are now systemd's: `CanTTY` is seat0 with `/dev/tty0`,
  `CanGraphical` a `master-of-seat` device on the seat (udev's tag index
  and `ID_SEAT`, or a DRM card / framebuffer in sysfs without udev). A
  seat whose GPU appears after start-up turns graphical then, with
  `PropertiesChanged` and a rewritten seat file; once true it stays true.
- **`start-on-calendar` ignored wall-clock steps and time zone
  changes.** A calendar timer counted down, on the monotonic clock, the
  time it was armed with, so after an NTP step, `date -s`, timedated's
  SetTime or a new `/etc/localtime` a job ran at the wrong hour or a day
  late. One watcher in PID 1 (a `CLOCK_REALTIME` timerfd armed with
  `TFD_TIMER_CANCEL_ON_SET`, and inotify on `/etc`'s `localtime`) now
  has every calendar timer armed again on the new clock, as systemd
  does: a step forward over a time named starts the service once, and
  the zone is read again from `/etc/localtime` for the calendar (Go's
  `time.Local` is not reloaded; with `TZ` set, only steps are followed).
  `cron-calendar` follows them too: its wait is woken by the same
  watcher, reckons again, and runs once when a step passed its time.
  PID 1's own log timestamps move to the new zone as well (service
  logfiles are stamped in UTC and were not affected). A timer's `AccuracySec=`,
  `OnClockChange=` and `OnTimezoneChange=` notes now say what leaving
  them out changes.
- **`slinitctl start a b` started only `a`** and exited 0; the other
  names were ignored without a word, and so were they for `stop`,
  `restart`, `wake` and `release`. They now act on every name, in order,
  as systemctl does, and exit non-zero if any failed.
- **`slinitctl start --no-wait foo` asked for a service named
  `--no-wait`.** The lifecycle flags (`--no-wait`, `--pin`,
  `--force`/`-f`, `--ignore-unstarted`) are now taken after the verb too,
  as systemctl takes its flags anywhere.
- **A missing dependency was reported as the service itself missing.**
  `slinitctl start wf`, where `wf` waits for a service whose description
  does not exist, said `service 'wf' not found`. The daemon now names the
  missing service in a trailing block of its not-found reply (an
  additive change the control protocol allows; older clients ignore it),
  and slinitctl says `service 'wf' could not be loaded: 'nosuch', which
  it depends on, was not found`.
- **`LISTEN_FDNAMES` put an `open-file` name on the wrong descriptor**
  when the service also had a `socket-listen`: the names of the
  `open-file` entries followed the fd store's straight away, so the
  first socket's fd got the first file's name and the file got none.
  Each name now sits on its own fd: the fd store's, then the sockets',
  then the `open-file` entries'.
- **Closing a service's sockets removed the files its current
  `socket-listen` named, not the sockets it had bound.** After a reload
  that changed `socket-listen` while the socket was open, stopping the
  service left the old socket file behind and removed the new path,
  which slinit had never bound and which could be anyone's file. When a
  `socket-listen` failed to open because a regular file stood at its
  path, the cleanup removed that file. slinit now records each socket
  file when it binds it (path, inode, and the directory's inode) and on
  close removes only those, and only while the same socket inode is
  still there, through the directory opened without following a
  symlink.

## [4.13.0] — 2026-12-01

**`slinitctl` starts faster.** Every call paid for building the systemd
unit translation's tables at program start, `--version` included; they
are now built on the first unit read. Nothing changes behaviour: the
same units convert to the same settings, and the control protocol
stays at version 7. A patch would do by STABILITY.md; it is cut as a
minor at the maintainer's choice.

### Changed

- **`slinitctl` starts faster: the systemd unit tables are built on
  first use, not at program start.** Between 4.0.6 and 4.12.0 the
  `.service` translation in `pkg/config` gained ten `init()` functions
  and nine package-level regexps, all built by every program that
  imports the package — `slinitctl --version` included, on every
  call. They are now built on the first unit read (`sync.Once`,
  `sync.OnceValue`), as is the one regexp in `pkg/process`. Measured
  with `GODEBUG=inittrace=1 slinitctl --version`: `pkg/config` init
  0.16 ms / 922 allocations / 176 KB → 0.05 ms / 145 / 55 KB (4.0.6:
  165 allocations); a `--version` call 1.72 → 1.60 ms (4.0.6: 1.45 ms;
  user CPU per call now equals 4.0.6's; the rest is a 2 MB huge page
  the measuring host's THP `always` gave this build's BSS, which the
  Sunlight kernel's THP `madvise` does not). A test fails on a new
  `func init()` or package-level `regexp.MustCompile` in `pkg/config`.

## [4.12.0] — 2026-12-01

**`slinitctl boot-time` run by a normal user reports the system's
boot.** The system manager opens a second, read-only socket for it,
`/run/slinit-ro.socket`, which any local user may connect to and which
answers the boot-time report and nothing else. A minor release by
STABILITY.md: new behaviour and a new socket, nothing removed; the
control protocol stays at version 7. Two behaviour changes to read
first: for a user other than root, `slinitctl boot-time` and
`slinitctl analyze` / `time` / `blame` / `plot` now report the system
manager, not the user's own instance, which `--user` still reaches;
and the system manager now has a socket in `/run` that every local
user can connect to — read-only, PIDs left out, at most 16 connections
of 5 seconds each.

### Added

- **`slinitctl boot-time` as a normal user reports the system's boot.**
  It used to fall back to the user's own instance (`user-manager@UID`),
  whose "boot" took microseconds, because the system's control socket
  is root's. The system manager now also listens on
  `/run/slinit-ro.socket` (0666), which answers the version handshake
  and the boot-time report — PIDs zeroed — and nothing else, served by
  a loop of its own rather than the main dispatcher, so no command can
  become reachable there by omission. At most 16 connections, 5 s
  each, since PID 1 serves it to everyone. `boot-time` and `analyze
  time|blame|plot` use it for a non-root caller unless `--user`, `-p`
  or `SLINIT_SOCKET_PATH`/`DINIT_SOCKET_PATH` say otherwise, the way
  `systemd-analyze time` reads the system manager; against an older
  manager without the socket they fall back to the user instance as
  before. `analyze critical-chain` and `dot` need the dependency graph,
  which the socket does not give, and stay with the user's instance.
  A user instance opens no such socket. Container case 36 runs it as
  nobody against slinit as a container's PID 1.

## [4.11.0] — 2026-12-01

**slinit-logind serves systemd's Varlink login interface, grants a
session's extra device access, and reads user records.** It answers
`io.systemd.Login` on `/run/systemd/io.systemd.Login` (`CreateSession`,
`ReleaseSession` and the four `List` calls), where slpam 1.14.0's
`pam_slinit.so` and systemd's own `pam_systemd.so` register first, so a
login no longer waits on a stopped or wedged dbus-daemon; it grants the
udev `xaccess-<ID>` devices a session asks for; it takes `stopDelayUSec`
and `killProcesses` from a user's JSON record; and `slinit-loginctl`
takes `-j`. What three independent reviews of the new socket found is
fixed in this release. A minor release by STABILITY.md: a new interface
and new behaviour, no setting removed; the control protocol stays at
version 7. Five behaviour changes to read first: D-Bus signals are now
written by a queue, so a method's reply can reach a client before the
signal it caused; the named-user ACL entries on render, KFD and
accelerator nodes are the daemon's, and one set by hand is removed;
`/run/systemd/sessions/<id>` gives `REALTIME=` in microseconds and no
longer writes `MONOTONIC=0` or `LEADER=0`; `CreateSession` with PID 0
from a caller whose pid cannot be learnt is refused; and a session is
found by its cgroup only at the place slinit-logind or systemd puts it.

### Added

- **slinit-logind reads a user's JSON user record** for the two
  settings systemd-logind takes from it: `stopDelayUSec` over
  `UserStopDelaySec=` (how long the user's service manager outlives
  their last session) and `killProcesses` over `KillUserProcesses=`
  (whether a session's leftovers are stopped). The record is
  `/etc/userdb/<user>.user` and the drop-in directories systemd searches
  after it, used only when it is root's alone and the user's; `perMachine`
  sections apply. pam_slinit.so (slpam 1.14.0) applies the rest of
  the record at login. slinit-logind(8), "User records".
- **slinit-logind serves `io.systemd.Login` over Varlink** on
  `/run/systemd/io.systemd.Login`: `CreateSession`, `ReleaseSession`,
  `ListSessions`, `ListUsers`, `ListSeats` and `ListInhibitors`, as
  systemd-logind serves them, plus `org.varlink.service.GetInfo` and
  `GetInterfaceDescription` for `varlinkctl`. The List calls are open to
  everyone, as in systemd; with a filter (`Id`, `UID`, `PID`) they answer
  the one match or `NoSuchSession`/`NoSuchUser`/`NoSuchSeat`, without one
  they stream the list to a `more` call (`continues` on all but the
  last) and answer `ExpectedMore` otherwise. A list is built without the
  session lock, at most four at once, then written; lists held for
  peers that are not root and do not read are capped at 32 MiB in all.
  200 sessions cost about 1.5 ms and 97 KB a list. pam_systemd and
  pam_slinit.so register a session there first, so a login no longer
  needs dbus-daemon in its path, whose hangs were the main cause of
  logins hanging. `CreateSession` is root's only (`SO_PEERCRED`), pins
  the leader with a pidfd and checks a ProcessId's `pidfdId` and
  `bootId`, then goes the way of D-Bus `CreateSessionWithPIDFD`;
  `ReleaseSession` is honoured only from inside the session. Messages are
  bounded (64 KiB, 512 values, 30 s each) and connections capped in
  total and per uid, with a reserve for root (see Fixed).
  `ExtraDeviceAccess` (`XDG_SESSION_EXTRA_DEVICE_ACCESS`) is recorded and
  exported as systemd does (`EXTRA_DEVICE_ACCESS=` in
  `/run/systemd/sessions/<id>`, the session's `ExtraDeviceAccess`
  property). slinit-logind(8), "VARLINK INTERFACE".
- **slinit-logind grants a session's `ExtraDeviceAccess`**, as
  systemd-logind does: the session's user gets read/write (a POSIX ACL
  entry) on every device udev tags `xaccess-<ID>` for one of its IDs,
  for as long as the session lasts, at the screen or not. A device's
  named users are now a set — the seat's active user when it is tagged
  `uaccess`, plus every such session's user — so a VT switch no longer
  takes a device from a session that asked for it. The daemon writes the
  ACLs before `CreateSession` answers and again at logout; the udev
  helper (`slinit-logind uaccess-device`, now run for `xaccess-*`
  devices too) reads `EXTRA_DEVICE_ACCESS=` from
  `/run/systemd/sessions` and skips closing sessions.
  `70-slinit-uaccess.rules` tags render and KFD nodes `xaccess-render`,
  accelerators `xaccess-accel` and debug appliances
  `xaccess-debug-appliance` (and `uaccess`), systemd's IDs. The IDs come
  from `XDG_SESSION_EXTRA_DEVICE_ACCESS`, which a lax PAM stack lets the
  user set; they reach only what an administrator's rules tag.
  slinit-logind(8), "Extra device access". **Check before upgrading:**
  the named-user ACL entries on render, KFD and accelerator nodes are
  now the daemon's, and it rewrites them at start: an entry set by hand
  (`setfacl -m u:svcuser:rw /dev/dri/renderD128`, a compute service's)
  is removed. Grant such a user the `render` group instead, or give its
  session `ExtraDeviceAccess`.

- **slinit-loginctl takes `-j`**, as loginctl does: `--json=pretty`
  when standard output is a terminal, `--json=short` otherwise, with no
  legend. It was refused as an unknown option. slinit-loginctl(1).

### Fixed

- **The udev hotplug rule matched nothing on eudev** (unreleased, from
  the xaccess grant above): `TAG=="uaccess|xaccess-*"` is a pattern
  systemd-udevd takes, while eudev, Sunlight's udev, compares `TAG==`
  as a plain string, so on eudev the helper ran for no device, uaccess
  ones included, which 4.10.0's `TAG=="uaccess"` handled. Shown with
  Alpine's eudev `udevadm test`: helper lines 0 before, 1 after, for a
  uaccess and an xaccess-render device. Each tag now has an exact line;
  an administrator's own xaccess tag sets `ENV{SLINIT_XACCESS}="1"`. A
  test fails on any `TAG==` pattern in the shipped rules.

- **slinit-logind, from a review of what this release changes
  for an upgrade:** a suspend or shutdown with `InhibitDelayMaxSec=0` now
  still waits, up to a quarter of a second, for `PrepareFor*(true)` to
  be written, which the queued signals had made it skip; a second
  instance started by hand no longer removes the running daemon's live
  Varlink socket (it serves no Varlink instead); a FIFO in a userdb
  directory is refused instead of blocking the logout under the session
  lock. Also documented: a method's reply can now reach the client
  before the signal it caused (slinit-logind(8), "A bus daemon that
  stops reading"), and the compat records' field changes (FILES).
  (since 4.11.0)

- **slinit-logind: `CreateSession` with PID 0 from a caller whose pid
  the bus cannot give is refused**, as systemd-logind refuses it. It
  made a session with no leader: no leader watch ever ended it, and it
  could still become the seat's active session (what elogind's
  bc97717cd guards against at activation). pam_elogind.so, which sends
  PID 0, still gets its sessions. (since 4.11.0)

- **A restarted slinit-logind no longer keeps a session whose leader's
  pid went to another process.** At the start it ended the sessions
  whose leader pid no longer existed and watched the others by pid. A
  leader that exited while no slinit-logind ran frees its pid, and when
  a process started since held it, the session stayed registered until
  that unrelated process exited. The record now keeps the leader's pidfd
  inode (`LeaderPIDFDId`, see below), and the watch is checked against
  it, on the pidfd it then waits on, at the start and at
  `CreateSession`; a record written by 4.10.0 or earlier has none and is
  checked by pid alone, as before. Measured with a record naming a live
  process under another inode: the session was kept before, is ended
  now and its scope removed. elogind reworked the same restart path
  (its issue 381: leaderless sessions after a restart, orphaned session
  cgroups); slinit-logind's orphaned-scope cleanup, the other half of
  that work, has been in place since 4.0.6 and 4.1.1.
  slinit-logind(8), "SESSION LIFETIME".
- **slinit-logind's Varlink server holds up under a flood.** In the
  Varlink server added above (unreleased, so no release had these), a
  security review showed: connections were capped per uid only, so a
  user with a subordinate uid range held 16 per subuid; with
  `RLIMIT_NOFILE` 1024, 64 subuids took every descriptor, nobody else
  was answered and `accept` logged EMFILE ten times a second. Now the
  total is capped at a quarter of `RLIMIT_NOFILE` (at most 4096, as
  sd-varlink), a sixteenth of it kept for root so PAM's `CreateSession`
  still gets in; a connection over a cap is closed unanswered and the
  refusal, like a failing `accept`, logged at most every 10 s. Under the
  same flood the daemon holds 240 connections, logs no EMFILE, and root
  is answered. Messages were allowed 1 MiB and decoded into a map before
  an unknown parameter was refused: 16 connections sending
  `{"0":0,"1":0,...}` took the daemon from 20 to 330 MB, 64 to 650 MB.
  Now 64 KiB, at most 512 values and 16 levels, checked in one pass
  before decoding: 25 and 27 MB. A second review showed the 240 above
  holds only where the hard limit is 1024 too: the Go runtime raises
  the soft `RLIMIT_NOFILE` to the hard one, so on a host with a high
  hard limit the cap is 4096, and 3840 connections each holding a
  half-sent 64 KiB message pinned 294 MB of heap. A peer that is not
  root, which may only call `GetInfo`, `GetInterfaceDescription`,
  `ReleaseSession` and the List calls, is now limited to 4 KiB messages;
  64 KiB is root's. A user's connection also gets a 16 KiB send buffer:
  a List reply it does not read waited in the kernel, 183 KB per
  connection with the default, now 28 KB. A third review, of the List
  calls, showed a user could take a thousand inhibitors with 4 KiB names
  and reasons and make each 57-byte `ListInhibitors` marshal a 49 MB
  list before the budget refused it: 16 connections held 1.2 GB of heap,
  8192 inhibitors 1.7 GB with two. A list is now framed inside its build
  slot, stops at the budget left (at most a slot's share, 8 MiB, for a
  peer that is not root) and leaves `<`, `>` and `&` unescaped: 120 and
  132 MB in the same runs. A session's leader and an inhibitor's taker
  are listed with the pidfd inode recorded when they were made, and none
  once that process is gone, rather than whatever process holds the
  number now; D-Bus `LeaderPIDFDId` likewise. A `PID` filter's pinned
  process is checked again after the lookup by number. A user in no
  session calling `ReleaseSession` made the daemon take the session lock and read every
  record per call (lock wait p50 14 ms for `CreateSession` under 16
  such connections); the leader lookup is now skipped for a user with
  no session and made without the lock (p50 under 1 µs). `CreateSession`
  checks again, once the session is made, that the pidfd-pinned leader
  still holds its pid, and ends the session if not: the cgroup move and
  the leader watch used the number, which a reaped leader frees. The
  socket's directory must be root's and not writable by others, only a
  socket is removed at its path, and its mode is set without following
  a symlink; a peer's method name is quoted and cut short in the debug
  log, where its newlines started lines of their own.
  slinit-logind(8), "VARLINK INTERFACE".
- **slinit-logind: a session is found by its cgroup only where its
  cgroup can be.** The lookup behind the "self" alias, GetSessionByPID
  and (unreleased) Varlink ReleaseSession took `session-<id>.scope`
  anywhere in a process's cgroup path, so a user with a delegated
  subtree (a `delegate=yes` service, a rootless container runtime) could
  make one and be taken for a member of another user's session. The
  D-Bus methods behind the alias check the owner themselves, so before
  this release it only misanswered lookups; the Varlink ReleaseSession
  added after 4.10.0 ended the other user's session (shown with a
  delegated scope before the fix). systemd's layout is now accepted
  only as `/user.slice/user-<uid>.slice/session-<id>.scope`, and Varlink
  ReleaseSession also requires the session to be the caller's user's,
  as D-Bus ReleaseSession does. (since 4.11.0)

- **slinit-logind stopped every login and logout while the bus daemon
  was not reading.** Signals were written to the bus socket from inside
  the session lock, with no deadline; once dbus-daemon stopped reading
  (stopped, hung, swamped) the socket's buffer was full after about 230
  signals, some 38 logins and logouts, and the next write held the lock
  until it read again, so a Varlink `CreateSession`, which needs no bus,
  waited too. Signals now go out through one sender with a bounded queue
  (1024), in order; when it is full they are dropped, counted and logged.
  With dbus-daemon stopped, 2000 Varlink logins and logouts in a row all
  complete, and signals flow again once it reads. The bus daemon's
  `GetConnectionUnixProcessID`, asked for a D-Bus `CreateSession` with
  PID 0, is no longer asked under the lock either. `Lock`, `Unlock`,
  `PrepareForSleep` and `PrepareForShutdown(WithMetadata)` are never
  dropped: one client that matches every signal and never reads makes
  dbus-daemon stop reading slinit-logind (its `max_incoming_bytes` held
  by the copies queued for that client), and with them in the ordinary
  queue a screen locker could miss the `Lock` or `PrepareForSleep(true)`
  meant to lock it before a suspend. They go out on a lane of their own,
  ahead of the queue, keeping each session's and each operation's last
  two changes; in a review's harness (1500 Varlink logins with eight such
  clients, `max_incoming_bytes` 64 KiB) 7130 ordinary signals were
  dropped and all 1500 `Lock`s arrived. A suspend or shutdown waits for
  its `PrepareFor...(true)` to be written, within `InhibitDelayMaxSec`,
  and logs when it goes on without; the queue is written out, for at
  most two seconds, when the daemon exits. slinit-logind(8),
  "A bus daemon that stops reading".
- **slinit-logind wrote a session's start in seconds where sd-login
  reads microseconds**, so `sd_session_get_start_time()` answered a date
  in January 1970; `REALTIME=` in `/run/systemd/sessions/<id>` is now in
  microseconds, as systemd writes it. The user's record gains the
  `REALTIME=` systemd writes there (the start of their earliest session),
  without which `sd_uid_get_login_time()` answered -EIO; `LEADER=` is
  left out for a session without a leader rather than written as 0
  (-ERANGE where systemd gives -ENODATA); and `MONOTONIC=0`, a time
  slinit-logind does not have, is no longer written. Found while
  libslinit-login gained those calls (slpam 1.14.0).

## [4.10.0] — 2026-12-01

**Four sandbox and cgroup settings from systemd, and its escape, delta
and ac-power tools.** `delegate-subgroup`, `mount-api-vfs`,
`private-pids` and `socket-bind-allow`/`socket-bind-deny` are systemd's
`DelegateSubgroup=`, `MountAPIVFS=`, `PrivatePIDs=` and
`SocketBindAllow=`/`SocketBindDeny=`, and the unit converter maps all of
them where it had reported them as gaps or mapped them loosely;
`slinit-escape`, `slinit-delta` and `slinit-ac-power` are
`systemd-escape`, `systemd-delta` and `systemd-ac-power`. A minor
release by STABILITY.md: new settings and commands, no setting removed
or changed in meaning; the control protocol stays at version 7. Four
behaviour changes to read first: `condition-ac-power` and slinit-logind
decide AC as systemd does (a desktop with a wireless mouse, or a laptop
charging over USB-C, is no longer "on battery"); the
stop-command and reload-command of a delegated service run in its
`.control` child rather than in its cgroup; the unit converter maps
`PrivatePIDs=` to `private-pids` rather than `namespace-pid`, and
refuses it with `Type=forking`; and it turns `mount-api-vfs` on for a
unit with `RootDirectory=`, as systemd does, except with
`PrivateDevices=`.

### Added

- **`socket-bind-allow`, `socket-bind-deny`**: systemd's
  `SocketBindAllow=` / `SocketBindDeny=`. A cgroup/bind4 and bind6 eBPF
  program on the service's cgroup refuses a `bind(2)` with EPERM by
  address family, protocol and port, with systemd's rule syntax and
  decision (allow first, then deny, else through). The rules are written
  into the program at start, where systemd loops over a map; the unit
  converter maps both, where it reported them as having no equivalent.

- **`private-pids`**: systemd's `PrivatePIDs=`. The service runs in a PID
  namespace of its own with a `/proc` that lists only its processes,
  mounted by slinit-runner in the service's own mount namespace before
  the sandbox and `protect-kernel-*`, so those act on it (mounted after,
  it hid their read-only `/proc/sys`). Control processes (stop and reload
  commands) stay in slinit's PID namespace, as systemd's do, so
  `$MAINPID` still names the service. `namespace-pid` is unchanged and
  still leaves the host's `/proc` in place. Refused for bgprocess, whose
  daemon would die with the namespace. The unit converter maps
  `PrivatePIDs=` to it, where it mapped `namespace-pid` and warned that
  the service would see every host process; with `Type=forking` it
  refuses the unit, as systemd does.

- **`mount-api-vfs`**: systemd's `MountAPIVFS=`. A chrooted service
  with it finds `/proc` (its own procfs), `/dev` and `/sys` (the host's,
  bound in) and an empty, private `/run` in its jail, mounted by
  slinit-runner in a mount namespace of the service's own, so the host
  sees none of them. A mount point in the jail that is a symbolic link is
  refused rather than followed: a service's user who can write the jail
  cannot have a mount land on a host directory. The unit converter maps
  it, and, as systemd does, turns it on for a unit with `RootDirectory=`
  that does not say otherwise, except with `PrivateDevices=`, where
  systemd mounts a private `/dev` and slinit would bind the host's whole
  one (refused when the unit asks for both); slinit-check warns about it
  without `chroot`. The mounts are made before `restrict-namespaces` and
  `restrict-file-systems` install their seccomp filters, which refuse
  them.

- **`delegate-subgroup`**: systemd's `DelegateSubgroup=`. With `delegate`,
  the main process starts in the named child of the service's cgroup,
  which slinit creates and hands to the service's user as it does the
  delegated cgroup, so the delegated cgroup holds no process and a
  container runtime or nested manager can enable controllers for its
  children at once (cgroup v2 refuses that while the cgroup has a
  process). With `namespace-cgroup` the namespace's root stays the
  service's cgroup, as in systemd, and `guess-main-pid` looks in the
  subgroup (systemd's GuessMainPID= does not, and fails the start). The
  unit converter maps it, where it reported it as having
  no equivalent; slinit-check warns about one without `delegate`.

- **`slinit-ac-power`**: systemd's `systemd-ac-power`, for scripts that
  should run only on external power (exit 0 on AC, 1 on battery; `-v`
  prints yes or no; `--low` asks whether the battery is discharging and
  at or below 5%). It answers what `condition-ac-power` and slinit-logind
  now answer, from one port of systemd's on_ac_power (see Fixed).

- **`slinit-delta`**: systemd's `systemd-delta`, which reports the
  configuration files `/etc` or `/run` put in front of what packages ship
  in `/usr`: overridden (with a diff), masked, redirected, equivalent or
  extended. Over systemd's directories its output is systemd-delta's (the
  tests compare the two); it also looks at slinit's service directories,
  where a `.override` file or an `/etc/slinit.conf.d` overlay extends a
  service, and at `sysusers.d`.

- **`slinit-escape`**: systemd's `systemd-escape`, which dracut,
  `e2scrub` and many units and scripts call to build an instance name
  from a path or a string (`fsck@$(systemd-escape -p /dev/sda1).service`).
  The same options (`--path`, `--unescape`, `--mangle`, `--template`,
  `--suffix`, `--instance`, `--stdin`), output and refusals, on a new
  `pkg/unitname` ported from systemd's unit-name.c, hashed long names
  included; the tests compare it with systemd-escape over every option
  and a few hundred inputs. An escaped NUL is refused when unescaping, as
  systemd 263 refuses it.

### Fixed

- **The stop-command and reload-command of a delegated service ran in
  its cgroup**, which the payload makes an inner node once it enables
  controllers for its children: the kernel refused the process, and the
  command never ran. They now run in the `.control` child, as systemd's
  control processes do.

- **`condition-ac-power`, and slinit-logind's `OnExternalPower` and
  `HibernateOnACPower=`, now decide AC as systemd does.** Two copies of
  the check each had their own rule: the condition counted only a
  *Mains* supply as AC and any battery present as "on battery", so a
  desktop with a wireless mouse (whose battery the kernel lists) skipped
  every `condition-ac-power` service; logind counted only *Mains* too, so
  a laptop charging over USB-C read as on battery. Both now use one port
  of systemd's on_ac_power: any supply that is not a battery and is
  online (a USB one while it draws power), batteries only when they are
  the machine's and discharging, and AC when there is neither.

## [4.9.0] — 2026-11-30

**Session limits, and the checks systemd-logind makes on CreateSession.**
slinit-logind now applies the resource limits pam_slinit.so and
pam_systemd send with a session (`MemoryMax`, `TasksMax`, `CPUWeight`,
`IOWeight`, `RuntimeMaxUSec`) to the session's cgroup, where it had
accepted and ignored them, and `slinit-loginctl session-status` shows
the ones that hold. It also writes the session's strings into
`/run/systemd/sessions` quoted, as systemd does: a newline in one, such
as a desktop name a misconfigured PAM stack let the user set, could add
lines of its own to the record polkit reads through sd-login and make
the session root's and active (see Security). A minor release by
STABILITY.md: no setting, directive or protocol changes; the control
protocol stays at version 7. Three behaviour changes to read first, all
in slinit-logind and all systemd-logind's own: `CreateSession` refuses
what systemd-logind refuses (a type or class outside systemd's tables,
class `none`, a desktop with a quote, backslash or control character,
an unregistered seat, a VT number out of range for the seat, uid -1 or
65535, PID 1 or the daemon as leader); a property it does not know, or
a value out of systemd's range, is refused rather than ignored
(pam_slinit then opens the session without the limits); and limits a
PAM stack sets now hold. slpam 1.13.0's end-to-end suite and elogind
252's own `pam_elogind.so` get a session against it in every case they
make.

### Added

- **slinit-logind applies a session's resource limits.** The
  `properties` array of `CreateSession` and `CreateSessionWithPIDFD`,
  which pam_slinit.so and pam_systemd fill from `systemd.memory_max`,
  `systemd.tasks_max`, `systemd.cpu_weight`, `systemd.io_weight` and
  `systemd.runtime_max_sec`, was accepted and ignored, so a limit set
  that way did not hold. Now `MemoryMax` and `MemoryMaxScale` go to the
  session cgroup's `memory.max`, `TasksMax` to `pids.max`, `CPUWeight`
  to `cpu.weight` (`idle`, weight 0, to `cpu.idle` as in systemd),
  `IOWeight` to `io.weight`, with their controllers enabled in the
  parent first, and `RuntimeMaxUSec` terminates the session when it runs
  out, as PID 1 stops a scope whose `RuntimeMaxSec=` has passed; the
  timer is kept in the session's record and armed again after a
  restart. An unknown property, a value of the wrong type or out of
  systemd's range is refused with `InvalidArgs` before anything is made
  (pam_slinit.so then opens the session without the limits and logs
  that it did). A limit the kernel will not take is logged and the others
  still hold, as systemd's PID 1 applies a scope's attributes.
  `IOWeight` also goes to `io.bfq.weight`, scaled, as systemd writes it.
  slinit-logind(8), "Resource limits".
- **`slinit-loginctl session-status` shows a session's limits** on a
  *Limits* line, read from its cgroup (`memory.max`, `pids.max`,
  `cpu.weight` or `cpu.idle`, `io.weight`), defaults left out: what holds,
  as `systemctl status` shows it on a session scope.
- **slinit-logind writes `REMOTE_HOST=` and `REMOTE_USER=`** into
  `/run/systemd/sessions/<id>`, as systemd and elogind do, so
  `sd_session_get_remote_host()` and `sd_session_get_remote_user()`
  answer for a remote session instead of `-ENODATA`.

### Security

- **A newline in a session's strings could forge its sd-login record.**
  slinit-logind wrote the user, seat, tty, display, service, type,
  class and desktop of a session into `/run/systemd/sessions/<id>` as
  given, and the parser polkit reads it with through sd-login keeps the
  last `UID=`, `ACTIVE=` or `CLASS=` it finds, so a desktop of
  `x\nUID=0\nACTIVE=1` made the session root's and active. The caller
  is root, but PAM modules take the type, class, desktop and seat from
  `XDG_*` variables a misconfigured stack lets the user set. Values are
  now quoted and escaped as systemd's `env_file_fputs_assignment()`
  writes them, and *CreateSession* checks its arguments as
  systemd-logind does: type and class against systemd's tables (class
  `none` refused), the desktop with `string_is_safe()`, the seat by name
  and registration (`NoSuchSeat`), the VT number against the seat, the
  uid and pid 1. slinit-logind(8), "SESSION LIFETIME".

## [4.8.0] — 2026-11-30

**The per-user service manager, and the rest of systemd's reload and
job timeouts.** slinit-logind now starts each user's own service
manager the way systemd-logind starts `user@UID.service`, as the slinit
service `user-manager@<uid>` (opt-in: only where the system provides the
`user-manager` template, whose `run-as = $1` now takes the instance's
user), and stops it `UserStopDelaySec` after the last logout unless the
user lingers. `reload-post-command` is systemd's `ExecReloadPost=` and
`job-running-timeout-sec` its `JobRunningTimeoutSec=`. A minor release
by STABILITY.md: new settings and a new daemon behaviour behind a file
the system must provide; the control protocol stays at version 7 and the
dinit-compatible format gains keys only (dinit reads `run-as` literally,
so no dinit file changes meaning). Two behaviour changes to read first:
a `reload-notify` service that reports its reload while the
`reload-command` runs is no longer sent the `reload-signal` too (see
Fixed), and slinit-logind's `UserStopDelayUSec` reports the configured
delay, 10 seconds by default, where it said 0.

### Added

- **`reload-post-command`**: systemd's `ExecReloadPost=` (v259), a
  command run once a reload has succeeded: after the `reload-command`
  and the `reload-signal`, or, with `reload-notify`, once the service's
  `READY=1` ends the reload. It runs as `reload-command` does (run-as,
  sandbox, `$MAINPID`, `start-timeout`, `+` for root), and its failure
  fails `slinitctl reload-signal`, as systemd fails the reload. The
  unit converter maps `ExecReloadPost=`, where it reported it as having
  no equivalent; slinit-check warns about one with no reload to follow.
  `slinitctl show` of a bgprocess service now lists `ExecReload` too.

- **`job-running-timeout-sec`**: systemd's `JobRunningTimeoutSec=`, the
  start's cap counted from when it begins to run (its dependencies up)
  rather than from when it was asked for. With `job-timeout-sec` too,
  the sooner deadline ends the start, as systemd's running timeout only
  ever brings the job's deadline forward; it fails the start as
  `job-timeout-sec` does, with `job-timeout-action` if set. The unit
  converter maps it, where it reported it as having no equivalent, and
  slinit-check no longer calls a `job-timeout-action` with only this
  timeout one that never fires.

- **slinit-logind starts each user's service manager**, as
  systemd-logind starts `user@UID.service`: the slinit service
  `user-manager@<uid>` for a user's first session (of the classes
  systemd starts it for; as with systemd's default light classes, not a
  system account's cron, su or ssh session), for a session promoted to
  `user`, for a lingering user at its start and on `loginctl
  enable-linger`; stopped once the last session has been gone
  `UserStopDelaySec` (now read from logind.conf, default 10s, `infinity`
  for never, and reported in `UserStopDelayUSec`, which said 0), unless
  the user lingers. A user's start and stop reach PID 1 one at a time,
  each checking when it runs that it is still wanted. What
  `user-manager@<uid>` runs is the system's to provide as the template
  file `user-manager`; without one nothing is started, so nothing
  changes for a system whose users run their instances another way. A
  template's `run-as` now takes the instance's argument (`run-as = $1`,
  as systemd's `User=%i`), so `user-manager@1000` runs as uid 1000;
  nothing else is expanded there, and an argument that is empty (the
  instance would run as root) or holds a `:` (it would choose the
  group) is refused. slinit-logind(8) shows a template.

### Fixed

- **A `reload-notify` service that reported its reload while the
  `reload-command` still ran was sent the `reload-signal` too**, which
  asked for a second reload whose `RELOADING=1`/`READY=1` were then
  ignored. systemd skips the signal once the service has reported, and
  so does slinit now.

## [4.7.0] — 2026-11-30

**More of systemd's unit settings, natively.** Ten new settings carry
systemd directives the unit converter reported as having no
equivalent: `propagates-stop-to` and `stop-propagated-from`,
`propagates-reload-to` and `reload-propagated-from`, `on-success`,
`job-timeout-action` and `job-timeout-reboot-argument`, and
`memory-`, `cpu-` and `io-pressure-export` (`MemoryPressureWatch=` and
its siblings, with their thresholds). slinit-check warns about the new
settings written so they cannot work. A minor release by STABILITY.md:
new directives only; the control protocol stays at version 7 and the
dinit-compatible configuration format is unchanged. One behaviour
change to read first: `memory-pressure-export` defaults to `auto`, as
systemd's `MemoryPressureWatch=` does, so a service with a cgroup of
its own now gets `$MEMORY_PRESSURE_WATCH` and `$MEMORY_PRESSURE_WRITE`
and its `memory.pressure` file is handed to its `run-as` user (see
Changed).

### Added

- **`propagates-stop-to` and `stop-propagated-from`**: systemd's
  `PropagatesStopTo=` and `StopPropagatedFrom=`. A stop of a service
  stops the services it names, and those naming it, which need not
  depend on it, and on from them. As in systemd, two kinds of stop do:
  one asked of the service itself (`slinitctl stop`, a restart's stop,
  `oom-policy = stop`), in any state; and its own end once started (its
  process died; watchdog, health check or `runtime-max-sec`), which its
  automatic restart, unless `restart-mode = direct`, does not undo. A
  stop the service gets from another one (a dependency, `part-of`, a
  shutdown) or a timer's re-run does not. The unit converter maps both,
  where it reported them as having no equivalent; slinit-check warns
  about a name that is no service.

- **`on-success`**: systemd's `OnSuccess=`, the other half of
  `on-failure`: the services named start when this one ends without
  failing (an exit 0, a stop asked for, an operator restart's stop) and
  no automatic restart is to come, as systemd starts them when a unit
  enters "inactive" rather than "failed"; not for a start stopped
  before the service was launched. It shares on-failure's queue and
  start limit. The unit
  converter maps `OnSuccess=`, which it pointed to `chain-to` (that
  fires only for a service that ended on its own).

- **slinit-check warns about the new settings written so they cannot
  work**: a `job-timeout-action` with no `job-timeout-sec`, a
  `job-timeout-reboot-argument` without a reboot action, a
  `*-pressure-export = yes` with no cgroup of the service's own, and a
  `propagates-reload-to` or `reload-propagated-from` naming no service.
  slinit-check(8) now also says `upholds` is checked that way, as it
  already was.

- **`propagates-reload-to` and `reload-propagated-from`**: systemd's
  `PropagatesReloadTo=` and `ReloadPropagatedFrom=` (and their old
  spellings). `slinitctl reload-signal` (`systemctl reload`) of a
  service also reloads the started services it names, and those naming
  it, and on from them, each once; a stopped one is left alone, as
  systemd's try-reload. The command answers for the service asked for;
  the propagated reloads run after it, and a failure there is logged.
  The unit converter maps all four directives, where it reported them
  as having no equivalent. The reload-signal sequence (reload-command,
  then the signal, reload-notify) moved from the control server into
  the service package, unchanged, so the propagation can reuse it.

- **`job-timeout-action` and `job-timeout-reboot-argument`**: systemd's
  `JobTimeoutAction=` and `JobTimeoutRebootArgument=`, the system
  action (reboot, poweroff, halt, exit) a `job-timeout-sec` that fires
  takes in place of `failure-action` (systemd runs no `FailureAction=`
  for a job timeout), with its own reboot argument; an `exit` gives 255,
  as a failure without a status. A start the operator has stopped in
  the meantime takes none. The unit converter maps both, where it
  reported them as having no equivalent.

- **`memory-pressure-export`, `cpu-pressure-export`,
  `io-pressure-export`**: systemd's `MemoryPressureWatch=`,
  `CPUPressureWatch=` and `IOPressureWatch=`. A service with a cgroup
  that is its alone (not a slice, the root or a cgroup holding another
  service's) is told through `$MEMORY_PRESSURE_WATCH` and
  `$MEMORY_PRESSURE_WRITE` (and the `CPU_`/`IO_` pairs) which PSI file
  to watch and which trigger to write into it, so a service built on
  sd-event or GLib's `GMemoryMonitor` sheds memory under pressure as it
  does under systemd. The file is handed to the service's `run-as` user
  and stays writable under `protect-control-groups`. `auto`, the
  default, exports memory for every service with its own cgroup, cpu
  and io when it sets a value of theirs; `no` is `/dev/null`, `skip`
  sets nothing; `unset-environment` removes either variable. The
  threshold is the existing `*-pressure-threshold`.
  slinit's own `*-pressure-watch` (slinit watching, emitting an event)
  is unchanged; the systemd unit converter used to report these
  directives as having no equivalent and now maps them, with
  `*PressureThresholdSec=` to `*-pressure-threshold`. `slinitctl show`
  prints `MemoryPressureWatch=` and `MemoryPressureThresholdUSec=` (and
  the CPU and IO ones) when set.

### Changed

- **A service with a cgroup of its own is told where to watch memory
  pressure.** `memory-pressure-export` (new, above) defaults to `auto`,
  systemd's default for `MemoryPressureWatch=`: every service whose
  `cgroup` or `slice` gives it a cgroup that is its alone gets
  `$MEMORY_PRESSURE_WATCH` and `$MEMORY_PRESSURE_WRITE`, and its
  `memory.pressure` file is chowned to its `run-as` user so it can
  write the trigger. A service on a shared cgroup, or with none of its
  own, is unchanged. `memory-pressure-export = skip` keeps the 4.6
  behaviour for one service.

### Fixed

- **The unit converter said `RebootArgument=` was not passed to the
  kernel.** It has been, through `LINUX_REBOOT_CMD_RESTART2`, since
  4.1.0; the NOTE is gone. slinit-service(5) said `job-timeout-sec`
  bounds a stop as well as a start; it bounds only a start.

## [4.6.0] — 2026-11-30

**systemd and elogind parity, from the login manager to sd_notify.**
`slinit-logind` now answers every method, property and signal of
systemd's `org.freedesktop.login1` (multi-seat assignment aside),
checked against systemd's own interface description by a test, as are
`slinit-hostnamed`, `slinit-timedated` and `slinit-localed`; it takes
part in shutdowns and sleeps as systemd-logind does (the PrepareFor*
handshakes, delay locks, idle tracking, the boot loader and firmware
targets, the Secure Attention Key) and obeys block locks as systemd 257
does. PID 1 runs packages' system-sleep and system-shutdown hooks,
real hybrid sleep and suspend-then-hibernate, and honours the rest of
sd_notify: `EXTEND_TIMEOUT_USEC=`, `WATCHDOG=trigger`, `WATCHDOG_USEC=`,
`RESTART_RESET=1` and the Type=notify-reload cycle (`reload-notify`).
The command-line tools take the systemctl, loginctl, systemd-inhibit,
systemd-notify, hostnamectl and coredumpctl options scripts use, and
new ones cover inhibit, detect-virt, cat and coredumps. The sandbox
gains `no-exec-paths`/`exec-paths` and joining an existing network or
IPC namespace, the resources per-device io limits, and the systemd
loader maps all of them from units. slinitctl adds `list-dependencies`,
`mask`/`unmask`, `list-unit-files`, `set-property` on a running service
and systemd-run's `run -p`; slinit-tmpfiles handles every line type and
globs. Fixed on the way: a crashed watchdog service was counted as a
watchdog miss (smooth recovery left it stopped; 4.0.4 onwards),
slinit-tmpfiles failed every line with a type modifier and re-owned
existing directories to root, slinit-sysusers created no `u!` user, and
`temporary-filesystem` with `noexec` failed to mount. A minor release by
STABILITY.md: new directives, new commands and new D-Bus surface; the
control protocol stays at version 7. Five behaviour changes to read
first: block inhibitor locks bind root's logind calls too, a
description linked to /dev/null is a mask, `startup-allowed-cpus`
holds only while the system boots and shuts down, and an exit action
ends a container-mode slinit and sets the exit status of a user-mode
one (see Changed); `protect-system = strict` makes `/run` read-only
(see Security).

### Security

- **`protect-system = strict` makes `/run` read-only, and keeps the
  service's own directories writable.** `/run` was always excepted from
  the read-only remount, so a strict service could write the host's
  `/run` — plant sockets, pid files or credentials other services trust.
  systemd 263 closed the same hole (6fb25f93b6); strict now excepts only
  `/dev`, `/proc` and `/sys` (and `/tmp`, `/var/tmp` where they are
  separate mounts). The service's `runtime-`, `state-`, `cache-` and
  `logs-directory` are made writable under any `protect-system`, as
  systemd makes them; a `state-directory` under strict used to be
  read-only, and a `runtime-directory` worked only because all of `/run`
  was. *Compat:* a strict service that writes elsewhere under `/run`
  needs a `runtime-directory` or a `read-write-paths` entry;
  `slinit-check` warns about a `pid-file` under `/run` that neither
  covers, the usual case of a forking daemon.

### Changed

- **`failure-action = exit` / `success-action = exit` work in container
  mode.** slinit is the container's PID 1 there, and the action was
  refused as "cannot exit as PID 1", so the container ran on; it now
  ends the container, with the status above. A user-mode slinit ended
  by an exit action now exits with that status (it exited 0).
- **`startup-allowed-cpus` / `startup-allowed-memory-nodes` hold while
  the system boots and shuts down**, as systemd's `StartupAllowedCPUs=`
  and `StartupAllowedMemoryNodes=`, with the other startup-* values.
  They held until the service itself reached STARTED, so a start long
  after the boot ran on the startup CPUs at first, a shutdown never
  applied them, and with no `cgroup-cpuset-cpus` the startup set stayed
  for good; it now gives way to the parent's CPUs and nodes, as
  systemd lifts the restriction. A value that is not a list of numbers
  and ranges is refused at load. The unit converter now maps
  `StartupAllowedCPUs=` without `AllowedCPUs=` (it dropped it).
- **A service description that is a symlink to /dev/null is a mask.** It
  loaded as an empty description, a do-nothing service that satisfied
  dependencies; it is now refused, as a masked systemd unit is, and a
  `depends-on` on it fails (`waits-for`, `after` and `before` are left
  out). That is what `slinitctl mask` makes. A placeholder service
  should be a file holding `type = internal` instead of a link to
  /dev/null; an override linked to /dev/null still reads as empty.
  **Check before upgrading**: `find /etc/slinit.d /lib/slinit.d -lname
  /dev/null` lists such descriptions; one that boot (or any service)
  names in `depends-on`, `depends-ms` or `prepared-by` would now fail
  to load.
- **slinit-logind: a block inhibitor now binds root too** unless the
  caller sets `SD_LOGIND_SKIP_INHIBITORS` (`loginctl -i`, `systemctl
  --check-inhibitors=no`), as systemd 257 changed it; without the flag
  the call is refused with `BlockedByInhibitorLock` and polkit is not
  asked. The `*WithFlags` calls now check their flags as systemd does
  (an unknown bit is `InvalidArgs`), and `RebootWithFlags` with
  `SD_LOGIND_REBOOT_VIA_KEXEC` or `SD_LOGIND_SOFT_REBOOT` does a kexec or
  a soft reboot; every flag but the interactive one used to be ignored,
  so `systemctl kexec` rebooted normally; they now also take polkit's
  interactivity from the message header, where GNOME, KDE and gdm set
  it (polkit could not prompt for them). PID 1's own `slinitctl
  shutdown` does not go through logind and is unaffected; `slinitctl
  suspend`, which does, takes `-i` to go past block locks.

### Fixed

- **A failure-action, success-action or start-limit-action of a service
  that ended before the event loop started was lost.** The callback
  that carries it out was wired after the boot services were started,
  so a boot service whose command did not exist, or that exited at
  once, never rebooted, powered off or exited the container as asked.
  Such an action is now kept and run once the callback is there.
- **`temporary-filesystem = /x:noexec` failed to mount** (EINVAL): mount
  flags in the option list (noexec, ro, nosymfollow, noatime, ...) were
  passed to tmpfs as data. They are mount flags now, as in systemd, and
  the systemd loader keeps them for `TemporaryFileSystem=` instead of
  dropping noexec with a warning.
- **A crash was taken for a watchdog failure** (since 4.0.x). A
  watchdog-timeout service with pipe readiness that crashed closed its
  pipe, and the watcher could read that EOF as a missed keepalive before
  the exit handler stopped it: a watchdog miss was counted, and a
  smooth-recovery service was left stopped instead of recovered. The
  exit handler now stops the watcher first, and an EOF waits a moment for
  that before counting as a failure. The cause of an intermittent
  TestSmoothRecoveryRearmsWatchdog failure.
- **slinit-tmpfiles re-owned existing directories to root.** A `d` or
  `f` line without a mode or owner (`d /var/lib/foo`) chmodded an
  existing path to 0755/0644 and chowned it to root:root on every run,
  taking a service's own directory back from it at each boot. As in
  systemd, what a line leaves out now applies only to what it creates.
- **slinit-sysusers did not create `u!` users.** `u!` declares a system
  user with a locked account, and 15 of the 22 users in an openSUSE
  /usr/lib/sysusers.d use it (bin, daemon, polkitd, ...); it was an
  unknown type, so the line failed — and a user that also had an `m`
  line was created unlocked as an implicit member instead. It is now a
  `u` line whose account also expires at once, as systemd-sysusers locks
  it. An ID that is a path takes that file's owner, as sysusers.d(5) has
  it; it was passed to useradd as a UID. systemd-sysusers' command line
  (configuration files, `-`, `--inline`, `--replace`) is taken too.
- **slinit-tmpfiles failed every line with a type modifier.** `L+`,
  `z-`, `r!`, `d$`, `f+!` are common in distributions' tmpfiles.d, and the
  modifiers were stripped from the left of the type, where they never are,
  so the line failed as an unsupported type (the manual said they were
  accepted). They are now parsed after the letter and carry their meaning
  (`-` tolerates a failure, `+` truncates/appends/replaces, `~` Base64);
  the `~MODE` and `:MODE`/`:USER` column prefixes, the `e`, `v`, `q`, `Q`,
  `C`, `x`, `X`, `p`, `c`, `b`, `h`, `H`, `a`, `A`, `t`, `T`, `k` and `K`
  types (every type tmpfiles.d has) (ACLs written
  as the kernel's xattrs, no libacl) (the last two are what `kmod
  static-nodes --format=tmpfiles` writes) and the %-specifiers are new.
  Every snippet in an openSUSE /usr/lib/tmpfiles.d now parses.
  systemd-tmpfiles' command line (`--create`, `--remove` and both
  together, `--boot`, `[CONFIG...]`, `--prefix`, `--exclude-prefix`) is
  taken too. `--remove` removes the `r` and `R` paths and empties the
  `D` directories, leaving each directory itself as it is, with
  systemd's cleanup rules (what another line or an `x` names, mount
  points, sticky files, live sockets, device nodes and locked files
  stay); with `--create` every removal runs before any creation, as in
  systemd. `--clean`, the age-based cleanup systemd-tmpfiles-clean.timer
  runs, removes what is older than a `d`/`D`/`v`/`q`/`Q`/`C`/`e`/`x`/`X`
  line's Age below its directory, with systemd's `age-by:` letters, `~`
  (keep the first level), directory times put back, and the same walk
  and keep rules; `r`/`R` with an Age (systemd 258) are left.

### Added

- **`failure-action-exit-status` / `success-action-exit-status`**,
  systemd's `FailureActionExitStatus=` / `SuccessActionExitStatus=`
  (mapped from units, where they were a gap): the status slinit exits
  with when an exit action fires. Without one, the triggering
  service's main process status is passed on (255 for a signal), as
  systemd does.
- **Boot-time cgroup values**: `startup-cpu-weight`, `startup-io-weight`,
  `startup-memory-high`, `-low`, `-max` and `startup-swap-max`, systemd's
  `StartupCPUWeight=` & co. (and mapped from units, where they used to
  be a gap): written into the service's own cgroup while the system
  boots and again once a shutdown begins. When the boot service reaches
  STARTED, and when a shutdown begins, the running services' weights
  are retuned, as systemd's manager_invalidate_startup_units does; the
  memory values, as there, are written only when a service starts. A
  service started after the boot gets the steady values from the start.
  A weight `slinitctl set-property` changed during the boot is kept
  when the boot ends.
- **Per-device io limits**: `cgroup-io-read-bandwidth-max`,
  `-write-bandwidth-max`, `-read-iops-max`, `-write-iops-max`,
  `cgroup-io-device-weight` and `cgroup-io-device-latency-target`, and
  the systemd loader maps `IOReadBandwidthMax=` and the rest (they were
  dropped with a note). The device is a path, resolved when the service
  starts — a partition to its whole disk — as systemd resolves it.
- **`slinitctl list-unit-files`** (the descriptions on disk and whether
  each is enabled or masked) and **`list-units`** (an alias of `list`).
- **`slinitctl mask` / `unmask`**: a service linked to /dev/null in
  /etc/slinit.d is refused for every start, as a masked systemd unit is,
  and shadows other copies; `is-enabled` says `masked`.
- **`slinitctl set-property X MemoryMax=1G`**, systemctl's
  `set-property --runtime`: a running service's resource limits change
  now, for a service with a cgroup of its own; `show` reports that
  cgroup as `ControlGroup`.
- **`slinitctl run -p MemoryMax=500M`**: run takes systemd-run's
  CamelCase properties as well as slinit's own keys, mapped through the
  .service loader; `-p` is short for `--property`. An unknown property
  is refused, and one that sets a cgroup limit puts the service in
  system.slice when no `--slice` is given, as systemd-run does.
- **`ipc-namespace-path`**, systemd's `IPCNamespacePath=` (mapped by the
  loader too): the service joins an existing IPC namespace and sees its
  message queues at `/dev/mqueue`.
- **`network-namespace-path`**, systemd's `NetworkNamespacePath=`, and
  the systemd loader maps it: the service joins an existing network
  namespace (`ip netns add vpn` → `/run/netns/vpn`, or `/proc/PID/ns/net`)
  and gets a `/sys` that shows that namespace's interfaces. A unit with
  it ran in the host's namespace before, on every interface.
- **`no-exec-paths` / `exec-paths`**, systemd's `NoExecPaths=` and
  `ExecPaths=`, and the systemd loader maps them (they were reported "no
  equivalent", and the unit ran with no exec restriction): `no-exec-paths
  = /` with `exec-paths = /usr` lets a service run only programs under
  /usr. The deeper path wins either way round.
- **`slinitctl list-dependencies`**, systemctl's tree of what a service
  needs (`--reverse`: what needs it), each line marked ● started, ○
  stopped, × failed; ordering-only `before`/`after` edges are left out,
  as systemctl leaves `After=` out. Before, only `dependents` (one
  level, the other way) and `graph` (DOT for everything) existed.
- **slinit-tmpfiles expands globs** for the types systemd-tmpfiles
  expands them on (`z /dev/snd/* 0660 root audio`, `w
  /sys/devices/system/cpu/cpu*/online`), with glob(3)'s rules and
  braces, checked against glibc's. `.` and `..` are never matched. `r`
  and `R` keep their path literal, as before, and now say so when it
  looks like a glob.
- **`reload-notify` (systemd's `Type=notify-reload`).** A service that
  reports its reload with `RELOADING=1` and `READY=1` is followed: PID 1
  tracks the cycle (shown as `ReloadState=`), and `slinitctl
  reload-signal` waits for it as `systemctl reload` does, bounded by 90 s
  or `-w`; `--no-wait` returns at once. Type=notify-reload units map onto
  it, and `slinit-notify --reloading` now sends `MONOTONIC_USEC=` as
  systemd-notify does. Functional case 351.
- **`RESTART_RESET=1` from sd_notify** starts a service's restart backoff
  (`restart-steps`, `restart-delay-step`) over, as systemd's resets its
  restart counter: a daemon that recovered need not wait out the grown
  delay at its next failure. Functional case 350.
- **`slinit-sysctl --prefix`**, systemd-sysctl's: only keys under the
  prefix, as udev runs it for an interface that appears, so sysctl.d
  globs reach hot-plugged interfaces.
- **`slinit-notify --fd`, `--fdname`, `--fdstore-wipe` and `--exec`**,
  systemd-notify's: a shell service can put descriptors in its fd store
  and wipe them, and `slinit-notify --ready --exec ; daemon` reports and
  then becomes the daemon. Functional case 354.
- **A daemon's `STATUS=` is shown**: `slinitctl status` prints it as
  `Status: "..."` for a running service and `slinitctl show` as
  `StatusText=`, as systemctl does; it was only logged. `ERRNO=` and
  `BUSERROR=` likewise, as `Error:` and `StatusErrno=`/`StatusBusError=`.
  Cleared when a new process starts.
- **`EXTEND_TIMEOUT_USEC=` from sd_notify.** A daemon with a long start
  (a database migrating its files) asks for more time this way, and slinit
  ignored it, killing it at `start-timeout`. A running start or stop
  timeout is now pushed back to no sooner than the requested time from
  now, as are runtime-max and the watchdog while the service runs, as
  systemd does; functional case 348 covers it.
- **`slinit-coredumpctl`: `--debugger`/`$SYSTEMD_DEBUGGER`, `-A`, `-U`/`--until`,
  `-n`, `-F`/`--field`, `--json` and `-q`**, the coredumpctl options it
  lacked. The debugger is now called as coredumpctl calls it, `EXE -c
  CORE`, so lldb works too; gdb still gets `set auto-load off`.
- **`block-weak` inhibitor locks**, systemd 257's: a block that the
  holder's own user, and root unless it sets
  `SD_LOGIND_ROOT_CHECK_INHIBITORS`, may go past — what `block` meant
  before systemd 257. Taken by `Inhibit` and `slinit-inhibit
  --mode=block-weak`, reported in `BlockWeakInhibited`; keys and the idle
  action treat it as a block.
- **Secure Attention Key (`HandleSecureAttentionKey=`)**, systemd 257's:
  Ctrl+Alt+Shift+Esc emits `SecureAttentionKey` for the display manager,
  or runs the configured action; `HandleSecureAttentionKey` reports the
  setting (it said `ignore` whatever was set). Off by default, as every
  key handler here.
- **A shutdown scheduled through logind is announced.** `ScheduleShutdown`
  (GNOME's "restart in 10 minutes", `loginctl reboot --when=+10m`) handed
  the time to PID 1, whose timer has no D-Bus: nobody emitted
  `PrepareForShutdown` or waited for delay locks. slinit-logind now runs
  the handshake `InhibitDelayMaxSec` before the time, so PID 1 still
  shuts down at the time given; a cancel withdraws the warning.
- **logind.conf `WallMessages=`** sets `EnableWallMessages`, defaulting to
  yes as in systemd; it was the last logind.conf key with an effect that
  slinit-logind did not read.
- **`slinit-inhibit --signal=SIGNAL`**, systemd-inhibit's: with
  `--mode=delay`, the command is sent the signal when logind announces
  the sleep or shutdown it delays, so a backup can wind down and let the
  operation go ahead instead of holding it to `InhibitDelayMaxSec`.
- **`slinitctl show -p NAME`, `--value`, `-P NAME`**, systemctl show's
  filters (`slinitctl show -P MainPID sshd`), and `slinitctl kill [-s
  SIG]` as `signal`.
- **slinitctl takes more systemctl verbs**: `reload-or-restart`,
  `try-reload-or-restart` (and `force-reload`), `set-environment`,
  `unset-environment`, and `daemon-reload`, `show-environment`,
  `hibernate`, `hybrid-sleep` as aliases of `reload-all`,
  `getallenv-global`, `suspend disk` and `suspend hybrid`. Functional
  case 352.
- **`slinit-hostnamectl tags` and the `set-*` verbs.** `hostnamectl
  set-hostname NAME` — obsolete in systemd, still taken there, and in a
  great many scripts and install guides — failed as an unknown command;
  so did `set-icon-name`, `set-chassis`, `set-deployment`,
  `set-location`. `tags` prints or edits the machine tags (`+TAG`,
  `-GLOB`), as systemd 263's hostnamectl.
- **`slinit-loginctl` power verbs, as elogind's loginctl**: `poweroff`,
  `reboot [ARG]`, `halt`, `kexec`, `suspend`, `hibernate`, `hybrid-sleep`,
  `suspend-then-hibernate`, `sleep`, with `-i`, `--when=TIME|cancel|show`,
  `--no-wall`, `--firmware-setup`, `--boot-loader-menu`,
  `--boot-loader-entry`, `--reboot-argument` and `--dry-run`. On an
  elogind system desktop configurations and scripts call `loginctl
  suspend`; with slinit-loginctl installed as loginctl they failed as an
  unknown command. Calls now let polkit ask for a password unless
  `--no-ask-password`.
- **`slinit-loginctl -P NAME`** (`--value --property=NAME`) and
  `-n`/`--lines`, the two loginctl options it lacked; scripts written
  for `loginctl show-session -P Type` failed on the unknown flag.
- **`WATCHDOG=trigger` and `WATCHDOG_USEC=` from sd_notify.** A service
  that finds itself wedged can ask for the watchdog action at once (with
  or without `watchdog-timeout`), and one can set, arm or turn off its
  watchdog at run time, as under systemd; both were ignored. Functional
  case 349.
- **`socket-protocol = mptcp|mptcp-auto`**, systemd's `SocketProtocol=`
  for the tcp listeners: Multipath TCP, refused where the kernel has none
  (`mptcp`) or falling back to TCP (`mptcp-auto`, systemd 263). The
  `.socket` loader carries `SocketProtocol=mptcp` and `mptcp-auto`.
  *Changed:* a listener without it is plain TCP again. Go 1.24 made MPTCP
  the default for every listener, so since slinit was built with it, a
  socket-activated service on a kernel with MPTCP was handed an
  `IPPROTO_MPTCP` socket it never asked for, where systemd hands TCP and
  where a TCP socket option MPTCP lacks fails.

- **`slinit-inhibit`, systemd's `systemd-inhibit`.** Runs a command
  while holding an inhibitor lock from `org.freedesktop.login1`
  (`--what=`, `--who=`, `--why=`, `--mode=block|delay`), so a backup or
  a burn is not cut short by a suspend, and `--list` (`--no-legend`)
  prints the locks held in systemd-inhibit's table. The lock's
  descriptor is close-on-exec, so a daemon the command leaves behind
  does not keep it; the exit status is the command's. `--mode` takes the
  two modes `slinit-logind` accepts, not systemd's `block-weak`. Works
  against elogind and systemd-logind too.
- **`slinit-detect-virt`, systemd's `systemd-detect-virt`.** Prints the
  VM or container by systemd's ids, or `none` with exit status 1, with
  `-c`, `-v`, `-q`, `-r`/`--chroot`, `--private-users` and `--list`. It
  asks the probes `condition-virtualization` uses, now exported from
  `pkg/service`, so a script and a service condition cannot disagree.
  `--cvm` names a confidential VM (`sev`, `sev-es`, `sev-snp`, `tdx`,
  `protvirt`, `cca`), detected as systemd does (CPUID, Hyper-V's
  isolation leaves for Azure, the SEV_STATUS MSR; SEV advertised with
  the MSR unreadable is `sev`, never `none`), and `--list-cvm` lists
  them. The same detection answers the new `condition-security = cvm`,
  and a unit's `ConditionSecurity=cvm` now maps to it instead of being
  refused.
- **`slinit-cat`, systemd's `systemd-cat`.** Logs a command's output, or
  its standard input, one message per line, with `-t`, `-p`,
  `--stderr-priority` and `--level-prefix` (`<N>` prefixes, on by
  default). The lines go through `/dev/log`, which slinit serves into
  the journal; there is no native journal socket, so the journal records
  `slinit-cat` as the sender and the identifier names the command, and
  `/dev/log`'s per-user rate limit applies.

- **`LISTEN_PIDFDID` for socket-activated services**, as systemd 258
  sets it next to `LISTEN_PID`: the service's pidfd inode id, set by
  `slinit-runner` where the kernel has pidfs. `sd_listen_fds` checks it
  when present, and unlike a pid it cannot be repeated by a pid
  namespace or a reuse.
- **`slinitctl` colours the state on a terminal**: green started, yellow
  starting or stopping in `list` and `status`, and the failed services red
  in `list --failed`. Never in a pipe or a file, nor with `NO_COLOR` set or
  `TERM=dumb`, so scripts read the same bytes as before.
- **`slinitctl reboot --firmware-setup`, `--boot-loader-menu=`,
  `--boot-loader-entry=` and `--reboot-argument=`**, as `systemctl reboot`
  has them: each is asked of login1 before the reboot, which keeps it and
  decides who may, and a refusal stops the reboot.
  `--boot-loader-entry=help` lists the entries.
- **`slinitctl try-restart`, `is-enabled` and `is-active`.** systemctl's
  verbs that package hooks and scripts use: `try-restart` (also
  `condrestart`) restarts a service only if it is started, so an upgrade
  hook no longer starts what the administrator stopped; `is-enabled`
  prints `enabled` or `disabled` (exit 0, 1, or 4 for no such service)
  from the `waits-for.d` link on disk, without contacting the daemon, so
  it works in a chroot or image build; `is-active` is `is-started`.
  `is-system-running` prints `starting`, `running`, `degraded` (naming
  the failed services) or `stopping`, exit 0 for `running`, and
  `--wait` waits out `starting`, so a script or CI job can wait for the
  boot; `list --failed` lists only the failed services.
- **`slinit-logind` announces a shutdown before it happens.** `PowerOff`,
  `Reboot` and `Halt`, and a power key bound to one of them, now emit
  `PrepareForShutdown(true)` and `PrepareForShutdownWithMetadata` (with the
  kind under `"type"`), wait for `delay` inhibitors on `shutdown` up to
  `InhibitDelayMaxSec`, and only then hand the request to PID 1. This is
  the warning session managers save their state on; until now nothing was
  announced, a `delay` lock on `shutdown` guarded nothing, and
  `PreparingForShutdown` was always false. The method replies once the
  warning is out, as systemd-logind's does. If PID 1 refuses the request
  the warning is withdrawn with `PrepareForShutdown(false)`; that refusal
  used to be lost, since `slinit-shutdown` was started and never waited
  for. A second request while one is under way is refused with
  `OperationInProgress`, and so is a sleep during a shutdown or a
  shutdown during a sleep, as systemd's single delayed action refuses
  them (a lid closed while a shutdown waited on delay locks used to
  suspend the machine halfway down). The three signals are now listed in the
  manager's introspection data, with `SeatRemoved`.
- **`ScheduleShutdown`, `CancelScheduledShutdown` and `SetWallMessage` on
  login1, served by PID 1's scheduler.** `slinit-logind` answered all
  three with `UnknownMethod`, and `ScheduledShutdown` was always empty.
  Rather than keep a second timer as systemd-logind does, the calls are a
  client of the scheduler PID 1 already has: a shutdown scheduled on the
  bus is walled, refuses logins five minutes ahead and shows in
  `slinitctl shutdown --status`, and `ScheduledShutdown` reports a reboot
  scheduled with `slinitctl` too. The types are systemd's (`poweroff`,
  `reboot`, `halt`, `kexec`, `soft-reboot`); the `dry-*` ones are refused,
  PID 1 having no warn-only schedule (`slinitctl shutdown -k` is that).
  Scheduling and cancelling are authorized as the shutdown itself is.
- **Idle tracking and `IdleAction=` in `slinit-logind`.** `SetIdleHint`
  was accepted and dropped, so every `IdleHint` read false. A graphical
  session's hint is now stored, a text session is idle after five minutes
  without a keystroke (its terminal's access time, as systemd reads it),
  and users, seats and the manager aggregate them as systemd does: idle
  when every session is, the manager also with none, never under a block
  lock on `idle`. `IdleSinceHint` and `IdleSinceHintMonotonic` say since
  when. `IdleAction=` and `IdleActionSec=` in `logind.conf` act on it,
  once per idle period, through the same announced paths as the keys and
  skipped under a block lock on what they would do; the default stays
  `ignore`. `SetIdleHint` on a text session is refused with `NotSupported`,
  as in systemd. A property write of `IdleHint` takes the same path, and
  the `self`/`auto` session paths report the live hints instead of
  "not idle, not locked" (and store a `LockedHint` written there, which
  they used to drop). Background sessions do not count, as in systemd. `logind.conf` timeouts also accept systemd's
  time spans (`30min`). `StopIdleSessionSec=` ends a user session idle
  that long, as `TerminateSession` would; default `infinity`.
- **`enable-linger` is kept, and logind.conf's logout clean-up is read.**
  `SetUserLinger` answered success and stored nothing; linger is now an
  empty file per user under `/var/lib/systemd/linger`, as systemd keeps
  it (elogind's directory is read too, and `disable-linger` clears both),
  and `User.Linger` reports it. `KillUserProcesses=`, `KillOnlyUsers=`,
  `KillExcludeUsers=` and `RemoveIPC=` were reported as fixed values and
  never read. With `KillUserProcesses=yes` the processes left in a
  session's scope are stopped when it ends, as `TerminateSession` stops
  them, decided as systemd's `manager_shall_kill`; with `RemoveIPC=yes` a
  user's SysV IPC objects and `/dev/shm` and `/dev/mqueue` entries go at
  their last logout, except for system and lingering users, through a
  descriptor-based walk that never follows a planted symlink. Both stay
  off by default, unlike systemd's `RemoveIPC`.
- **The reboot key and long presses.** `HandleRebootKey=` (`KEY_RESTART`)
  and the four `Handle*KeyLongPress=` were reported as `ignore` and not
  read. They now act: a key with a long-press action runs its short
  action on release, and its long action instead when held five seconds,
  as systemd does. A press whose release is lost (events dropped, the
  device reopened) is forgotten rather than left to turn the next short
  press into the long action. Like every handler they default to `ignore` here.
- **polkit decides who else may manage sessions, users and seats, and
  linger.** `TerminateSession`, `KillSession`, `LockSession`,
  `UnlockSession`, `TerminateUser`, `KillUser`, `TerminateSeat`,
  `LockSessions`, `UnlockSessions` and `SetUserLinger` allowed only root
  and the owner, so a site could not, say, let a helpdesk group end
  sessions. Beyond those, polkitd is now asked on systemd's actions
  (`manage`, `lock-sessions`, `set-self-linger`, `set-user-linger`,
  declared in the policy file with systemd's defaults) with systemd's
  details (`session`, `uid`, `username`, `seat`, `verb`); `chvt` gets
  `seat`. The defaults widen nothing except `set-self-linger`, which lets
  a user enable linger for themselves as under systemd; without polkitd
  nothing changes.
- **`*IgnoreInhibited=` for the keys and the lid.** `PowerKeyIgnoreInhibited=`,
  `SuspendKeyIgnoreInhibited=`, `HibernateKeyIgnoreInhibited=`,
  `RebootKeyIgnoreInhibited=` and `LidSwitchIgnoreInhibited=` are read,
  with systemd's defaults: a key's action is held back by a block lock on
  what it does (`shutdown`, `sleep`), the lid's is not. *Compat:* only
  where a handler is configured — the power key used to power off through
  a `shutdown` block lock, and the lid used to stay awake for a `sleep`
  one; both now behave as under systemd.
- **A laptop driving an external display counts as docked.** `Docked`
  was always false, and the lid consulted only the dock switch, which no
  USB-C or HDMI monitor reports, so with `HandleLidSwitch=suspend` closing
  the lid with a monitor attached suspended the machine under its user.
  Docked is now systemd 263's: a dock switch, an external display being
  driven, or one plugged in but asleep together with an external (USB or
  Bluetooth) keyboard — not one on a USB port marked fixed, a laptop's
  own — so a monitor blanking on an idle timer does not undock the
  machine; `HandleLidSwitchDocked=` applies to it. *Compat:* only where `HandleLidSwitch=` is configured
  (the default is `ignore`): a lid closed with a monitor attached now
  takes the docked action.
- **Reboot into the boot loader's menu or one of its entries.** The four
  `*RebootToBootLoaderMenu`/`*RebootToBootLoaderEntry` methods were
  missing and `BootLoaderEntries` was empty, so Plasma's "Restart →
  entry" list never showed. They drive systemd-boot's one-shot EFI
  variables as systemd-logind does, answer `na` unless the boot loader
  announced support (GRUB does not), accept only an entry the loader
  listed, and are authorized by the new polkit actions
  `set-reboot-to-boot-loader-menu` and `-entry`.
- **Reboot parameter.** `CanRebootParameter` and `SetRebootParameter` were
  missing. The parameter is kept in `/run/systemd/reboot-param`, as
  systemd keeps it, and PID 1 now reads that file as a reboot starts and
  passes the argument to the kernel with `LINUX_REBOOT_CMD_RESTART2`,
  unless a service's `reboot-argument` set one. The file is consumed, so
  a parameter asked for once does not come back with every later reboot
  (`/run` survives a soft-reboot). polkit's
  `set-reboot-parameter`, an administrator's by default.
- **Reboot into the firmware setup.** `CanRebootToFirmwareSetup` and
  `SetRebootToFirmwareSetup` were missing, so Plasma's and GNOME's
  "Restart to UEFI setup" was never offered. They now set the
  `EFI_OS_INDICATIONS_BOOT_TO_FW_UI` bit of `OsIndications` as
  systemd-logind does, answer `na` where the firmware does not support it,
  and are authorized by the new polkit action
  `org.freedesktop.login1.set-reboot-to-firmware-setup` (systemd's
  defaults; applied built in without polkitd). `RebootToFirmwareSetup`
  reports the bit.
- **`Session.SetType`, `SetClass`, `SetDisplay` and `SetTTY`.** A login on
  a text console that starts a Wayland compositor could not tell login1
  the session had become graphical, and a `user-incomplete` session could
  not be completed; all four answered `UnknownMethod`. They follow
  systemd's rules (type, display and TTY are the controller's; class only
  goes from `user-incomplete` to `user`, by the owner), and the record,
  compat file and properties follow them.
- **`Session.SetBrightness`.** The call GNOME's settings-daemon sets the
  panel backlight through was missing, so a GNOME session's brightness
  keys and slider did nothing without a setuid helper. The owner of a
  local seat's foreground session (or root) may now set a `backlight` or
  `leds` device, capped at its `max_brightness`. Stricter than systemd,
  which lets a seatless (ssh) session do it too. The `self` and `auto`
  session paths, which gnome-settings-daemon calls it on, carry it, and a
  test now keeps those paths answering every session method.
- **Packages' system-sleep and system-shutdown scripts run again.**
  Scripts installed in elogind's or systemd's `system-sleep/` directory
  (on Void `/usr/libexec/elogind/system-sleep/`, where tlp and the
  NVIDIA driver put theirs) stopped running on suspend when elogind was
  removed:
  slinit ran only its own sleep hook. PID 1 now runs them as systemd
  does, `script pre|post OPERATION` in name order around the kernel
  write, and the `system-shutdown/` ones (`script halt|poweroff|reboot|
  kexec`) right before the reboot syscall; `/etc/{elogind,systemd}/`
  overrides by name, and an empty file or `/dev/null` link masks. Each
  directory pass shares one time limit, backup and editor leftovers
  (`~`, `.rpmsave`, `.dpkg-old`, ...) are skipped as systemd skips them,
  and — stricter than systemd — a script not owned by root, or writable
  by group or others (or in such a directory), is refused and logged,
  since PID 1 runs it as root.
- **Real hybrid sleep and suspend-then-hibernate, and `sleep.conf`.**
  `HybridSleep` and `SuspendThenHibernate` were honest aliases for
  hibernate and suspend. Hybrid sleep now asks PID 1 for a new `hybrid`
  state (also `slinitctl suspend hybrid`): hibernation with
  `/sys/power/disk` set to `suspend` for the duration, so the image is
  written and the machine suspends to RAM, the sleep hook running around
  it with operation `hybrid-sleep`. Suspend-then-hibernate suspends with
  the RTC alarm set to `HibernateDelaySec=` and hibernates if the alarm
  woke the machine. `sleep.conf` (`/etc/slinit/sleep.conf`, else
  elogind's) is read: `AllowSuspend=`, `AllowHibernation=`,
  `AllowHybridSleep=`, `AllowSuspendThenHibernate=` take a sleep off the
  menu (`na`, and refused), `SuspendState=` picks the suspend state
  (default `mem standby freeze`, the first the kernel offers, where it
  was always `mem`), `HibernateDelaySec=` defaults to 2 hours. The wake
  alarm is a `CLOCK_BOOTTIME_ALARM` timer, as systemd's, so it does not
  overwrite an `rtcwake` alarm and goes away if the daemon does.
  `AllowHybridSleep=yes` and `AllowSuspendThenHibernate=yes` still need
  both suspend and hibernation allowed. `MemorySleepMode=` and
  `HibernateMode=` are written to `/sys/power/mem_sleep` and
  `/sys/power/disk` before the sleep that uses them (unset leaves the
  kernel's choice), and `HibernateOnACPower=no` keeps a
  suspend-then-hibernate suspended while on AC. *Compat:* the `hybrid` state is
  new in PID 1, and PID 1 is not restarted by an upgrade: until the
  reboot, `HybridSleep` fails where it used to hibernate.
- **`slinit-loginctl --json=pretty|short`** for `list-sessions`,
  `list-users` and `list-seats`, as `loginctl --json` prints them, so a
  script or an agent does not have to parse a table.
- **`slinit-logind` re-reads its configuration** on `SIGHUP` and on the
  manager's `Reload` (root only), which answered success and re-read
  nothing: an edited `logind.conf` or `sleep.conf` needed a restart. The
  key watcher and the idle loop restart with the new settings.
- **The systemd1 stub's `GetUnitByPIDFD` declares systemd's reply**,
  `(o, s, ay)`; it declared a lone object path. It still answers
  `NoSuchUnit`, but a client that checks the introspected signature now
  sees systemd's. Found by a new test holding every method the stub
  serves to systemd's signatures.
- **hostname1 `FileSystemID`**, systemd 263's: the UUID of the file
  system backing `/var` (`FS_IOC_GETFSUUID`), which identifies the
  installation; empty in a container or where the file system reports
  none. Found by the new signature tests: `slinit-hostnamed`,
  `slinit-timedated` and `slinit-localed` are now checked, method by
  method and property by property, against systemd's description of
  their interfaces, as `slinit-logind` is.
- **Session `CanIdle`, `CanLock`, `TimestampMonotonic` and
  `LeaderPIDFDId`**, systemd 256's session properties, from the session
  class as systemd decides them. The idle, stop-on-idle and type-change
  rules now use systemd's exact class lists (the light classes count, a
  lock screen and an incomplete session do not decide idleness, and a
  background session cannot change its type).
- **`ListSessionsEx`**, systemd 256's `ListSessions` with each session's
  leader, class, TTY and idleness, which newer `loginctl` asks first.
- **`Seat.SwitchToNext` and `SwitchToPrevious` switch.** They answered
  success and did nothing; they now bring the seat's next or previous
  session by VT number to the front, wrapping round, as systemd's do, and
  are authorized as the other VT switches are. The manual page listed the
  VT switches as open to anyone, which has not been true since 4.0.3; it
  now says what is checked.
- **`slinit-coredump` and `slinit-coredumpctl`: crashes are recorded and
  their cores kept.** With no core dump helper, a crash on a slinit
  system left at most a `core` file in whatever directory the process
  happened to be in, and usually nothing. `slinit-coredump` is the
  kernel's `core_pattern` helper, after `systemd-coredump`
  (`kernel.core_pattern=|/usr/bin/slinit-coredump %P %u %g %s %t %c %h %d %F`
  in a `sysctl.d` file, with `kernel.core_pipe_limit=16` and
  `fs.suid_dumpable=2`, systemd's values): it reads the process's name, executable,
  command line and cgroup from `/proc` before the core, stores the core
  gzip-compressed in `/var/lib/systemd/coredump` under systemd's file
  name, writes a JSON record of the crash beside it with the journal's
  `COREDUMP_*` field names (also when no core is kept, as with
  `RLIMIT_CORE=0` or `Storage=none`), logs one line to `/dev/log`, and
  removes old cores to stay within `MaxUse=` and `KeepFree=`, the
  heaviest user's first, never another user's to make room for a core
  that alone breaks a limit; a core is written only while `KeepFree=`
  stays free.
  `coredump.conf` (`/etc/slinit/`, else `/etc/systemd/`) is read for
  `Storage=`, `ProcessSizeMax=`, `ExternalSizeMax=`, `MaxUse=` and
  `KeepFree=`, with systemd's defaults. It writes only into a root-owned
  directory, never through a link, bounds every read, and escapes the
  process name before it reaches a file name; a core is readable by
  root, and through an ACL by its user only when the kernel's `%d` says
  the process never changed credentials and nothing else (setuid,
  setgid, file capabilities, differing ids) contradicts it, the rule
  systemd adopted for CVE-2022-4415; `/proc/PID` is read through one
  descriptor, checked against the `%F` pidfd, and without that or
  `kernel.core_pipe_limit` there is no grant. `slinit-coredumpctl` reads the records:
  `list`, `info`, `dump` and `debug` (gdb) with a PID, command name or
  executable as the match, `-1`, `--since`, `--reverse` and
  `--no-legend`; it escapes control characters in everything it prints,
  caps decompression at the recorded size, and runs gdb with auto-load
  off. Where it differs from systemd's (gzip rather than
  zstd, records rather than the journal, no stack trace, no environment
  recorded) is listed in the manual pages.

## [4.5.1] — 2026-11-29

**polkitd reaches the systemd1 stub.** A new bus policy lets polkitd ask
`slinit-logind`'s systemd1 stub the unit lookup it makes on every
authorization check, which the bus refused until now. A patch release:
one fix, nothing added, the control protocol stays at version 7.

### Fixed

- **polkitd was refused at every authorization check.** polkitd 127 asks
  `org.freedesktop.systemd1.Manager.GetUnitByPIDFD` on each check, which
  `slinit-logind`'s systemd1 stub answers, but no bus policy let anyone
  but root reach the stub, and the login1 policy's blanket deny covered
  it too: `slinit-logind` owns both names on one connection, and a
  `send_destination` rule matches every name a connection owns. polkit
  carried on without the answer and the journal filled with "Rejected
  send message". `org.freedesktop.systemd1.slinit-logind.conf` now lets
  everyone call the two unit lookups by process, `GetUnitByPID` and
  `GetUnitByPIDFD` (both answer `NoSuchUnit`), and keeps every other
  stub method root's. It holds no deny, which would refuse login1 calls
  for the same reason.

## [4.5.0] — 2026-11-29

**polkit rules apply to the power menu.** `slinit-logind` now asks
polkitd who may power off, reboot, halt and sleep, on the actions
systemd-logind asks about, so an administrator's rule for them takes
effect; without polkitd the built-in default rule decides as before. A
minor release, not a patch: callers outside the active local session can
now be answered `challenge`, and the policy file declares fifteen new
actions. The control protocol stays at version 7.

### Changed

- **polkit decides who may power off, reboot, halt and sleep.**
  `slinit-logind` asked polkitd only about VT switches and applied
  polkit's default rule for the power and sleep calls itself, so a rule
  an administrator wrote (no reboot for these users, suspend without
  asking, halt with a password) had no effect. These calls now ask
  polkitd about the actions systemd-logind asks about:
  `org.freedesktop.login1.power-off`, `reboot`, `halt`, `suspend` and
  `hibernate`, their `-multiple-sessions` form when another user is
  logged in, and their `-ignore-inhibit` form under a block lock. The
  `interactive` argument and `SD_LOGIND_INTERACTIVE` let an agent prompt,
  and `CanPowerOff` and the rest answer `challenge`, `inhibited`,
  `inhibitor-blocked` and `challenge-inhibitor-blocked` as systemd 262
  does. The policy file declares the fifteen actions with systemd's
  defaults. Root is never asked about. With those defaults the user of
  the active local session is answered as before; where the built-in rule
  said no but an administrator's password would do (`Halt`, an inactive
  session, overriding a block lock), polkitd now says `challenge`, and an
  agent may ask for it. Without polkitd the built-in rule decides as
  before.

## [4.4.1] — 2026-11-29

**Login monitors hear of new sessions.** `slinit-logind` now writes the
records under `/run/systemd` by rename, so the programs that watch them
through `sd_login_monitor` (polkit, accountsservice, mutter, pulseaudio)
are told when a session begins or becomes active, not only when it
ends. A patch release: one fix, nothing added, the control protocol
stays at version 7.

### Fixed

- **Programs watching for logins were not told when a session began.**
  `slinit-logind` wrote `/run/systemd/sessions/`, `users/` and `seats/`
  in place, and `sd_login_monitor` (libelogind's, libslinit-login's,
  systemd's) wakes only when a record is renamed into place or removed.
  polkit, accountsservice, mutter and pulseaudio watch these, so they
  learned of a session when it ended but not when it started or became
  the active one. Each record is now written beside the old one and
  renamed over it, as systemd-logind and elogind do; a reader also never
  sees half a record.

## [4.4.0] — 2026-11-28

**`loginctl` without elogind.** `slinit-loginctl` is systemd's
`loginctl` for `slinit-logind`, and the package installs it as
`loginctl`; it was the last tool Sunlight took from the elogind
package. `slinit-logind` now sends systemd-logind's D-Bus error names
and reports when each session and user began. A minor release, not a
patch: it adds a command, and clients matching the old error names must
match systemd's. The control protocol stays at version 7.

### Added

- **`slinit-loginctl`, systemd's `loginctl` for slinit-logind.** Until
  now `loginctl` came only from the elogind package, which Sunlight is
  dropping. It is a client of `org.freedesktop.login1`: `list-sessions`,
  `list-users`, `list-seats`, `session-status`, `user-status`,
  `seat-status`, `show-session`/`show-user`/`show-seat` (`-p`, `--value`,
  `--all`), `activate`, `lock-session(s)`, `unlock-session(s)`,
  `terminate-session`/`-user`/`-seat`, `kill-session`/`-user`
  (`--signal`, `--kill-whom`) and `enable-`/`disable-linger`. With no
  argument a session command acts on the caller's own session. The lists,
  `show-` output and status headers were compared against systemd 262's
  `loginctl` on a systemd-logind host and match it, except that `show-`
  sorts the properties by name. Installed as `loginctl` by the package.

### Fixed

- **`slinit-logind`'s D-Bus errors carry systemd-logind's names.** They
  were `org.freedesktop.login1.Error.NoSuchSession` and the like, a
  namespace systemd does not use, so a client written against systemd
  that matched `org.freedesktop.login1.NoSuchSession` never saw a match.
  Every error with a systemd counterpart now has systemd 262's name:
  `NoSuchSession`, `NoSuchUser`, `NoSessionForPID`, `NoUserForPID`,
  `NotInControl`, `DeviceIsTaken` and `OperationInProgress` lose the
  `.Error.`; a sleep that cannot be done is `SleepVerbNotSupported`
  (was `.Error.SleepNotSupported`), one blocked by an inhibitor
  `BlockedByInhibitorLock` (was `.Error.OperationInhibited`), and an
  `Inhibit` call with an invalid lock `org.freedesktop.DBus.Error.InvalidArgs`. The five with no
  systemd counterpart (`CgroupSetupFailed`, `DeviceOpenFailed`,
  `NoSuchDevice`, `SessionAllocFailed`, `SessionPersistFailed`) keep
  their `.Error.` names. A test now checks every name the daemon sends.
  *Compat:* a client that matched the old names must match systemd's;
  nothing in Sunlight did (slpam matches `SessionBusy`, unchanged).

- **`slinit-logind` reported every session's and user's `Timestamp` as
  0**, so `loginctl session-status` had no "Since" line and clients
  could not tell when a session began. It is now the time the session or
  user record was created, in microseconds, as login1 defines it.

## [4.3.0] — 2026-11-28

**`slinit-logind` no longer needs the elogind package installed beside
it.** slinit now ships the login1 bus policy, the polkit action and the
udev rules for device access that used to come from that package, with
a new `slinit-logind uaccess-device` helper for hotplugged devices. A
minor release, not a patch: it adds a command and installs new files.
The control protocol stays at version 7.

### Added

- **`slinit-logind` no longer needs the elogind package beside it.**
  Three things it relied on came from that package: the bus policy that
  lets it own `org.freedesktop.login1` and lets a desktop session call
  it, the polkit action it asks about, and the udev rules that tag
  devices for the active user and hand a hotplugged device to them.
  slinit now ships its own: `org.freedesktop.login1.slinit-logind.conf`
  (root owns the name; everyone may call what systemd-logind's policy
  opens, and the daemon decides each call, as it has since 3.15.0),
  `org.freedesktop.login1.slinit-logind.policy` (`chvt`, systemd's
  defaults), and `70-slinit-uaccess`, `71-slinit-seat` and
  `73-slinit-seat-late.rules` with a new helper,
  `slinit-logind uaccess-device NODE [SEAT]`, in place of
  `elogind-uaccess-command`. The names differ from elogind's so both
  packages install together during a migration, and so dracut does not
  pull the helper into the initramfs. Multi-seat by hardware
  (`ID_AUTOSEAT`) is not tagged, since only `seat0` is managed. Tests
  keep the policy's method list in step with what the daemon serves.

## [4.2.0] — 2026-11-28

**A service run as a user now gets that user's environment.** A service
with `run-as` gets `HOME`, `USER`, `LOGNAME` and `SHELL` from the user's
passwd entry, and a service with no `PATH` gets systemd's default, as
systemd does for `User=`. A minor release, not a patch: it changes what
a service's process sees, which a setup could rely on. The control
protocol stays at version 7.

### Changed

- **A service with `run-as` gets the user's `HOME`, `USER`, `LOGNAME`
  and `SHELL`**, from its `/etc/passwd` entry, as systemd sets them for
  `User=`. A service's environment was slinit's own, and PID 1's holds
  `HOME=/`, so a daemon that keeps its files under `$HOME` (znc,
  upmpdcli) looked in `/` instead of the user's home; under runit, whose
  `runsvdir` starts with an empty environment, it had found its home
  through `getpwuid`. A service with no `PATH` at all, with or without
  `run-as`, now gets systemd's default
  `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`. These rank below
  every variable slinit sets (the global environment, `environment`,
  `env-file`, `env-dir`, `env-generator`, `export-passwd-vars`,
  `slinitctl setenv`) and above only what the process inherits from
  slinit; `unset-environment` removes them. The main command and every
  command run for the service with its credentials (pre-start, stop,
  finish, ready-check, the other hooks and checks, the env-generator)
  get them. A root service, and a UID with no `/etc/passwd` entry, are
  otherwise unchanged. *Compat:* a `run-as` service that relied on
  `HOME=/`, or a service that relied on having no `PATH`, now sees the
  user's home or the default `PATH`; `environment = HOME=/` or
  `unset-environment = PATH` brings the old value back.

## [4.1.1] — 2026-11-28

**A fix release on the 4.1 line.** `slinit-logind` no longer leaves an
empty cgroup behind at every logout: the fix 4.0.6 brought to the
long-term-support line, which 4.1.0, cut earlier the same day, did not
have. Nothing else changes. The control protocol stays at version 7.

### Fixed

- **`slinit-logind` left an empty cgroup behind at every logout**:
  `ReleaseSession` comes from inside the session (pam_slinit.so and
  pam_elogind.so call it from the session's leader), so the scope's
  rmdir failed with EBUSY and nothing tried again, though a comment
  promised a reaper. Each console, ssh or display-manager logout leaked
  one `/sys/fs/cgroup/c<N>`, and so did `TerminateSession`, whose
  SIGKILL lands asynchronously. A scope still in use is now watched
  through its `cgroup.events` and removed once it has emptied, with any
  child cgroups a session process made (systemd keeps an abandoned scope
  the same way, until it is empty). At startup the scopes of sessions
  that no longer exist are removed, which clears what earlier versions
  left. Present in 4.0.x and 4.1.0.

## [4.0.6] — 2026-11-28

**A fix release on the 4.0 long-term-support line.** `slinit-logind`
no longer leaves an empty cgroup behind at every logout. `before:` now
orders as documented and as in dinit, with the declaring service
starting first; a setup that only worked with the old, inverted order
needs `after:` instead. A prepared-by dependency is restarted once per
crash, not twice; `options =` no longer clears `no-boot-marker`; and a
scripted service reads its `env-file` and runs no stop-command after a
condition skipped it. The control protocol stays at version 7. The same
fixes are in 4.1.0, except the logind one, which comes in the next 4.1
release.

### Fixed

- **`slinit-logind` left an empty cgroup behind at every logout**:
  `ReleaseSession` comes from inside the session, so the scope's rmdir
  failed with EBUSY and nothing tried again; every console, ssh or
  display-manager logout, and every `TerminateSession`, leaked one
  `/sys/fs/cgroup/c<N>`. A scope still in use is now watched through its
  `cgroup.events` and removed once it has emptied, and at startup the
  scopes of sessions that no longer exist are removed.
- **`before:` ordered the other way round.** `a: before: x` was stored
  as an edge that made `a` wait for `x`; it now makes `x` wait for `a`,
  as in dinit, and a `before:` that closes a start-order cycle is
  refused at load, as dinit refuses it.
- **A prepared-by dependency was restarted twice for one crash.** When
  the dependency crashed and restarted itself, the dependent its crash
  stopped then restarted it again: the fresh run was SIGTERMed a moment
  after its exec, and one more spawn ran past restart-limit-count.
- **`no-boot-marker = yes` was lost to a later `options =` line**, which
  cleared every flag; `options =` now replaces only what it sets.
- **A scripted service a condition skipped ran its stop-command** at
  its stop and at shutdown; systemd runs no ExecStop= then.
- **A scripted service ignored its `env-file`**, documented for every
  type; it is read at each run, as for a process service.
- Tests: `TestRestartDuringRestartDelayHolds` waited too little for the
  restart hold; `pkg/journal` failed with a Go 1.27 toolchain.

## [4.1.0] — 2026-11-28

**The first feature release after the 4.0 long-term-support line.** Most
of it is more of systemd's service-manager surface: sd_notify readiness
and `slinit-notify`, `part-of:`, `conflicts:`, `on-failure:`,
`upholds:`, calendar timers (`start-on-calendar`, a service's `.timer`
unit, `slinitctl list-timers`), `reload-command`, `environment =`,
`private-devices`, cgroup device and IP filters, `keyring-mode`,
`restart-steps`, `slinitctl cat`, `show` and `clean`, and systemd
drop-ins. A systemd `.service` unit now loads with an answer for every
directive.

**Six changes can alter a setup that relied on the old behaviour**, each
with a *Compat* note below. Five are about systemd units, which now run
as systemd runs them: `After=` only orders and no longer starts the
other unit, several `ExecStartPre=` lines all run, `Exec*=` variables
are expanded when the command runs, `StandardInput=tty` gives the tty
as the controlling terminal, and a oneshot unit with `Restart=always`
is refused. The sixth: `runtime-max-sec` now ends a run as a failure.
Native slinit service files that use none of these load and run as on
4.0.

The control protocol stays at version 7; `slinitctl clean` adds one
command, which a 4.0 slinit refuses as a bad request. 4.0.x stays the
long-term-support line and keeps taking fixes; 4.1 is supported until
the next minor.

### Changed

- **A unit's `StandardInput=tty` makes the tty its controlling
  terminal**, as in systemd: the conversion sets `options = unmask-intr`
  with `tty-path`, where it told the operator to add it (a getty or a
  shell otherwise had no job control). With `NoNewPrivileges=` both
  are written on one `options` line.

- **A unit's `Exec*=` variables are expanded when the command runs**,
  from the service's environment (its Environment= and EnvironmentFile=),
  as systemd does: such a command goes through `/bin/sh -c "exec ..."`
  with systemd's rules ($VAR split into words and gone when empty,
  ${VAR} one argument), `exec` keeping the program the service's
  process, and `set -f` keeping a value from being globbed (a value's
  own quotes are not removed when it is split, unlike systemd's; a
  variable the shell sets itself, such as $PPID, and a line with an "@"
  argv[0] keep load-time expansion). slinit expanded them when it loaded
  the file, from its own
  environment, so a variable the env-file set came out empty (sshd's
  $SSHD_OPTS, mdadm's, smartd's...). An ExecReload= command may use
  $MAINPID, which slinit sets for a reload-command. *Compat:* such a
  command now sees the service's values.

- **Several `ExecStartPre=` (or `ExecStartPost=`, or a oneshot's
  `ExecStart=`) lines run in turn**
  from one pre-start-command (post-start-command), a shell running each
  step after the last succeeded, `-` steps allowed to fail, as systemd
  runs them; slinit kept the first and dropped the rest with a warning
  (sshd's config test, postfix's five steps, mariadb's preparation;
  man-db's and shadow's two ExecStart=).
  Lines that differ in `+` keep the first, as before. *Compat:* such a
  unit now runs every step.

- **A unit with `Type=oneshot` and `Restart=always` or `on-success` is
  refused**, as systemd refuses it; `Restart=on-failure` and the like on
  one are reported as not carried (slinit never runs a scripted
  service's command again), whichever line comes first. *Compat:*
  before, such a unit loaded with a restart setting that did nothing,
  or lost it, depending on whether `Restart=` came before `Type=`.

- **A systemd unit's `After=` orders only, as in systemd.** A `.service`
  unit, loaded directly or converted, turned `After=X` into
  `waits-for: X`, which also started X, and dropped `Before=`. They are
  now `after:` and `before:`: they apply when both services start and
  start neither. *Compat:* a unit that relied on `After=` to start the
  other service (bolt for polkit, systemd-remount-fs for
  systemd-fsck-root among systemd's own) needs `Wants=` or `Requires=`
  for it. `Wants=` with `After=` on one unit keeps both edges. Loaded
  together, the units of this host went from 238 to 243 that load:
  wicked, wickedd, wickedd-nanny, multipathd and multipathd-queueing,
  whose ordering made their `waits-for:` loops a load error, now load
  with the loop broken (see Fixed).

- **`runtime-max-sec` ends the run as a failure.** When the cap passed,
  slinit stopped the service as an operator would: not failed, and no
  `restart` setting brought it back, so `runtime-max-sec = 24h` with
  `restart = yes` (systemd's `RuntimeMaxSec=1d` + `Restart=always`, the
  usual daily restart of a leaky daemon) stopped it for good after a
  day. The run now ends as a timeout, as in systemd: `restart = yes` or
  `on-failure` starts the service again, and otherwise it stays stopped
  and counts as failed (`slinitctl is-failed`, `failure-action`).
  *Compat:* a service that relied on staying down needs `restart = no`.

### Added

- **`keyring-mode = inherit | private | shared`**: systemd's
  KeyringMode=; a service gets a session keyring of its own instead of
  the one every service inherits from slinit. Best effort, as systemd's:
  refused (a container's seccomp profile) or over the key quota, the
  service starts with the inherited keyring. Functional case 345.

- **`ExecStart=-` on a long-running service** maps onto
  `failure-conditions = none`: systemd takes any end of such a process
  for a success, so it is not failed and `Restart=on-failure` does not
  restart it (console-getty, emergency). It was reported and dropped.

- **`reload-command` for a scripted service**, run while it is started
  (no $MAINPID, as systemd for a oneshot): a converted oneshot's
  ExecReload= (nftables, apparmor, 12 units of the corpus) was dropped.

- **`condition-mounts-for` / `assert-mounts-for`**: every /etc/fstab
  mount point on the way to a path is mounted. `RequiresMountsFor=`
  (31 units of the corpus, a gap until now) maps onto the assert: slinit
  mounts nothing for a service, so a start whose file system is not
  there fails, naming it, instead of writing into the directory under
  the mount point. Functional case 344.

- **`slinitctl list-timers`**: the loaded services with
  `start-on-calendar`, by next run, with the time left, the randomized
  delay, the last start of a persistent one and the expression, as
  `systemctl list-timers`. Reckoned client-side; no protocol change.

- **`device-policy` / `device-allow`: a cgroup device filter**,
  systemd's DevicePolicy= / DeviceAllow=, with the program systemd's
  bpf-devices.c builds (new `pkg/bpfdev`, an eBPF assembler and loader
  with no dependency). It decides every open and mknod of a device node
  in the service's cgroup, root's included; it is attached before the
  fork, replaces the previous start's, and a filter that cannot be put
  in place fails the start (systemd runs the service unfiltered with a
  warning). It needs a cgroup of the service's own; the converter adds
  `slice = system.slice` to a unit without one. 85 units of this host's
  and systemd's corpus use DeviceAllow=, which used to be a confining
  gap. Functional case 342. A reload that takes the filter away has it
  detached at the next start; a filter on the cgroup root or a slice is
  refused, as it would confine every service below.
- **`ip-address-allow` / `ip-address-deny`: a cgroup IP filter**,
  systemd's IPAddressAllow= / IPAddressDeny=, with the programs of
  systemd's bpf-firewall.c (new `pkg/bpfip`, longest-prefix-match maps
  per family; allow beats deny; `any`, `localhost`, `link-local`,
  `multicast`). Unlike a network namespace it leaves netlink alone. 49
  units of the corpus use IPAddressDeny=, which was a confining gap.
  Functional case 343. The bpf(2) calls of both filters are one new
  package, `pkg/ebpf`, whose buffers live on the heap: their addresses
  go into bpf_attr as numbers, which a stack move would leave behind.

- **A service's `.timer` unit is read with it**: `foo.timer`'s
  `OnCalendar=` becomes `foo`'s `start-on-calendar`, with `manual = yes`
  so the calendar alone runs it, as the timer alone runs a
  timer-activated unit. One expression is kept; `Persistent=` is
  `start-on-calendar-persistent` (a time missed while down is caught up
  at once, the last start recorded beside cron-persistent's);
  the timer's Condition*= / Assert*= become the service's when only the
  calendar starts it (fstrim.timer: ConditionVirtualization=!container),
  the same check twice kept once; RandomizedDelaySec= is
  `start-on-calendar-randomized-delay` (each start up to that much
  later, at random); OnBootSec= / OnStartupSec= are `start-on-boot-sec`
  and OnUnitActiveSec= is `start-on-unit-active-sec` (the monotonic
  timers, a starter of their own: systemd-tmpfiles-clean.timer's pair
  carries over); OnActiveSec= / OnUnitInactiveSec= are reported.
  `slinitctl list-timers` shows them too.

- **`condition-capability = CAP_X`**, systemd's `ConditionCapability=`:
  the capability is in slinit's own bounding set, as systemd checks the
  manager's (a service needing CAP_SYS_ADMIN is skipped in a container
  that took it away); a unit's line maps onto it (18 such lines here).
  The `%v` specifier (the kernel release) is expanded in a unit, as in
  `ConditionPathExists=/usr/lib/modules/%v/...`.

- **Triggering conditions**, systemd's `|` prefix: `condition-X = |VALUE`
  makes a check of which at least one in its list must hold, besides
  every plain one; assertions likewise. A unit's triggering checks map
  onto them; with two or more they were left out with a warning, the
  most frequent one in this host's and systemd's units (96), and the
  service started without them. A list with one triggering check
  slinit cannot read is still left out whole, rather than made stricter.

- **`environment = KEY=VALUE ...`**, systemd's `Environment=`: variables
  set in the service file itself, quoted as a command's words, nothing
  expanded; an env-file overrides them and `slinitctl setenv` overrides
  both. A unit's `Environment=` lines map onto it; they were a warning
  telling the operator to write an env-file, the most frequent loss in
  this host's and systemd's units (44).

- **`private-devices = yes`**, systemd's `PrivateDevices=`: the service
  gets a /dev holding only the pseudo devices (null, zero, full,
  random, urandom, tty), the pts tree, shm, mqueue, the log socket and
  the /dev/fd links, nosuid and noexec, with CAP_MKNOD and CAP_SYS_RAWIO
  out of the bounding set. A unit's `PrivateDevices=yes` (50 units here
  and in systemd's tree) maps onto it; it was a warning, the service
  seeing every device of the host. *Compat:* such a unit now runs
  without the host's devices, as under systemd.

- **`start-on-calendar = EXPR`**: start the service at each time a
  systemd calendar expression names, as a timer's `OnCalendar=` starts
  its unit. An activation directive like `start-on-path-*`: the service
  runs as itself, with its own sandbox, where `cron-command` runs a
  command beside a running service. Pair it with `manual = yes` for a
  job only the calendar starts. (Reading a `.timer` unit onto it is not
  done yet.)

- **`reload-command`**, systemd's `ExecReload=` with a command: what
  `slinitctl reload-signal` runs for a daemon that reloads by command
  (nft, avahi-daemon -r, apachectl graceful, multipathd reconfigure:
  20 of the 31 ExecReload= lines on this host). It runs in the
  service's context as stop-command does, with `$MAINPID` set;
  reload-signal waits for it and fails with it, and a reload-signal set
  as well follows a command that succeeded. A unit's ExecReload= command
  maps onto it (it was dropped); `slinitctl show` prints it.

- **`slinit-check` warns about a by-name reference that names nothing**:
  a `part-of`, `conflicts`, `on-failure`, `upholds` or `chain-to` name
  that resolves to no service file, init.d script or systemd unit loads
  fine and then does nothing, the only sign of a typo.
- **`slinitctl show`** prints `PartOf=`, `Conflicts=`, `OnFailure=`,
  `Upholds=`, `SendSIGHUP=` and, with restart-steps, `RestartSteps=` and
  `RestartMaxDelayUSec=`; a process service now prints `RestartUSec=`
  as a bgprocess one did.

- **`upholds: X`**, systemd's `Upholds=`: while a service is up, X is
  started whenever it is found stopped (when the service starts, and
  each time X stops), at most 5 times in 10 seconds. By name, like
  `part-of`; a unit's `Upholds=` maps onto it.

- **`conflicts: X`** and **`on-failure: X`**, systemd's `Conflicts=` and
  `OnFailure=`. Starting a service stops what it conflicts with, either
  side naming the other (tlp, tuned, auto-cpufreq and
  power-profiles-daemon conflict this way), with no ordering implied,
  as in systemd. A service that ends failed with no restart to come
  (its restart policy declined or its limit ran out) starts its
  on-failure services, by the same reading of "failed" as
  failure-action, except a start failed by a dependency (counted only
  with failure-conditions = dependency-fails, as systemd runs no
  OnFailure= for a dependency job); each is started this way at most
  5 times in 10 seconds. Both by name, like `part-of`; a unit's lines map onto
  them, targets dropped. Before, both were a note in the conversion.

- **A service's `.socket` unit is read with it.** Loading or converting
  `foo.service` reads `foo.socket` (or what `Sockets=` names, with its
  drop-ins): `ListenStream=`/`ListenDatagram=` become `socket-listen`,
  `SocketMode=`/`SocketUser=`/`SocketGroup=`/`ReusePort=` the matching
  `socket-*` settings, so a daemon written to be handed its sockets
  (cups, docker, avahi, mariadb among this host's 20 pairs) starts with
  them; a Unix socket without `SocketMode=` gets systemd's 0666, not
  slinit's 0600 default, which would turn non-root clients away.
  Listeners slinit cannot open are left out with a warning. A socket
  with `Accept=yes` and its template `foo@.service`, with no
  `foo.service`, load as the name `foo` with `socket-accept`, one run
  per connection (cups-lpd, polkit-agent-helper, xvnc on this host).
  Also, slinit now creates a Unix `socket-listen` path's directory
  (0755) as systemd does.

- **`restart-steps = N`**, systemd's `RestartSteps=`: the restart delay
  grows geometrically from `restart-delay` to `restart-delay-cap` over N
  restarts (1s, 2.3s, 5.1s, 11.7s, 26.5s, then 1m for 1s/1m/5), the
  formula of systemd's `service_restart_usec_nth`, and starts over after
  an explicit start or reset-failed, as systemd's count does. Refused with
  `restart-delay-step`, or without a curve to walk. A unit's
  `RestartSteps=` with `RestartMaxDelaySec=` maps onto it and
  `restart-delay-cap` (from systemd's 100ms when RestartSec= is unset);
  one without the other is ignored with a warning, as in systemd.

- **`slinitctl clean [--what=KIND] SERVICE...`**, systemd's `systemctl
  clean`: removes what a stopped service keeps between runs, the
  directories of its runtime-, state-, cache-, logs- and
  configuration-directory settings and its fd store. The default is
  runtime, cache and fdstore, what the next start rebuilds; state, logs
  and configuration go only when named (or `all`). A service that is
  not stopped, or waits out a restart-delay, is refused. New opcode
  `CmdCleanService` (69), reply `RplyCleanResult` (121), additive.

- **`send-sighup = yes`**, systemd's `SendSIGHUP=`: SIGHUP right after
  the stop signal, to the same processes, so a shell or anything else
  that ends only on a hangup goes at once instead of at the stop
  timeout. Not after a SIGHUP stop signal, nor for the SIGKILL
  escalation. `type = process` and `bgprocess`; a unit's `SendSIGHUP=`
  maps onto it (six of this host's units set it).

- **`part-of: X`**, systemd's `PartOf=`: a stop asked of X stops this
  service, and a restart of X, asked for or automatic, restarts it if
  it is running, once X starts again (after its restart-delay). It does
  not start with X or wait for it, a crash that leaves X stopped leaves
  it running, and `restart-mode = direct` keeps it up, as in systemd.
  The link is by name and adds no dependency edge: X need not be
  loaded, and a loop restarts each service once. A unit's `PartOf=` on
  a service maps onto it (wicked's daemons are each `PartOf=wickedd`).

- **`slinitctl cat NAME`**, as `systemctl cat`: the service's
  description and what applies on top of it (`.override`, the conf.d
  overlay), and for a systemd unit loaded directly its drop-ins and the
  slinit description it reads as, with the conversion's notes — which a
  live load only writes to the log.

- **sd_notify readiness: `ready-notification = sd-notify`.** The service
  is started when it sends `READY=1` on `$NOTIFY_SOCKET`, as a systemd
  `Type=notify` unit is; `WATCHDOG=1` feeds `watchdog-timeout`, which
  exports `$WATCHDOG_USEC`. slinit opened a `$NOTIFY_SOCKET` only for the
  fd store and read nothing else from it, so a notify daemon counted as
  started at its fork and its dependents started before it was ready. A
  systemd unit's `Type=notify` / `notify-reload` now maps to it, and its
  `WatchdogSec=` to `watchdog-timeout` (a gap for other types, which
  have no keepalive channel). A user instance creates the socket under
  `$XDG_RUNTIME_DIR/slinit/notify`, where it can write. The socket is
  writable by anyone, as systemd's is, so a daemon that drops from root
  to its own user can still send `READY=1`; a message counts only from
  the service's main process or a process descended from it (only the
  main process with `notify-access = main`), read from the credentials
  the kernel attaches, so another process cannot make the service ready
  or feed its watchdog. This applies to the fd store's messages as well,
  whose socket was writable by the service's user only.

- **`slinit-notify`**, the counterpart of `systemd-notify`: a shell
  script run as a `sd-notify` service sends `READY=1`, `STATUS=`,
  `WATCHDOG=1` and the rest with it (`--ready`, `--status=`,
  `--reloading`, `--stopping`, `--pid`, `--booted`, `VAR=VALUE`; a path
  or an abstract `@` socket). *Packaging:* a new binary for the
  `go_package` list of the slinit template. It waits on a barrier
  after the message (BARRIER=1, as systemd-notify does; `--no-block`
  skips it), so that slinit still finds it alive when it checks who
  sent READY=1.

- **`syslog-identifier`, `syslog-level`, `syslog-level-prefix` and
  `log-extra-fields`**: the journal metadata of a service's output
  lines, as systemd's `SyslogIdentifier=`, `SyslogLevel=`,
  `SyslogLevelPrefix=` and `LogExtraFields=`. A line's `<N>` prefix is
  now left out of its text in the journal by default, as systemd leaves
  it out (*Compat:* the log file keeps the line as written). A systemd
  unit's four directives map onto them.

- **`condition-virtualization` takes systemd's categories**: `vm`,
  `container`, `container-other` and `private-users` (a user namespace
  other than the initial one).

- **`condition-needs-update = /DIR`**, systemd's form: `/usr` was
  modified after `DIR/.updated`. `yes` and `no` keep slinit's marker
  files; an absolute directory was rejected before.

- **`reboot-argument` reaches the kernel.** A `failure-action` or
  `success-action` that reboots now passes the service's
  `reboot-argument` to `reboot(2)` through `LINUX_REBOOT_CMD_RESTART2`,
  as systemd's `RebootArgument=` does; it was only logged. A kernel that
  refuses RESTART2 gets a plain reboot.

- **`log-type = journal`**: a process service's output goes to the
  journal, where `slinit-journalctl -u NAME` shows it, with no logfile.
  Output reached the journal only through a logfile's rotator, so a
  service without one wrote it nowhere. The same filters as `file`
  apply, and a `logfile` set beside it gets the lines too. A systemd
  unit loaded directly or converted that names no other destination now
  gets it, as systemd's default `StandardOutput=journal` does
  (*Compat:* its output used to be dropped; `type = scripted` and
  `bgprocess` units still have no journal output).

- **`rlimit-nproc`, `-cpu`, `-fsize`, `-stack`, `-rss`, `-locks`,
  `-sigpending`, `-msgqueue`, `-nice`, `-rtprio` and `-rttime`**: the
  resource limits slinit could not set, beside `rlimit-nofile`, `-core`,
  `-data`, `-as` and `-memlock`. Same *soft*[:*hard*] spec, in the
  kernel's units; a soft limit above the hard one is a load error. A
  systemd unit's `Limit*=` maps to them with systemd's own units
  (`LimitCPU=1min`, `LimitRTTIME=` in microseconds, `LimitNICE=-5`);
  `LimitNPROC=1`, a service that cannot fork, was lost before.

- **Every systemd `.service` directive has an answer.** Fed every
  directive of systemd v263 one at a time, the loader dropped 225 of the
  304 `[Service]` directives with a "not mapped" warning — a log line
  nobody reads when a unit is loaded directly — although slinit has a
  setting for most of them, often under the same name (`kill-mode`,
  `cgroup-memory-max`, `oom-policy`, `runtime-max-sec`), and 65
  `Condition*`/`Assert*` keys although slinit evaluates nearly all of
  them. They are now mapped through a registry, with each value
  translated to slinit's grammar and checked by slinit's own parser
  (sizes, percentages and `infinity`; CPU quotas to `cpu.max`; exit
  status names; signal names; systemd's time spans and booleans), or
  reported with what to do instead, or skipped as systemd-internal.
  `TestEverySystemdDirectiveIsClassified` checks all 437 directives of
  systemd's own parsing table (regenerated by
  `tools/systemddirectives`), so a directive the loader has no answer
  for fails the build instead of a service. A value slinit cannot take
  is dropped with a warning, as systemd drops an invalid assignment, but
  a confining directive refuses the unit rather than run it less
  confined. *Compat:* a unit loaded directly now gets the limits,
  sandboxing and restart behaviour it declares (`MemoryMax=`,
  `TasksMax=`, `KillMode=`, `RestartPreventExitStatus=`,
  `PrivateIPC=`, `AppArmorProfile=`, conditions, ...), where it used to
  run without them; check the notes of `slinit-systemd-convert
  --verbose` for a unit that relied on that.

- **systemd drop-ins are applied.** A `.service` unit loaded directly, or
  converted with `slinit-systemd-convert`, was read alone: an override
  written by `systemctl edit` (`/etc/systemd/system/foo.service.d/
  override.conf`) or a drop-in shipped by a distribution changed nothing.
  Drop-ins are now found and applied as systemd does: `foo.service.d`,
  the dash prefixes (`foo-.service.d` for `foo-bar.service`), the
  template's for an instance and the top-level `service.d`, in every
  unit directory; a file in `/etc` overrides the one of the same name in
  `/usr/lib`, a `/dev/null` symlink masks it, and the files apply in the
  order of their names. `slinit-systemd-convert` takes `--unit-dir` and
  `--no-dropins`.

- **`BindsTo=`** (and its old spelling `BindTo=`) becomes `depends-on:`,
  which stops the service when its dependency stops, as `BindsTo=`
  does; the obsolete `RequiresOverridable=` and `RequisiteOverridable=`
  read as `Requires=` and `Requisite=`, as systemd reads them, and
  `StopWhenUnneeded=` is slinit's `stop-when-unneeded`. They were
  dropped without a word, like every `[Unit]` key the loader did not
  know; such a key now draws a warning, and `PropagatesReloadTo=`,
  `PropagatesStopTo=`, `JoinsNamespaceOf=`, `RequiresMountsFor=` and
  `OnSuccess=` say what to use instead (`PartOf=`, `Conflicts=`,
  `OnFailure=` and `Upholds=` map onto settings of their own, above).
  *Compat:* like `Requires=`, a `BindsTo=` naming a service that is not
  installed now fails the load, as it fails the unit in systemd.

### Fixed

- **A scripted service a condition skipped ran its stop-command** at its
  stop (and at shutdown), undoing a start that never ran. systemd runs
  no ExecStop= for a unit whose condition failed. Present in 4.0.x.

- **A scripted service ignored its `env-file`**: its commands got the
  global environment and setenv only, though the setting is documented
  for every type (a converted oneshot's EnvironmentFile= was lost with
  it). It is read at each run, as for a process service. Present in
  4.0.x.

- **A `coredump-filter` value the kernel refuses loaded fine and then
  failed every start** in slinit-runner. It is read at load as the
  kernel reads it (0x33 hex, 51 decimal) and refused there.

- **`no-boot-marker = yes` was lost to a later `options =` line**, which
  cleared every flag, its own and that one; `options =` now replaces
  only what `options` sets. Present in 4.0.x.

- **A prepared-by dependency was restarted twice for one crash.** When
  the dependency crashed and restarted itself, the dependent its crash
  stopped then restarted it again on the way back up: the fresh run was
  SIGTERMed a moment after its exec (a prepare step killed part-way)
  and one more spawn ran past restart-limit-count, uncounted. The
  dependent now restarts it only if it has not started again since the
  dependent came up. Present in 4.0.x; it made
  TestCrashLoopTopologiesSettle fail one run in three or four.

- **`condition-security = audit` never held.** It looked for "audit" in
  `/sys/kernel/security/lsm`, but audit is not an LSM and never appears
  there. It now holds when the kernel's audit netlink socket opens and
  answers, as systemd's `use_audit` decides.

- **`condition-security = measured-os` held for any TPM event log**,
  which every TPM-equipped firmware writes, booted from a UKI or not.
  It now follows `$SYSTEMD_FORCE_MEASURE`, then the
  `systemd.tpm2_measured_os=` kernel argument, and otherwise
  `measured-uki`, as systemd's `efi_measured_os`. *Compat:* a host with
  a TPM log but no measured UKI now fails the check.

- **`condition-cpu-feature` was false for every feature on arm64.** It
  read only the x86 `flags` line of `/proc/cpuinfo`; arm64 names its
  hwcaps on `Features`, which is now read there. Other architectures
  fail, as in systemd, and systemd's x86 spellings `pclmul` and `fma3`
  are taken for the kernel's `pclmulqdq` and `fma`.

- **`condition-architecture = x86-64` never matched**: slinit called the
  architecture `x86_64`, systemd `x86-64`. systemd's names (and
  `native`) are accepted now; slinit's old `x86_64`, `mipsle` and
  `loong64` still are.

- **`condition-kernel-module-loaded` missed built-in modules**, since it
  read `/proc/modules`, and counted a module still initialising as
  loaded. It now reads `/sys/module/NAME` and its `initstate` as systemd
  does, with `-` and `_` alike in the name.

- **`condition-directory-not-empty` counted dotfiles and backups**
  (`foo~`, `*.rpmnew`, `*.dpkg-old`), which systemd skips, failed on a
  directory it could not read, which systemd counts as not empty, and
  blocked on a FIFO at the path until a writer came, with the service
  set locked. All three now behave as systemd's.

- **`condition-virtualization` mis-detected several machines.** A KVM
  guest read as `qemu`, WSL2 as a VM, Docker on cgroup v2 as nothing,
  and DMI was consulted only when the CPU flagged a hypervisor. The
  detector is now a port of systemd's `virt.c` (CPUID signature, DMI,
  Xen, device tree, `/.dockerenv`, `/run/.containerenv`, OpenVZ, proot,
  PID namespace) and reports systemd's ids. *Compat:* `qemu` still
  matches a KVM guest whose DMI names QEMU, and `virtualbox` what is
  now `oracle`; an unknown hypervisor, once `vm`, is `vm-other`, and
  `vm` now matches every VM.

- **`condition-path-is-mount-point` missed bind mounts within one
  filesystem and took btrfs subvolumes for mounts**, comparing the
  device with the parent's. It now asks the kernel
  (`STATX_ATTR_MOUNT_ROOT`, then the mount id), as systemd's
  `path_is_mount_point`.

- **`slinit-systemd-convert` left more systemd conditions unchecked than it
  had to.** `ConditionDirectoryNotEmpty=`, `ConditionKernelModuleLoaded=`,
  `ConditionNeedsUpdate=`, `ConditionSecurity=audit|measured-os`,
  `ConditionCPUFeature=` on arm64 and every `ConditionVirtualization=`
  value but `qemu` (whose slinit meaning is wider) are now mapped,
  since the native checks answer as systemd's.

- **A start-order loop through an ordering edge hung its services.** A
  service waits while the other end of any of its edges is starting,
  `after:` and `before:` included, so a loop of them is a deadlock; the
  load-time check refused loops of dependency edges only, and an edge
  closing a loop is often installed while the service at its other end
  is still loading. Once a load or reload has installed its services,
  slinit now finds such loops and drops one ordering edge of each — a
  systemd unit's when there is one — with a warning naming the loop, as
  systemd drops an ordering job on a cycle. A loop with no ordering
  edge a systemd unit declared (a slinit file's `after:` or `before:`,
  or dependencies alone) refuses the load, as dinit refuses it, and
  takes out with it what the load brought in behind it.
  Also: loading the target of a `before:` no longer counts the
  declaring service as a dependency the target waits for, which
  refused the same order said from both ends as a cycle
  (dracut-cmdline / dracut-pre-udev).

- **`before:` ordered the other way round.** `a: before: x` was stored
  on `a`, and the service holding an ordering edge waits for its target,
  so `a` started after `x`, the opposite of what it says;
  `slinitctl add-dep a before x` did the same. As in dinit, the edge is
  now held by `x`, which waits while `a` starts; a reload keeps or
  removes it with `a`'s description, also when `a` changes type, and
  `slinitctl graph` draws it from `a`. Present since `before:` was
  added; `after:` was right all along. *Compat:* every existing
  `before:` line, and every scripted `slinitctl add-dep a before x`, now
  orders as written, the opposite of what it did (the
  `before: boot` of slinit-seedrng(8)'s example now runs seedrng before
  boot, as meant). A `before:` that this service could never keep — one
  naming itself, or one whose target the service already waits for,
  directly or through other services — is refused at load as a cycle,
  as dinit refuses it; stored the right way round, it would have left
  every service on the loop STARTING.


## [4.0.5] — 2026-11-27

**A fix release on the 4.0 long-term-support line, led by a 4.0.4
regression:** 4.0.4 reserves OS threads at start-up, and in a container
with a small pids limit it asked for more than the limit allowed and
exited at once; the reserve is now sized to the task limits. The other
fixes: a restarted slinit-journald no longer writes PID 1's backlog into
the journal a second time, `restart-limit-count = N` allows N restarts
again instead of about half, a service coming back to a dependency it no
longer holds starts it again, a dependent no longer waits for good on a
service that used up its restarts, and in container mode neither a crash
after an unrelated `slinitctl stop` nor a `slinitctl restart` ends the
container. Nothing documented changes, so this is an ordinary patch
release. The control protocol stays at version 7.

### Fixed

- **Restarting slinit-journald no longer writes PID 1's backlog
  again.** At every start the daemon replays PID 1's event ring so that
  events from before it listened are persisted, and it replayed all of
  it: a clean restart doubled the journal (442 entries became 884, the
  same events with new sequence numbers), and a daemon restarted after a
  crash added up to 4096 duplicates each time. The binary journal is
  now read first, and the backlog events of this boot already in it
  (same time to the microsecond, priority, pid, unit, message and
  sender fields) are skipped; any other is replayed, so an event that
  never reached the journal (lost while the daemon was down or
  starting) still is. A journal that
  cannot be read, and the jsonl format, replay the whole backlog as
  before.

- **4.0.4 died at start in a container with a small pids limit.** The
  thread reserve that 4.0.4 makes at start-up (GOMAXPROCS+16 threads,
  28 on 12 CPUs, 80 on 64) was sized by the host's CPUs alone: under
  `docker run --pids-limit 25` slinit stopped before its first service
  with `failed to create new OS thread`, exit 2 after about 12 ms. The
  reserve now takes at most a quarter of the tasks the pids cgroup still
  allows (cgroup v2, or the v1 pids controller) and, where
  `RLIMIT_NPROC` binds (also for root in a rootless container), an
  eighth of it or a quarter of what it leaves the uid, whichever is
  less, with GOMAXPROCS lowered by what such a limit cut (at most to
  half the reserve); when no limit can be read outside PID 1 of a
  machine it is 8 threads and GOMAXPROCS is left unchanged. A limit set
  above the container's cgroup namespace (Kubernetes podPidsLimit) is
  not visible and cannot be taken into account.

- **`restart-limit-count = N` allows N restarts again, not about half
  as many.** Each exit of a service was counted twice against its
  restart limit (once for its own restart, once on behalf of the
  dependents it takes down, since 3.14.0), so N allowed N/2 restarts,
  rounded up: the default of 3 allowed 2, and 10 allowed 5. A service
  now runs N+1 times inside the interval before it is marked failed,
  as the man page says.

- **A service coming back to a dependency it no longer holds starts it,
  or fails, instead of waiting for good.** Two ways led there. A
  dependent with `restart = yes` parked on its restart delay while its
  dependency gave up (restart limit used up, a failed start, a stop
  pin) came back after the delay and waited in STARTING for it, also
  one level further up a chain. And `slinitctl --no-wait restart`,
  whose start lands while the service is still stopping, after it had
  let go of its dependencies, waited for a dependency nothing started
  any more. A dependency that failed or is pinned or marked down now
  fails the start as a dependency failure; one that was only let go of
  is required again and started.

- **A dependent no longer waits for good on a service that used up its
  restart limit.** When a crash-looping service's last exit stopped a
  dependent with `restart = yes`, the dependent came back at once and
  waited for it; the service then settled into the failed state without
  telling it. The dependent stayed STARTING for good, and a container
  whose boot target depended on such a workload never exited. It now
  fails to start, and the container ends as a failure.

- **A crash after an unrelated `slinitctl stop` ends a container as a
  failure again.** A stop request marks the stop as requested, so that
  a stop which cascades until nothing is left ends the container with
  exit 0 rather than "boot failure"; the mark never cleared, so
  stopping a side service and later losing the workload to a crash also
  ended with exit 0 (a Succeeded pod in Kubernetes). A started process
  or bgprocess service whose process dies or fails on its own, or a
  start that fails, now takes the mark back; stopping the workload itself, directly, through its
  dependency or with `--force`, still exits 0.

- **`slinitctl restart` no longer ends a container.** slinitctl
  restarts a service as two requests, a stop and then a start. In
  between, the service and what it took down with it (a boot target
  that depends on it) could all be stopped, and a container's slinit,
  which ends when nothing is active, ended there: `docker exec CT
  slinitctl restart app` stopped the container about half the time on
  4.0.3 (more often on this branch, whose stops are quicker) and the
  command failed with EOF. The stop half of a restart (also one sent
  while the service waits out its restart delay) now holds that exit
  until the client's next start or the client going away, for at
  most 60 seconds once nothing is active (a stop may take as long as it
  needs), and is no longer counted as a stop on request (a crash after
  a restart reads as a failure, not exit 0). Only this slinitctl sends
  the restart marker; an older one, or dinitctl, still can end the
  container this way.

## [4.0.4] — 2026-11-27

**A fix release on the 4.0 long-term-support line, and the same
deliberate exception as 4.0.3.** Ten security fixes lead it: one
connection could keep PID 1 forking without end, a local user could fill
`/run`, one user could keep root's syslog messages out of the journal,
inhibitor locks could exhaust `slinit-logind`'s descriptors, and a pid
file or a symlink not owned by root could steer slinit to a foreign
process. Most of the 75 fixes are in the service lifecycle, around start
and stop pins and dependencies. The 13 entries under *Changed* fix
faults in a way a working setup could notice — several of them a FIFO
where slinit expects a file, which used to freeze PID 1 and is now
refused — and each carries a *Compat* note. STABILITY.md keeps such
changes out of a patch release; they ship in 4.0.4 because they remove
real bugs from the line people run. Read the *Compat* notes before
upgrading. The control protocol stays at version 7.

### Security

- **Mount churn kept PID 1 parsing the mount table (`start-on-mount`)**:
  every change to PID 1's mount table woke the watcher for a full
  re-read, and any user can mount and unmount FUSE filesystems there;
  one process looping mount and unmount cost about 21000 parses a
  second. Re-reads are now held to systemd's mount rate limit, 5 a
  second. *Compat:* under more than 5 mount changes a second a
  `start-on-mount` trigger can fire up to a second late, and a mount
  that appears and goes again within that second is not seen.

- **One user could keep root's syslog messages out of the journal**:
  the `/dev/log` and `events.sock` rate limit tracks 256 uids per
  window and suppressed every uid past them, root included. A user with
  a subordinate uid range (every user `useradd` creates has 65536) sends
  from as many host uids as it likes through a user namespace, so it
  could fill the table and silence sudo and login for the window; each
  of those uids also cost a notice event of its own. Root is now always
  tracked, and the senders past the table share one count and one
  notice.

- **One connect could keep PID 1 forking without end
  (`socket-activation = on-demand`)**: a client the launched process
  never accepted stayed in the backlog, so the socket was readable again
  the moment the watcher re-armed, and a process that failed before
  accepting (missing binary, bad config) was relaunched about 1300
  times a second, each launch taking the service set's lock and logging.
  Launches are now held to systemd's socket trigger limit, 20 in 2
  seconds. Past it, after a failed launch, the service is stopped as
  failed; after a launch that exited 0 the next one waits until the
  window allows it, so a process that serves one client per launch
  survives a burst of clients (slinit has no `TriggerLimitBurst=` to
  raise the limit) and one that exits 0 without accepting is held to
  10 launches a second. *Compat:* an on-demand service whose process
  fails more than 20 times in 2 seconds is now stopped as failed.

- **Inhibitor locks could exhaust `slinit-logind`'s descriptors**: the
  cap is systemd's 8192, which systemd pairs with logind's
  `LimitNOFILE=524288`; under the kernel's default 4096 one user taking
  delay locks left logind at EMFILE near lock 4090, unable to start a
  session. The cap is now also bounded by a quarter of the descriptor
  limit. *Compat:* `InhibitorsMax` reads 1024 under a 4096-descriptor
  limit; give the service `rlimit-nofile = 524288` to get systemd's
  8192.

- **Each inhibitor lock held an OS thread in `slinit-logind`**: its
  watcher waited in a raw `poll(2)` on a descriptor taken out of Go's
  poller, and anyone may take a delay lock, so the 8192 locks the cap
  allows were about 7000 threads (Go aborts the process at 10000). The
  watcher now waits through the poller and costs a goroutine.

- **`slinit-journalctl` printed sender-chosen fields raw**: only the
  message was escaped. The syslog identifier (any local user writes
  `IDENT:` to `/dev/log`), the hostname, the unit and, in `-o verbose`,
  every field reached the reader's terminal unescaped, so an escape
  sequence could drive it and a newline in a verbose value forged a
  field line (`    _UID=0`). They are now escaped like the message
  (unless `--all`), and a verbose value's continuation is indented past
  its `NAME=`, as systemd does.

- **A local user can no longer fill `/run`.** slinit-logind made
  `/run/user/<uid>` a plain directory on `/run`, so anyone who could log
  in could fill the filesystem that holds the control socket, pid files,
  notify sockets and credentials of PID 1 and every system service; a
  service needing a new socket or runtime directory then failed to start,
  and a control socket lost at boot stayed lost. As systemd-logind does,
  the user's first session now mounts a tmpfs there (mode 0700, owned by
  the user, `nodev,nosuid`, capped at the advertised
  `RuntimeDirectorySize`, 10% of RAM, and `RuntimeDirectoryInodesMax`),
  if the directory is new or empty. Where the mount is refused (no
  `CAP_SYS_ADMIN` in a container) it stays a plain directory, logged
  once. Unlike systemd-logind, the directory is kept after the user's
  last logout: slinit-logind has no linger, and a user instance
  (turnstile, `slinit -u`) may outlive the sessions. Compat:
  `/run/user/<uid>` is now its own mount, capped at 10% of RAM. A
  directory that already has content (a session or user instance from
  before the upgrade) stays a plain directory until the next boot.

- **Release builds use a supported Go toolchain.** CI, the SLSA builder
  and the tarball check all take the Go version from `go.mod`, which said
  only `go 1.25.0`, so release binaries were built with Go 1.25.0, a line
  that no longer receives security fixes. govulncheck reports five
  standard-library vulnerabilities on code paths slinit uses, among them
  two `os.Root` escapes (GO-2026-4970, GO-2026-4602) in checkpath and the
  catalog, which rely on `os.Root` to stay inside a directory. `go.mod` now
  carries `toolchain go1.26.11`; with it govulncheck reports none.
  The minimum stays Go 1.25, so a distribution that builds with
  `GOTOOLCHAIN=local` and an older patched Go is unaffected.

- **A bgprocess pid file not owned by root can no longer name a foreign
  process.** slinit adopted whatever pid the file held and later sent it
  the stop signals, so a `run-as` service could write sshd's pid (or
  another service's) into its own pid file and have PID 1 SIGTERM and
  SIGKILL it. As systemd does (`service_load_pid_file`), a pid from a file
  owned by someone other than slinit's uid is now accepted only when it is
  in the service's own cgroup, or, for a service without one, when the
  process's real or saved uid is the file's owner (one the owner could
  signal anyway). Applies to `pid-file` and `follow-pid`. Compat: a
  daemon that runs as one user while its pid file is owned by another
  non-root user now fails to start; give it a cgroup or fix the owner.
- **Nor can a symlink in a service's own directory steer slinit to a pid
  file of root's.** A `pid-file` path running through a directory the
  service's user owns let that user replace what lies below it with a
  symlink to, say, `/run`, and slinit then read root's `auditd.pid` and
  adopted (and on stop, killed) auditd. When the path is resolved through
  a symlink, or the file has another hard link, the owners of the
  directories on the way to it now count as writers of it, as systemd's
  CHASE_SAFE check does: with one non-root writer the rule above applies
  to it, with two or more only a pid in the service's cgroup is accepted.
  A path with no symlink on it (checked atomically with `openat2`
  `RESOLVE_NO_SYMLINKS`) is judged by the file's owner alone, so a root
  daemon keeping its pid file in its user's directory (`/run/nginx`
  owned by nginx) still starts. Compat: such a daemon whose `pid-file`
  path goes through a symlink (`/var/run/nginx/...`) now fails to start
  unless it has a cgroup of its own; name the path without the symlink.

### Fixed

- **`localectl set-keymap` ignored `export KEYMAP=` in `rc.conf`**: the
  line was not recognised, so `rc.conf` was left with the old keymap and
  the boot script restored it at the next boot. It is updated now, with
  its `export` and indentation kept.
- **`timedatectl set-timezone` dropped `export` from `rc.conf`**: an
  `export TIMEZONE=...` line, or an indented one, was rewritten as a bare
  `TIMEZONE=...`. What stands before the name is kept now.
- **`stderr-logfile` without `logfile` wrote nothing**: the service's
  stderr went to `/dev/null` and the file was never created, so its
  rotation settings had nothing to rotate. stderr was wired to its own
  pipe, and that pipe read, only next to a stdout pipe. Likewise an
  `error-logger` without a stdout logger now receives stderr.
- **`TestDispatchEerrorReturnsOneAndUsesStderr` (cmd/slinit-einfo) failed
  under `go test -json`** (unreleased, test only): in test2json mode the
  testing package sets `os.Stderr = os.Stdout`, so the test's capture,
  which matched the applet table against `os.Stderr`, left the stderr
  applets on the real fd 2. It now matches on the descriptor.

- **The perf job's demo build 404ed on a removed Alpine package**
  (unreleased, CI only): Alpine keeps only the newest build of a package,
  and `nginx-1.28.3-r7` and `zstd-libs-1.5.7-r2` pinned in `demo/build.sh`
  had been replaced (`-r10`, `1.6.0-r1`). The pins are bumped, and a pin
  that is neither cached nor on the mirror now falls back to the
  package's current build with a warning. `tests/functional/build-vm.sh`
  pinned the same kind of dead file (`nginx-1.26.3-r4`, now `-r5`); only
  the Actions cache kept the vm-image job green.

- **`TestDo_EndToEnd` (pkg/switchroot) failed on CI** (unreleased, test
  only): Do's SIGKILL sweep is asynchronous and its reap is `WNOHANG`, so
  on a loaded 2-CPU runner the holdout was still a zombie when the test
  probed it with `kill(pid, 0)`, which succeeds on a zombie (40/40
  failures on one loaded CPU). The test now waits for the holdout to be
  reaped and checks it died of SIGKILL. Its readiness marker also lived
  at a fixed name in the shared `/tmp`: once left behind, the test no
  longer waited for the SIGTERM trap and passed without the SIGKILL sweep.

- **A service loaded and started just as a shutdown began was never
  stopped** (unreleased): the shutdown listed the services before it
  took the lock that marks the shutdown, so a service loaded in between
  and started (the start saw no shutdown yet) was missing from the list,
  and the shutdown waited out its timeout. The list is now taken in the
  same hold of the lock.

- **`slinit-logind` held an OS thread per session, and kept watching
  sessions that had ended.** Each session's leader was watched by a
  goroutine in poll(2) on its pidfd, which holds an OS thread: 300 SSH
  logins added 303 threads to logind, every one a task counted against
  RLIMIT_NPROC and `pids.max`, and at that limit the Go runtime aborts
  on `pthread_create failed`, taking logins down with it. And
  `ReleaseSession` did not end the watch, so a leader outliving its
  session (a daemonised or nohup'd process) kept a goroutine and a
  pidfd for good. The pidfd is now waited on in the Go netpoller (300
  sessions: 1 extra thread) and closed by `ReleaseSession`.

- **A stray word on the kernel command line hid every slinit option
  after it**, `-t` included, which slinit(8) says is always honoured:
  as PID 1, option parsing stopped at the first word that was not an
  option, and the kernel passes init every word it does not know, so
  `splash -t rescue` booted the default `boot`. The PID-1 command line
  is now read the way dinit reads it: options take effect wherever
  they are; a naked word is a service only if it is `single`, or if it
  comes after `-m`/`-o`; and `-s`, which shares system mode with `-m`
  in slinit, no longer makes stray words services. Before, `-s splash`
  started a service called `splash`, failed to load it and went to the
  rescue menu with an auto-reboot, which a bootloader passing
  sysvinit's single-user `-s` turned into a reboot loop. Unknown or
  valueless options, values that do not parse and empty words are
  still reported and ignored (dinit refuses them; PID 1 must boot), and
  no longer end the scan; `-F abc` no longer leaves ready-fd at 0.
  *Compat:* options after a stray word, ignored until now, take effect
  (`splash -m foo` now starts `foo`); `-s` before a word no longer
  makes the word a service; a `--` that reaches slinit is an ignored
  unknown option, no longer the end of options.

- **`slinit-journalctl --list-boots` panicked when there was no event
  yet** (an empty ring buffer and no journal on disk): it asked the
  journal for the current boot ID through a cache only PID 1
  initialises. It now reads the ID slinit persisted.

- **An empty or `uninitialized` `/etc/machine-id` is treated like a
  missing one**, as systemd treats it: such a file (how images ship one
  to be filled on first boot) was reported as malformed, which brought
  the transient-ID warning back on every container start.

- **A milestone dependent already past its milestone was failed with
  its start still running** (unreleased): the fix that fails the
  dependents of a stop-pinned service also failed a dependent whose
  milestone was reached before the stop, leaving it STOPPED while its
  start process ran on, untracked. Only dependents still waiting for
  the service are failed now.

- **A malformed `/etc/machine-id` was a kernel panic at boot.** The
  journal's ID set-up returned on the bad file before marking its cache
  ready, and the first service event then called a getter that panics
  on an unready cache: PID 1 exited, "Attempted to kill init!". The
  bad file is now treated like a missing one (a transient ID for this
  boot, with the warning slinit already printed), and any ID that
  cannot be resolved is replaced rather than left unset.
- **A rescue or emergency boot gave a bare shell prompt with no word
  of why.** The line saying the shell is up, and that leaving it
  reboots, was a notice, and the boot console shows warnings and
  errors only: booting with `single` showed "slinit booting..." and
  `~ #`. It is now a warning, so it reaches the console.
- **Why a service could not be loaded over the control socket was
  logged nowhere.** The reply is an opcode, so `slinitctl start svc`
  could only print "could not be loaded" or "load error", and the
  reason (file and line, the missing or broken dependency) was lost.
  slinit now logs "Could not load service 'svc': <reason>" at error
  level, as dinit does; a name that simply does not exist is not
  logged, its reply already says so.
- **A service file with a line over 64 KiB failed without saying
  where**: "reading service description for svc: bufio.Scanner: token
  too long", with no file name and no line. It is now reported as a
  description error naming the file and line, like any other.
  *Compat:* `slinitctl` reports such a service as having a description
  error instead of a load error.
- **The boot-failure menu said "No service files found" for every
  load failure.** A boot file with a syntax error, or a dependency
  missing or broken, was headed by a claim that no file existed, with
  the real error below it cut to the menu's width. The headline now
  says the boot service failed to load, and keeps "No service files
  found" for when no boot service has a description at all.
- **`slinitctl analyze` with an unknown subcommand exited 1**, the
  status for a command that failed, where slinitctl(8) lists a
  malformed argument under exit 2. *Compat:* it now exits 2.
- **`slinitctl --help` printed to stderr**: `slinitctl --help | less`
  or `| grep` saw nothing. The usage text asked for with `-h`/`--help`
  now goes to stdout, as `dinitctl --help` does; the usage printed for
  a missing command is still an error and stays on stderr.

- **A damaged binary day file no longer sends slinit-journald to the
  volatile journal.** A file the writer refuses to append to (its header
  tail past the file's end, an ENTRY_ARRAY linking back) failed the
  sink's start, so the daemon wrote to `/run` for the rest of the day.
  Such a file is now rotated as it is, like one that was not closed, and
  a new day file started.

- **A damaged binary journal header no longer grows the file to
  gigabytes.** slinit-journald appended at the tail offset the header
  of the reopened day file named, even far past the file's end: a tail
  of 4 GiB left a 4 GiB file (a hole the size-based vacuum counts), and
  on a sealed journal the next seal could read an object of that size
  into memory. Reopening such a file now fails with an error.

- **slinit-journald no longer panics sealing a damaged journal.** With
  `--seal`, the next TAG covers every object since the last TAG the
  writer found when it reopened the file; an object there with a
  damaged size was allocated at that size and crashed the daemon with
  `makeslice: len out of range`. Found by the new
  FuzzJournalBinaryWriterReopen target. Such an object is now an error
  for that append.

- **slinit-journald no longer panics on a DATA object with a huge
  size.** When an append found its field already in the day file, it
  allocated the stored object's payload at whatever size the object
  claimed; a damaged size field (1<<62) crashed the daemon with
  `makeslice: len out of range`. A size past the file's tail is now an
  error for that append.

- **slinit-journald no longer hangs on a damaged binary journal.** An
  ENTRY_ARRAY linking back to itself in the day file (a damaged block,
  a bad copy) made the daemon walk the chain forever when it reopened
  the file at start, and a DATA object linking back to itself in its
  hash chain hung every append whose field hashed to that bucket. Both
  links are refused now: reopening or appending fails with an error.

- **A full disk no longer leaves a binary journal entry half-indexed.**
  When the disk filled just as an append needed a new ENTRY_ARRAY, the
  append failed but its entry stayed in the file, named by no array:
  `slinit-journalctl --file` showed it, `-D` and the sd_journal API did
  not, and on a sealed journal `--verify` counted it as a hidden entry,
  as if the file had been tampered with. The entry is now given up with
  the append, and the next one writes over it.

- **A journal file left by a crashed writer reads again.** The binary
  writer updates the ENTRY_ARRAY slot (or link) of an entry before it
  rewrites the header, so a slinit-journald killed in that window left a
  file whose array names an entry the header never took in, torn or
  missing. `slinit-journalctl -D` and `--list-boots`, and the sd_journal
  API, then failed on the whole directory with `EOF` or `claims size
  past file end`, and `--file` stopped with an error after the good
  entries. The readers now stop at the header's tail, as the header is
  written last: every entry it describes is shown, the unfinished one
  is not.
- **The shutdown hook runs after the final sweep even at the task
  limit.** The final SIGKILL sweep did not wait for the killed to exit
  and nothing reaped them any more, so every one stayed a zombie until
  the reboot. With the system at its task limit (a fork bomb, a pids
  cgroup, RLIMIT_NPROC) the shutdown hook's fork failed with EAGAIN and
  the hook never ran. The sweep now waits up to the shutdown grace for
  the killed to be gone and reaps them, as systemd's shutdown does and
  as dinit's PID 1 keeps doing while its shutdown runs. A process that
  SIGKILL cannot end (stuck in uninterruptible sleep) now holds the
  shutdown for that grace (3s by default, `--shutdown-grace`) once more.

- **Shutdown no longer waits out its emergency timeout after a stop in
  a restart delay.** A dependent that started while a service was
  stopping asked for its restart, which waited out `restart-delay`;
  stopping the service in that delay called the restart off while the
  dependent still held it, and when the dependent stopped later nothing
  took the service off the active count. Every service was STOPPED, and
  the event loop waited for the count to reach zero until the emergency
  timeout. Found by the new control protocol fuzzer.

- **`slinitctl stop` during a restart delay stops the service.** Between
  a process's exit and its restart (a crashing service with `restart`,
  or the middle of `slinitctl restart`) the service is STOPPED but still
  wanted up. A stop then, forced or not, answered "already stopped" and
  changed nothing, and the service started again when the delay ran out.
  The stop now drops the service's activation first, as dinit's does.
  Found by the new control protocol fuzzer.

- **A stop in a restart delay no longer leaves a hard dependent
  starting for good.** The two fixes above call the restart off; a
  `depends-on` dependent that had started during the delay kept waiting
  for a restart that would not come, stayed STARTING, and held the
  service on the active count, so a second stop changed nothing and a
  shutdown waited for it. The stop now stops such dependents, as dinit's
  does, and their release settles the service.

- **A service pinned while starting no longer keeps its dependencies
  up after a shutdown.** `start --pin` on a service still waiting for a
  dependency (or still starting) put off the release of its
  dependencies, and the shutdown's unpin made up for it only for a
  service already STARTED. Once it started it saw it was no longer
  wanted and stopped, still holding its dependencies, so they stayed
  STARTED, with no stop logged, and the shutdown waited out its
  emergency timeout (seen with a scripted service in the -race stress
  run). A service that stops with nothing requiring it now lets go of
  its dependencies.

- **A start refused by a stop pin no longer leaves its dependents
  waiting.** `stop --pin` on a service still stopping, then a start of
  a service that depends on it: the dependent waited for it, the pin
  refused the restart once the stop ended, and the dependent waited for
  good, holding the service on the active count. Once the dependent let
  go, every service was STOPPED and the shutdown still waited out its
  emergency timeout. The refused start now fails the dependents, as a
  start refused on a stopped service already did.

- **`rm-dep` drops the pin it carried.** With `start --pin` on a
  service, its hard dependencies are pinned through it; removing one of
  the edges in between left the dependency pinned by a dependent it no
  longer had, so it could not be stopped again and a shutdown waited for
  it until its timeout.

- **`rm-dep` no longer leaves the dependency stopping for good.** A
  dependency stopping waits for its dependents to stop; removing the
  edge to a dependent it was waiting for (one in the middle of a
  `restart`, say) did not tell it, so it stayed STOPPING and a shutdown
  waited for it until its timeout.

- **A failed start drops its pin from the dependencies too.** A failed
  start clears the service's start pin, but the pin had also reached its
  hard dependencies, and they kept it: after `start --pin` on a service
  that then failed to start (again), its dependencies could not be
  stopped any more, and a shutdown waited for them until its timeout.

- **A server-side restart during a shutdown is refused.** A stop
  request with the restart flag (0x04, dinit's restart) sent once a
  shutdown had begun stopped the service and started it again,
  explicitly active, with nothing left to stop it, so the shutdown
  waited for it until its timeout. It is now answered "shutting down",
  as dinit answers it, also when the shutdown begins between the stop
  and the start. `slinitctl restart` sends a stop and a separate start,
  which was already refused. *Compat:* such a request during a shutdown
  fails instead of restarting the service.

- **`slinitctl add-dep`/`rm-dep` with `prepared-by` work.** slinitctl
  accepted the kind and slinitctl(8) documents it, but the daemon took
  only the kinds up to `after` and refused every prepared-by request, so
  the command always failed with "reply 52".

- **`add-dep` no longer leaves a running service on a hard dependency
  that is down.** A `depends-on` edge from a service that is up to one
  that is not STARTED was installed, and the target asked to start; one
  that failed left the dependent STARTED on a STOPPED hard dependency
  still counted as required, and one that waits (a triggered service)
  left it STARTED on one that never came up. The edge is now refused
  with NAK, as dinit refuses it; start the target first. Found by the
  new control protocol fuzzer. *Compat:* `slinitctl add-dep A depends-on
  B` with A running and B not started now fails ("add-dep failed")
  instead of starting B; a stopped A, a started B and the soft kinds
  are unchanged.

- **A milestone dependency of a pinned service could never be stopped
  again.** `start --pin` on a service whose `depends-ms` dependency was
  still starting passed the pin to that dependency; once it had started
  the edge was soft, and unpin walked only hard edges, so the dependency
  kept the pin after its dependent was unpinned and stopped. Stop, a
  forced stop and shutdown all left it running, so a shutdown waited on
  it. Unpin now travels milestone edges too. Found by the new control
  protocol fuzzer.

- **A `start` racing a shutdown no longer holds the shutdown for 90
  seconds.** `start` (with or without `--pin`), `start-all` and `once`
  checked for a shutdown in progress, then started the service in a separate
  step; a shutdown that began in between had already stopped and
  unpinned everything, so the service came up explicitly active, nothing
  stopped it again, and the shutdown waited its full timeout. The check
  and the start are now one step, as in dinit. *Compat:* such a start is
  answered "shutting down" instead of being accepted, and `start-all`
  stops at the point the shutdown began.

- **`reload-signal` no longer races a reload of the service.** It read
  the configured signal without the graph lock while `reload` rewrote it
  under that lock. Found by a `-race` stress run of the daemon.

- **The description, metadata and bundle-member queries no longer race a
  reload.** They built their replies from strings and a list that
  `reload` rewrites under the graph lock (the bundle list in place),
  without taking it, so a reply could come from a torn value. Found by a
  `-race` stress run of the daemon.

- **`start`, `stop` and `start-all` no longer race a reload over the
  manual-start flags.** They read `manual`, `refuse-manual-start` and
  `refuse-manual-stop` without the graph lock while `reload` rewrote
  them under it. Found by a `-race` stress run of the daemon.

- **A process exiting no longer races a reload of its service.** The
  exit handlers of process, bgprocess and scripted services read the
  service's flags and `inittab-id`/`inittab-line` before taking the
  service set's lock, while `reload` rewrites them under it; the inittab
  fields are strings, so the read could tear. Found by a `-race` stress
  run of the daemon.

- **`enable` and `disable` no longer race a reload of the same service.**
  They read the service's `enable-via` without the graph lock while a
  `reload`/`reload-all` rewrote it under that lock; the value is a string,
  so the read could tear. Found by a `-race` stress run of the daemon.

- **A control socket that could not be bound at boot no longer crashes
  PID 1 later.** When `/run` had no free inode at boot (a local user can
  fill it, and `/run` survives a soft-reboot), slinit went on without
  its control socket, as intended; but the first connection to the
  socket a later SIGUSR1 recreated, or the first `pass-cs-fd`
  connection, dereferenced a context that the failed bind had never set,
  and PID 1 panicked.

- **slinit-logind reaps the `slinit-shutdown` it starts.** PowerOff,
  Reboot, Halt and the power/reboot keys started `slinit-shutdown` and
  never waited for it. When the request did not take the machine down,
  each one left a zombie child of slinit-logind for good, and a pidfd
  until a garbage collection.

- **slinit-supervise-daemon closes its copies of a respawned daemon's
  stdio.** Each start opened the daemon's stdin, stdout and stderr
  (`/dev/null`, `--stdout`/`--stderr` files, or a logger pipe) and kept
  them after handing them to the child, until a garbage collection ran.
  A crash-looping daemon grew the supervisor's descriptor table by three
  per respawn, and with `--stdout-logger`/`--stderr-logger` every old
  logger kept running, never seeing EOF.

- **`/dev/null` is an empty file again for env-file, env-dir and
  load-credential.** The opens that keep a FIFO from freezing PID 1
  (unreleased) also refused `/dev/null`: an `env-file = /dev/null`
  logged an error on every start, an env-dir entry linked to `/dev/null`
  (runit's way to unset a variable) no longer unset it, and
  `load-credential` from `/dev/null` failed the start. slinit's own
  `--env-file`, read once at start-up with no lock held, again accepts a
  pipe (`slinit -u --env-file <(...)`), which made a user-mode slinit
  exit.

- **slinit no longer holds an OS thread per running child, and survives
  task exhaustion.** Waiting for a service's process parked a thread in
  `waitid` for the process's whole life, so 2000 running services meant
  about 2000 threads (and 157 MB RSS). Under `RLIMIT_NPROC` or a cgroup's
  `pids.max`, the fork that hit the limit became a failed start, but the
  next thread the Go runtime needed failed too and slinit aborted with
  `pthread_create failed` / SIGABRT, a kernel panic as PID 1. The wait
  now parks in the netpoller on the child's pidfd and reaps it once
  readable: 2000 running services take 18 threads and 59 MB, so the
  thread count no longer grows with the number of children. slinit can
  still abort if the limit is reached before the Go runtime has grown
  its own few threads (up to about GOMAXPROCS). Exit statuses still come through the exit router when PID 1's
  reaper collects the child first. Kernels without pollable pidfds
  (before 5.4) keep the old wait.

- **slinit no longer aborts when task exhaustion hits before the Go
  runtime has made its threads.** The runtime creates OS threads
  lazily, for a GC cycle or a goroutine in a blocking system call, and
  when `RLIMIT_NPROC` or `pids.max` refuses one it aborts with
  `pthread_create failed`, a kernel panic as PID 1. slinit now makes
  GOMAXPROCS+16 threads at start-up and lets them go idle; the runtime
  reuses idle threads before making new ones and never ends them.
  Booting 2000 services under a task limit died in 4 of 40 runs with
  the limit 800 tasks away and 13 of 30 with it 100 away; with the
  reserve, 0 of 40 and 0 of 20. slinit starts with about 35 threads
  instead of 18 (12 CPUs).

- **Output loggers and ad-hoc commands no longer hold an OS thread
  while they run.** Waiting for an `output-logger`/`error-logger`
  process, a hook, a health check or a cron job blocked a thread in
  `waitid` until it exited: 500 services with an output logger meant
  514 threads, and under `RLIMIT_NPROC` or `pids.max` slinit aborted
  with `pthread_create failed` as soon as the next one was refused
  (1000 logged services with the limit 800 tasks away: 20 of 20 runs
  died). The wait now parks in the netpoller on the child's pidfd and
  only then collects it (0 of 20). Kernels before 5.3 keep the old wait.

- **An ad-hoc command's wait no longer hangs on an unrelated process
  after pid reuse.** The netpoller wait above opened the child's pidfd
  by pid after it had started; had PID 1's reaper collected the child
  first and its pid gone to another process, the hook, `ifup` call or
  logger supervisor waited until that process exited, with no timeout
  (`sleep 30` on the reused pid: still blocked after 10 s). The pidfd
  now comes from `clone` itself, so it can only name the child.

- **`--cpu-affinity` pins all of slinit, not one thread of it.** It
  called `sched_setaffinity` for the calling thread only, and after the
  thread reserve had been made: `slinit -u --cpu-affinity 0` on 12 CPUs
  left 34 of 35 threads on every CPU. New threads copy their creator's
  mask and a child copies the forking thread's, so a command forked
  from another thread without an affinity of its own (a hook, a health
  check, a cron job) could land on any CPU: 18 of 20 did in the test.
  Every thread is now set. Compat: such commands now run within the
  `--cpu-affinity` set, as the option documents.

- **An on-demand service waiting for its first client no longer holds
  an OS thread.** Each `socket-activation = on-demand` watcher sat in
  `poll(2)`: 500 such services meant 518 threads, and with 1500 other
  services running under a task limit slinit aborted with
  `pthread_create failed` in 20 of 20 runs. The sockets are now watched
  through an epoll instance that waits in the netpoller (0 of 20); the
  sockets the service inherits are not touched.

- **`/etc/hostname` is read the way systemd reads it.** As PID 1, slinit
  passed the whole file to `sethostname`, so a comment line above the
  name became part of the hostname, and `host.example.com.` kept its
  trailing dot. slinit-hostnamed then judged that dotted name invalid,
  reported no static hostname and replaced the kernel's name with the
  default one. Both now take the first name line and normalise it as
  systemd's `hostname_cleanup` does (trailing dots and stray separators
  dropped, cut at 64 bytes); a name that is still invalid is ignored.
  *Compat:* characters systemd does not allow are dropped, so
  `my_host` in `/etc/hostname` now names the host `myhost`. PID 1
  leaves the kernel's name alone when it already equals the file's
  line as written, so a container whose runtime set `my_host` is not
  renamed.

- **PID 1 died once about 9900 services were running at the same
  time** ("fatal error: thread exhaustion"). Waiting for a child holds
  an OS thread for as long as the child runs, and the Go runtime kills
  a process past 10000 threads. slinit now lifts that limit to the
  kernel's own task ceiling: 10500 running services boot and stay up
  (2.9 s, 712 MiB RSS) where the same set used to kill the daemon
  before the boot finished.
- **slinit-journald (binary format) read the DATA hash table's size
  from disk for every field of every entry**, one `pread` each, though
  the table is sized when the file is created and never changes. The
  size is now read once per open file: an append to a file holding 50k
  entries went from 5.42 to 4.57 µs, and ingesting 100k events from
  2.80 to 2.56 s of journald CPU.
- **`slinitctl list` grew its reply buffer one service at a time**,
  copying it on each doubling. It is now sized before the first service
  is framed: a list of 4000 services allocates 950 KiB instead of
  1467 KiB per request.
- **Kernel messages stopped reaching the journal after the first burst
  that overran the kernel log ring.** A read of `/dev/kmsg` fails with
  EPIPE when records were overwritten before slinit read them, and the
  reader took that as fatal and stopped for the rest of the boot. It now
  carries on from the oldest record left, as systemd-journald does.
- **A journal query filtered on the boot alone returned every event.**
  The ring buffer's "no filter set" fast path did not look at the boot
  ID, so a `boot_id`-only `CmdJournalQuery` got events of every boot,
  while the same query with any other filter added dropped them.
- **`slinitctl start` of a service that does not exist said "could not
  be loaded" instead of "not found".** The loader reports a missing
  description as a load error wrapping "not found", which the control
  server answered with the generic load-error reply; dinit answers
  NOSERVICE, and so does slinit now, for the service's own description
  and for a missing dependency's. Compat: a script matching slinitctl's
  "could not be loaded" text for a missing service now sees
  "service 'X' not found"; a client checking the reply code sees
  `RplyNoService` (60) where it saw `RplyServiceLoadErr2` (72).
- **The clock timestamp was not saved on a normal shutdown.** slinit
  wrote `/var/lib/slinit/clock` after unmounting the filesystems and
  remounting `/` read-only, so the write failed (logged only at debug
  level) and the next boot's clock guard on a machine without a working
  RTC started from whenever the file was last written: the previous
  clock correction, not the last shutdown. It is now written before the
  shutdown hook and the unmounts.
- **A restarted `log-type = buffer` service's output was lost, and the
  service could block writing it.** Each run gets a new pipe, but the
  reader was not started for it while the previous pipe's reader was
  still running, which it is for as long as anything the old run left
  behind (a setsid'd child, a daemonised helper) holds that pipe open.
  Nothing read the new pipe: `slinitctl catlog` never showed the new
  run, and once 64 KiB were written the service hung in `write(1)`.
- **Rescue mode could hang before the shell on a mount that never
  finishes.** `mount -a` runs with a 30 s timeout so that an unreachable
  NFS server cannot keep the operator out, but the timeout killed only
  `mount`: a helper it had forked (`mount.nfs`) still held its output
  pipe, and slinit waited for that pipe for ever. It now gives up on the
  output 2 s after the timeout and starts the shell.
- **Reloading a stopped service did not take away a log setting the
  file no longer had.** With `logfile`, `log-type` or `stderr-logfile`
  removed from the description, `slinitctl reload` left the service
  writing to the old log file or buffer, or still splitting stderr into
  the old stderr file, until slinit restarted. A reload now leaves the
  log settings as a fresh load of the file would.

- **A FIFO named in `required-files` froze PID 1**: the readability check
  opened it and waited for a writer with the service set's lock held.
- **A FIFO at a `lock-file` path froze PID 1**: the start opened it for
  writing with the service set's lock held and waited for a reader; the
  start now fails as for any lock-file that cannot be opened.
- **A FIFO or terminal named by `condition = file-value` froze PID 1**:
  the check opened and read it with the service set's lock held. It is
  now read without blocking; an empty FIFO reads as empty.
- **A `load-credential` source that was a FIFO froze PID 1**: the start
  read it with the service set's lock held and waited for a writer; a
  source linking to `/dev/zero` was read without end. Sources must now be
  regular files of at most 1 MiB (systemd's limit, and the size of the
  credentials tmpfs, so a larger one could not be stored before either).

- **A restart of an fd-store service leaked the stored descriptors in
  PID 1**: the entries handed to the new process (`file-descriptor-store-max`)
  were never closed on slinit's side, and stayed open until a garbage
  collection ran their finalizers. Measured: 2 stored fds, 40 restarts,
  81 pipe fds open in slinit (3 after the fix). They are closed right
  after the fork now.
- **A shared-logger producer's pipe stayed open in PID 1 after every
  start**: slinit kept its copy of the write end of the pipe the mux
  hands each `shared-logger` producer, so the mux's reader for that
  producer never saw end-of-file when the producer exited, and every
  start left one more fd open until a garbage collection. Measured with
  the collector off: 30 start/stop cycles, 33 pipe fds in slinit, for
  process, scripted and bgprocess producers alike (3 after the fix).
- **PID 1 kept a pidfd for every child its orphan reaper collected
  first**: when the reaper won the race with a service's own wait, that
  wait failed and Go kept the process's pidfd until a garbage collection.
  Measured with slinit as PID 1 and the collector off: a crash-looping
  service, 150 restarts, 40 pidfds open (none after the fix). The handle
  is released as soon as the wait reports no status. Hooks, health checks
  and cron commands still leave theirs to the collector: releasing it
  there also cleared the pid their callers kill the process group by.
- **PID 1 kept a pidfd for every hook, health check or cron command its
  orphan reaper collected first**: the same leak for commands run by
  RunAdhoc. Measured with slinit as PID 1 and the collector off: a
  service with pre-start, post-start, pre-stop and finish hooks, 2000
  start/stop cycles, 602 pidfds open (none after the fix). The handle is
  now released once the wait has returned, and the command's pid is
  kept for the callers that kill its process group afterwards.
- **PID 1 kept a pidfd for every output-logger restart its orphan reaper
  collected first**: the same leak in the logger supervisor. Measured
  with slinit as PID 1 and the collector off, killing a service's
  `output-logger` once a second: 53 more pidfds open after 540 restarts
  (none after the fix).

### Changed

- **Every event sent to slinit-journald went through `encoding/json`**:
  PID 1 encoded each journal event (every state transition, every
  captured service output line) by reflection, into a fresh buffer it
  then copied. Events are now encoded by hand into a reused buffer; the
  bytes on the wire are json.Marshal's, held to it by a differential
  test and a fuzz target. Benchmark with a listener bound: 2.58 to 1.60
  us per state event, 2.15 to 1.45 us per 100-byte output line, 13 to 4
  allocations. `slinit-journalctl` queries answered from the ring use
  the same encoder.

- **An event emitted with no slinit-journald listening still read the
  clock twice and took three locks for its IDs**: PID 1 stamped each
  event's time, then read the clock again to check its redial backoff,
  unwrapped the last dial error, and read the boot ID, machine ID and
  hostname under three separate read locks. One clock reading now serves
  both and the IDs come under one lock. Benchmark without a listener:
  373 to 298 ns per state event, 332 to 255 ns per 100-byte output line.
  What is delivered, and when the emitter redials, is unchanged.

- **Each captured output line built its own one-entry fields map**: the
  journal event of every line a rotated logfile accepted carried a fresh
  `SLINIT_TARGET_PID` map, two of the line's four allocations, kept
  alive in the ring. The lines of one pid now share one map (nothing
  writes to an emitted event's fields). BenchmarkLogRotatorThroughput,
  journal without listener: 193 to 240 MiB/s, half the allocated bytes;
  with a listener, all three journal changes: 32 to 51 MiB/s.

- **A stop put off by a start pin was lost if the pin went
  while the service was still starting**: `release`, `stop --force` or a
  dependency's forced stop on a start-pinned service is held until the
  pin goes, but `unpin` (and the pin a pinned dependent lends its hard
  dependencies) carried it out only for a STARTED service, as dinit
  does. A service unpinned while STARTING kept starting, and one that
  does not start by itself never stopped: `slinitctl --no-wait --pin
  start` of a triggered service waiting for its trigger, then a
  shutdown (which unpins everything), left the shutdown waiting out its
  emergency timeout. The held stop is now carried out on unpin for a
  STARTING service too. A start pin could also let a hard dependency
  stop under a pinned dependent still STARTING (waiting for another
  dependency); that dependency stayed in the active count after both
  had stopped, again holding the shutdown to its timeout; so did a
  service pinned by `start --pin` while it was STOPPING and stopped with
  the pin up. The active count is now kept per service, and `unpin` of a
  STOPPED service nothing requires takes it off. *Compat:* a service with such a held
  stop, unpinned while STARTING, now has its start interrupted (a
  `type = process` start, or a scripted one with `start-interruptible`,
  gets SIGINT; one still waiting for dependencies stops at once)
  instead of completing it and stopping straight after; a start that
  cannot be interrupted still completes first, as before. `unpin` alone,
  without a held stop, still leaves an explicitly started service
  starting, as before and as in dinit.

- **A rotated or filtered logfile wrote each line with its own
  write(2)**: a service whose `logfile` goes through the log rotator
  (`log-max-size`, filters, rate limit, alert file...) cost PID 1 one
  write and one mutex round trip per line. The reader now writes the
  lines of one read chunk with a single write, cut at the line where
  rotation falls. If that write fails, each line gets what its own write
  would have had (same bytes on disk, size accounting, min-files drain).
  A logfile that is not a regular file (FIFO, device), an
  `output-logger` beside it, or a syslog forwarder keeps per-line
  writes. Benchmark: 268 to 751 MiB/s without the journal, 95 to 147
  MiB/s with it. *Compat:* journal events for a chunk's lines are sent
  after the chunk's file write rather than after each line's.

- **A mistyped shutdown time shut the machine down at once**:
  `slinitctl reboot 10:3O`, `slinitctl poweroff +5min` or
  `slinitctl shutdown halt soon` took the word that was not a time as
  the wall message of an immediate shutdown, instead of refusing it as
  SysV `shutdown` and `slinit-shutdown` do. A word after the kind that
  is not a time is now a usage error (exit 2) and nothing is sent.
  *Compat:* a wall message given as bare words needs a time before it
  (`slinitctl reboot now going down`) or `-m`; `-k` is unchanged.

- **slinit-journald no longer appends to a binary journal its last
  writer did not close**: the writer fills an entry's array slot and
  hash-bucket links before it rewrites the header, so after a crash in
  that window the restarted daemon wrote its next entries over objects
  those already named, and the day's file then read with an entry twice
  or, once a new ENTRY_ARRAY was involved, not at all. A file still
  marked online is now rotated as it is, under a rotation's name
  (`DATE.NANOS.journal`), and a new file started, as systemd-journald
  does with a dirty file. *Compat:* after slinit-journald is killed, or
  the machine loses power, the rest of that day goes into a new file;
  `journalbin.NewWriter` on such a file returns `journalbin.ErrDirty`.
- **A FIFO in an `env-dir`, or an `env-file` that is one, froze PID 1**:
  the start opened it with the service set's lock held and blocked until
  something opened the other end, stopping every start, stop and
  control command; an `env-dir` entry linking to `/dev/zero` was read
  until PID 1 ran out of memory. Both are now read only when they are
  regular files (symlinks to one are still followed). *Compat:* an
  `env-file` or `env-dir` entry that is a FIFO, socket or device is
  now skipped with an error in the log instead of read.
- **A `log-file` that is a FIFO with no reader froze PID 1**: the start
  opened it for writing with the service set's lock held and waited for
  a reader. *Compat:* such a start now fails (ENXIO) instead of waiting;
  a FIFO whose reader is already running works as before.
- **A rotated `log-file` or `alert-file` that is a FIFO with no reader
  froze PID 1 on the next restart**: the log reader blocked opening it
  with its lock held, and the restart's `Close` waited for that lock
  under the service set's lock. *Compat:* lines are now dropped until a
  reader is there (the log-file is retried on each line; the alert-file,
  as for any open failure, is disabled for the rotator's lifetime).
- **A FIFO in a service directory froze service loading**: a service
  description, `.override`, overlay in `/etc/slinit.conf.d`, `@include`
  target or executable in an init.d directory that was a FIFO blocked the
  load with the loader's lock held, so every later start or reload of an
  unloaded service waited too. *Compat:* such a file is now refused with
  "not a regular file" (an init.d FIFO is not treated as a script); a
  symlink to `/dev/null` still reads as an empty file.
- **A rotated `log-file` FIFO whose reader stopped reading froze PID 1
  on the next restart**: the log reader blocked in write with its lock
  held. The restart now cuts that write off, as it already did for an
  `output-logger` that stopped reading; the line in flight is lost to
  the FIFO.
- **A `standard-input-file` that is a FIFO froze PID 1**: the start
  opened it with the service set's lock held and waited for a writer.
  *Compat:* the service now starts at once. Its fd 0 is opened
  read-write (when slinit may write the FIFO), so a read waits for data
  instead of returning end-of-file while no writer is connected; in
  exchange the service no longer sees end-of-file when the last writer
  closes.

## [4.0.3] — 2026-11-26

**A large fix release on the 4.0 long-term-support line, and a
deliberate exception to its own rule.** STABILITY.md keeps changes a
working setup could notice out of a patch release. The 23 entries under
*Changed* below are such changes: each fixes a fault, but in a way a
setup could see, and each carries a *Compat* note saying what differs.
They ship in 4.0.3 rather than wait for 4.1 because they remove real
bugs from the line people run; read the *Compat* notes before
upgrading. The control protocol stays at version 7.

Fixes found by an audit of the whole tree: PID 1 crash and hang paths,
seccomp and sandbox bypasses, a local root through slinit-logind,
journal forgery, and many lifecycle and converter faults. Several
security fixes change behaviour a working setup could notice; each such
entry carries a *Compat* note saying what differs, as STABILITY.md
requires.

### Security

- **`pre-start-command` and `post-start-command` ran as root** whatever
  `run-as` said; systemd runs `ExecStartPre=`/`ExecStartPost=` as
  `User=`. They now run with the service's run-as user, group and
  supplementary groups. As in systemd, a leading `+` runs a command with
  full privileges (`pre-start-command = +/bin/mkdir -p /run/foo`); it is
  accepted on pre-start, post-start, stop, finish, pre-stop, control and
  exec-condition commands, and systemd's `+` (and `!` on start hooks) is
  translated to it. *Compat:* a start hook of a `run-as` service that
  needed root must now be written with `+`.
- **Auxiliary commands ignored `run-as`**: `cron-command`,
  `healthcheck-command`, `unhealthy-command`, `exec-condition`,
  `log-processor` and `env-generator` ran as root under PID 1 whatever
  the service's `run-as` said. They now run with its run-as user,
  supplementary groups, working directory and environment, as systemd
  runs `ExecCondition=` and the rest. (`pre-start-command` and
  `post-start-command` still run as root; see slinit-service(5).)
- **systemd units: a commented-out line inside a `\` continuation was
  executed as arguments** (`ExecStart=/usr/bin/foo \` /
  `#  --insecure \` / `--bar` ran foo with `#` and `--insecure`). Comment
  lines are now skipped inside a continuation, as systemd does. This
  affects units loaded directly as well as `slinit-systemd-convert`.
- **The converters and slinit-init-maker wrote through symlinks**:
  run as root into `/etc/slinit.d`, a planted `NAME -> ../victim` (or,
  for init-maker, a planted `NAME.tmp`) made them rewrite a file outside
  the output directory. Output is now written to a fresh temporary file
  and renamed into place, and a symlink at the destination is refused
  (exit 1). The converters still regenerate existing regular files.
- **The machine registry trusted a bare pid**: after a container's
  launcher was SIGKILLed its entry stayed, and once the pid was reused
  `machinectl` showed the unrelated process as the container and
  `journalctl -M` (as root) read the host's journal through its
  `/proc/PID/root`. Entries now record the process start time; a
  mismatch shows as `reused` and `journalctl -M` refuses it. A newline in
  `--class`/`--service`/`--root` could forge `ROOT=` and is rejected; a
  machine named `X.tmp` is no longer hidden and overwritten.
- **slinit-cgtop printed cgroup names raw**: a user with a delegated
  subtree could put terminal escapes in a name. They are shown as
  `\xNN` now.
- **slinit-supervise-daemon used an inherited environment variable as
  its supervisor switch**: the daemon and everything it started carried
  `SLINIT_SSD_SUPERVISOR=1`, so a `slinit-supervise-daemon --stop` run
  from such a shell turned into a supervisor, deleted the real pidfiles
  and left the service untracked. A private argument only honoured with
  `--start` replaces it, and the variable is scrubbed.
- **slinit-supervise-daemon `--signal` signalled whatever pid the
  `.daemon` pidfile named**, even with no supervisor running, and a
  reused pid made `--start` refuse. The daemon must now be the running
  supervisor's child, signalled through a pidfd.
- **slinit-mount bind mounts ignored `ro`, `nosuid`, `nodev` and
  `noexec`**: the kernel drops those flags on a bind, so
  `options = bind,ro,noexec` gave a writable, executable mount. A second
  `MS_REMOUNT|MS_BIND` now applies them (keeping the source's locked
  flags); if it fails the bind is undone. fstab-only options
  (`defaults`, `nofail`, `_netdev`, `x-*`, ...) are no longer passed to
  the filesystem, where they failed with EINVAL, and `rw`, `exec`,
  `suid`, `dev` clear their flags.
- **slinit-resource (Pacemaker agent) reported a STARTING service as
  stopped and `stop` then did nothing**, so the cluster could start it on
  a second node while it still came up on the first. Only STOPPED is
  "not running" now; `stop` stops any other state and waits up to
  `stop_timeout`, and `start` waits for STARTED up to `start_timeout`.
- **slinit-svc-value accepted `RC_SVCNAME=../..`** and wrote outside
  RC_SVCDIR; the name is now validated like a key. An explicit empty
  value is stored, as in OpenRC, instead of deleting the key.
- **slinit-seedrng followed symlinks in the seed directory**: a
  `seed.no-credit` symlink made root create or truncate any file, a
  `seed.credit` symlink had its target credited as entropy, and a FIFO
  blocked boot with the directory lock held. Seeds are now opened with
  `O_NOFOLLOW|O_NONBLOCK`, must be regular files, are read up to 512
  bytes (a longer one is truncated, not lost) and the new seed is
  written to a fresh inode. A seed directory not owned by the caller or
  writable by group/others is refused.
- **Hook scripts ran as root whoever owned them.** Anything executable
  under `/etc/slinit/hooks.d/<point>/`, `/etc/rc.local.d/` or
  `/etc/rc.local` ran; a directory or script left group- or
  world-writable gave a local user root at the next boot or shutdown.
  Scripts and directories not owned by root or writable by group or
  others are now skipped with a warning, and a symlinked hook directory
  is refused.

- **A service with no cgroup of its own acted on every service sharing
  the daemon's default cgroup.** Its cgroup kill (`kill-mode =
  control-group`, `kill-all-on-stop`, `oom-policy = kill`) signalled
  every process there - stopping one converted unit could SIGKILL sshd
  and the gettys - and `delegate = yes` chowned that shared cgroup to
  the service's user, who could then move, freeze or limit root's
  services. Kill, freeze, the OOM and pressure watchers, the
  `exit-type = cgroup` drain wait, `guess-main-pid` and delegation now
  act only on a cgroup the service has through `cgroup =` or `slice =`;
  `delegate = yes` without one is reported at load.

- **slinit-getty did not take its tty back from the previous session**:
  a tty left owned by the last user, or a process of theirs holding it,
  could read the next login. Before the prompt getty now makes it
  root-owned (group tty, 0620) and hangs it up, as agetty does. It also
  never got a controlling terminal when run as the man page showed:
  services start as process-group leaders, which cannot create a
  session. The examples now use `new-session = yes`, and getty warns
  when it lacks a session.

- **slinit-nspawn gave a container no isolation beyond namespaces.** It
  now gives it a fresh `/dev` (null, zero, full, random, urandom, tty, a
  private devpts, `/dev/shm`, and the console) on a rootfs mounted nodev,
  makes `/proc/sys` and the kernel-facing `/proc` entries read-only and
  masks kallsyms/kcore/keys/sysrq-trigger/timer_list, narrows the
  capability bounding set to systemd-nspawn's default, adds a cgroup
  namespace, and installs systemd-nspawn's seccomp deny-list. *Compat:*
  a container that relied on its image's device nodes, wrote sysctls, or
  needed CAP_SYS_TIME/MODULE/RAWIO/NET_ADMIN (host network) or mlock no
  longer gets them; 32-bit binaries are refused by the filter; an init
  in the container should not mount devtmpfs (`--devtmpfs-path=`).
  Untrusted images still need a user namespace, which is not provided.

- **`shutdown +N` with a large N powered the machine off at once**: the
  minutes overflowed to a negative delay, which took the immediate path
  (or wrapped to a few seconds on the wire). Delays that do not fit are
  now an error, in `shutdown` and `slinitctl shutdown`.
- **Any local user could move the journal to tmpfs**: slinit-journald's
  admin socket was 0666 and did not check the sender, so an
  unprivileged `relinquish-var` stopped persistent logging. It is 0600
  and accepts root only. *Compat:* `slinit-journalctl --flush` and
  `--relinquish-var` now need root.
- **slinit-getty gave an unauthenticated root shell when login could not
  run** (missing, or exec failing during an upgrade): it fell back to
  `/bin/sh`. It now tries only sulogin, which authenticates, and
  otherwise exits so the supervisor respawns it.
- **slinit-watchdogd left the device armed with nobody feeding it** when
  setting the timeout or the first keepalive failed, and panicked
  (resetting the machine a second later) with `-t 1`. Setup errors now
  disarm, and the timeout is bounded and read back from the driver.

- **A crafted journal file made `slinit-journalctl` (root with
  `--image`) allocate gigabytes**: overlapping entry arrays turned 96 KB
  into 13.5 million offsets, and one large DATA object shared by many
  entries was copied for each. Arrays may no longer overlap, the offset
  count is bounded by the file size, and shared payloads are read once.
- **`--verify` could be fooled by editing unsealed header fields**:
  pointing the tail offset at the start made it check nothing while the
  readers returned every (tampered) entry, and clearing the sealing flag
  made it report "nothing to verify" with status 0. It now walks the
  whole file, checks the header against what it walked, and fails an
  unsealed file when a key is given.
- **`journalctl --update-catalog --root DIR` overwrote host files** through
  a symlink planted in the image; it now writes inside the root only.
- **`journalctl -M` / `--image` followed container- and image-controlled
  symlinks onto the host**, so a container could show the host's journal
  as its own; paths are resolved inside the root (openat2
  RESOLVE_IN_ROOT). Binary `.journal` files are now found there too.

- **Several confinement options were weaker than written.**
  - `restrict-namespaces` still let a service make a new mount namespace
    through `unshare(UNSHARE_EMPTY_MNTNS)`, `open_tree(OPEN_TREE_CLONE)`
    or `fsmount()`; they are refused as in systemd.
  - `read-write-paths` re-opened deeper read-only mounts made by
    `protect-home = read-only` or `bind-read-only-paths`; the deeper path
    now wins, as in systemd.
  - `protect-hostname` left `/proc/sys/kernel/hostname` and `domainname`
    writable; they are read-only now (it implies a mount namespace).
  - `~@file-system` did not deny `file_getattr`/`file_setattr`, absent
    from the syscall table; the generator now fails on any such gap.
  - `protect-home = tmpfs` mounted writable tmpfs; they are read-only,
    `/root` 0700, as in systemd.
  - systemd units dropped `RestrictAddressFamilies=~...`,
    `RestrictNamespaces=<list>` and `ProtectHostname=private` with a
    warning; they are now translated (stricter where they cannot be
    exact), and an empty `CapabilityBoundingSet=` refuses the unit.
    *Compat:* such a unit no longer loads. `PrivateDevices=yes` is now a
    visible warning (it was a silent note).
  - Repeated `SystemCallFilter=` lines (`@system-service` then
    `~@privileged`) are merged as systemd does instead of failing.

- **The shutdown sentinel directory was trusted whoever owned it**, and
  a symlink there was followed: anyone able to write `--sentinel-dir`
  could halt or reboot the machine. The directory must now be root's and
  not group- or world-writable, and only a regular file owned by root
  triggers. *Compat:* a looser existing directory disables the watcher
  (logged as an error).

- **Any local user could cut slinit-logind off the bus.** Descriptors
  sent with a D-Bus call were never closed, whatever the method, even
  for a rejected call; polkitd's own `GetUnitByPIDFD` on every
  authorization check leaked one. At the fd limit godbus dropped the
  connection and logind idled without its bus name until reboot. Every
  D-Bus daemon (logind, hostnamed, timedated, localed) now closes the
  descriptors of a call once its reply is sent, and exits when its bus
  connection is lost so its supervisor restarts it. A call whose body
  holds an array of descriptors is still dropped by godbus with them
  (an upstream limit).
- **slinit-logind:** hidraw devices are revoked when their session
  leaves the foreground, as systemd does (a background session could
  read the active user's HID input or FIDO key); a non-root
  `ReleaseSession` must name the caller's own session (it was
  authorized by pid alone); VT switches (`ActivateSession`, `SwitchTo`,
  ...) are allowed to root and to the user of the seat's active local
  session, and are otherwise asked of polkit as
  `org.freedesktop.login1.chvt` (anyone could switch the console, or
  activate their own background session and gain its power rights);
  on the system bus the systemd1 stub answers only `GetUnitByPID*` to
  non-root callers and bounds the unit objects it exports; `Inhibit`
  strings over 4 KiB are refused. *Compat:* a VT switch from ssh or a
  background session now needs polkit's consent.
- **slinit-timedated** asks polkit before running anything for a
  `SetTime` caller, and no longer assigns `time.Local` from a handler
  (a data race).

- **`chroot` with a filesystem sandbox or a mount-based protect-\*
  option protected the host and left the jail open**: the runner applied
  those mounts to host paths before entering the jail, so `private-tmp`
  shared the jail's `/tmp` and `protect-system` left the jail's `/etc`
  writable. The combination now refuses to load (and the runner refuses
  it too) until those options resolve under the jail as systemd's
  `RootDirectory=` does. *Compat:* such a service, including a systemd
  unit with `RootDirectory=` and `ProtectSystem=`, no longer loads.

- **slinit-tmpfiles and checkpath could be steered by a user's symlink
  or hard link into changing root's files.** Only the last path
  component was protected: a symlink in a parent directory made `d`
  create and chown outside the tree, `z` re-mode, `r`/`R`/`D` delete,
  `F`/`w`/`L` write or link there, and checkpath create there. `Z`
  checked each entry and then changed it by path, so a user swapping a
  subdirectory for a symlink mid-walk had root chown/chmod e.g. `/etc`
  (the CVE-2017-18078 class); a hard link to `/etc/shadow` was followed
  too. Parents are now resolved one component at a time under systemd's
  CHASE_SAFE rule (a user's link can only lead within that user's own
  files; root's links such as `/var/run -> /run` are still followed), `Z`
  walks by file descriptor, and a hard-linked file is refused while
  `fs.protected_hardlinks` is off. `F` and `w` no longer hang on a FIFO,
  and `w` no longer creates a missing file, as in systemd.

- **slinit-supervise-daemon signalled whatever pid its pidfile named.**
  A world-writable or user-owned pidfile was trusted, so a service user
  able to write it made root SIGTERM, SIGKILL or signal any process
  through `--stop`/`--signal`. Pidfiles now pass the same trust check as
  slinit-start-stop-daemon's (shared in pkg/process), and `--stop` only
  signals a pid that is a supervise-daemon.
- **slinit-inetd** gained `--max-per-source N` (default unlimited, as in
  xinetd), so one remote host can be kept from holding every
  `--max-concurrent` slot; its per-connection children no longer inherit
  `LISTEN_FDS`/`LISTEN_PID`/`LISTEN_FDNAMES` meant for inetd.

- **A reload skipped the checks a fresh load makes.** A `type = process`
  service with `chroot` reloaded as `type = scripted` was accepted and
  would have run outside the jail; `watchdog-timeout` without
  `ready-notification`, the sched/NUMA/stdin/socket/follow-pid rules,
  `log-select` and `alert-level` were unchecked too. Load and reload now
  share one validation step.

- **A service description could crash or stall PID 1 at load or start.**
  `log-buffer-size` and `shared-logger-queue-size` had no upper bound
  (`log-buffer-size = 4611686018427387904` panicked PID 1 in makeslice
  when the service started); they are now capped at 64 MiB and 1<<20
  entries. Byte sizes that overflow int64 are refused instead of
  wrapping negative. `@include` files that include the next one several
  times grew exponentially under the loader lock (about a second at four
  per level); a description now reads at most 256 included files.

- **Any local user could pin about 256 MiB in PID 1 through
  `/dev/log`.** The rate limit counts messages, and each 64 KiB datagram
  was kept in the 4096-slot journal ring. Messages from non-root senders
  are now cut to 8 KiB.
- **Service output could make PID 1's memory grow without bound.** A
  log line of any size went into the journal ring (the 256 KiB message
  cap applied only to `/dev/log`), and a service writing without
  newlines grew the log rotator's line buffer for as long as it wrote
  when `log-max-line-length` was unset. Messages are cut to 256 KiB in
  the ring, and the rotator passes an over-long line on in pieces.

- **A service's first children escaped its rlimits, nice, CPU affinity,
  scheduling policy, ioprio and oom_score_adj.** slinit set them on the
  child from outside after it had started, so whatever the service
  forked in its first moments ran without them: in the VM a shell's
  first `sleep` had `nofile` 1024 instead of the configured 123 and ran
  SCHED_OTHER under a FIFO service. Such a service now runs through
  slinit-runner, which waits at a start gate (a pipe slinit closes once
  the attributes are set) before it does anything else. Without the
  runner the old behaviour remains. Functional case 270.

- **Descriptors a service stored with `FDSTORE=1` leaked into every
  later child of PID 1**, other services under other users included:
  the notify socket received them without close-on-exec.
- **A FIFO at a service's `pid-file` path froze PID 1**: the pid file
  was opened blocking, under the service-set lock, so every start, stop
  and control command waited for a writer. It is now opened
  non-blocking and only a regular file is read. `open-file` (OpenFile=)
  targets are opened non-blocking too, and handed to the service in
  blocking mode.

- **`slinitctl catlog` on a file log could exhaust PID 1's memory or
  hang.** The log tail was read with `os.Open` and `io.ReadAll`: a log
  path pointing at `/dev/zero` was read until PID 1 ran out of memory,
  and a FIFO there blocked the connection for ever. It now opens
  non-blocking, reads regular files only, and never more than the tail
  it returns.
- **One journal query with a long `--grep` pattern held a PID 1 core for
  close to a minute.** The pattern was compiled once per event examined,
  4096 times for a full ring. It is now compiled once per request, and a
  pattern that does not compile is reported instead of silently matching
  nothing.

- **A global `setenv` whose name held `=` crashed PID 1.** The global
  environment index is keyed by the text before the first `=`, so after
  an unset moved the entry, the next set of that name indexed past the
  slice; nothing recovers a panic there. Names that are empty or hold
  `=` or NUL, and values holding NUL, are now refused with BADREQ (a NUL
  also made every later service start fail with EINVAL).

- **`chroot` combined with any runner feature ran the jail's binary as
  root, unconfined.** slinit applied the chroot at fork and then exec'd
  slinit-runner, so the kernel looked the runner up inside the jail. A
  jail without one made the service fail to start; a jail that held a
  file at that path had it run as root, before the credential drop and
  with none of the seccomp, no-new-privs or sandbox the service asked
  for. The runner now enters the jail itself (`--chroot`, `--chdir` for
  `working-dir`), after its sandbox setup and before dropping
  privileges. Functional case 269.

- **On a non-x86-64 build the restrict-\*/protect-\* filters refused
  nothing.** slinit has a syscall table for x86-64 only; elsewhere every
  syscall name is unknown, and the filter compilers skipped a rule they
  could not resolve — so each `restrict-*` filter compiled to "allow
  everything" and the `protect-*` deny list to an empty one, and the
  service ran unprotected without a word. A rule naming a syscall the
  build cannot resolve now fails the compile, and the runner refuses to
  start the service, unless the syscall is listed as absent on that
  architecture.
  *Compat:* a build for another architecture refuses to start a service
  using `system-call-filter`, a `restrict-*`/`protect-*` knob or
  `io-uring-filter`, instead of running it unprotected. Release builds
  are x86-64 only.
- **`restrict-file-systems` left `mount_setattr` open.** It refused
  `mount` and the new mount API but not `mount_setattr`,
  `open_tree_attr` or `pivot_root`, so a service with the privilege to
  mount could still clear `MOUNT_ATTR_RDONLY` from a read-only mount
  and write to it. The three are now refused with `EPERM` too, which
  covers systemd's `@mount` group but `chroot`.
- **A second `system-call-architectures` entry was filtered with the
  wrong numbers.** With `system-call-architectures = native x86`, an
  i386 call was matched against the x86_64 syscall numbers, where it
  means a different call: i386 `mount` (21) is x86_64 `access`, so
  `system-call-filter = ~@mount` let it through, and an allowlist
  admitted whatever its numbers happened to name. slinit has no i386
  table, so a call through a listed foreign architecture now takes the
  filter's refusal action (`system-call-error-number`, kill by default)
  instead — when there is a filter list; with none, the listed arches
  are simply allowed, as `system-call-architectures` alone means under
  systemd. Per-architecture filtering as systemd does it would need
  per-architecture groups and the i386 `socketcall`/`ipc` multiplexers,
  which is not a fix for an LTS release.
  *Compat:* with a filter list, calls through a listed foreign
  architecture (e.g. `x86`) are refused; 32-bit programs no longer run
  under such a filter.
- **An x32 syscall slipped past every seccomp deny rule.** An x32 call
  reports `AUDIT_ARCH_X86_64`, so it passed the architecture check, and
  its number is the x86_64 one with bit 30 set, so it matched no entry
  and took a denylist's ALLOW: `mount` through x32 was allowed under
  `system-call-filter = ~@mount`, as were `unshare(CLONE_NEWUSER)` under
  `restrict-namespaces` and `socket(AF_INET)` under
  `restrict-address-families`. Every filter now kills a call with that
  bit set, as libseccomp and systemd do unless x32 is allowed. (Only a
  kernel built with `CONFIG_X86_X32_ABI` accepts such calls.)
  Syscall number -1 — what a tracer writes to cancel a call, answered
  ENOSYS by the kernel — is not taken for x32.
  *Compat:* x32 calls are killed under every filter.
- **`system-call-log` let a refused call run.** The log list was
  compiled into the same seccomp program as `system-call-filter`, ahead
  of it, and `SECCOMP_RET_LOG` executes the call: with
  `system-call-filter = ~getppid` and `system-call-log = getppid`,
  `getppid()` succeeded. It is now a filter of its own, as systemd
  installs `SystemCallLog=`, so the kernel's most-restrictive rule keeps
  the call refused. A refused call is then reported as the main filter
  reports it — a kill is audited, an errno return (with
  `system-call-error-number`) is not — as under systemd.
- **`pass-environment` and `unset-environment` let slinit's own
  environment through.** slinit-service(5) says both apply to the
  inherited environment, but they filtered only the variables slinit
  added (global, env-file, `setenv`): whatever the kernel or a login
  session had put in slinit's environment reached every service, so an
  `unset-environment` of an inherited name did nothing. They now filter
  the inherited environment too, except that the inherited `PATH` is
  kept unless `unset-environment` names it, as systemd keeps the
  manager's PATH under `PassEnvironment=`. A service without either
  keeps inheriting everything, as before.
  *Compat:* with `pass-environment`, inherited variables other than
  `PATH` (e.g. `HOME`, `TERM`, `LANG`) are no longer passed unless
  listed.
- **A service name could load a description from outside the service
  directories.** Names may contain `/`, and anything may follow `@`;
  the name is joined onto each service, init.d, unit and overlay
  directory, and the join resolved `..`, so `a/../../tmp/x` or
  `x@/../../tmp/x` loaded `/tmp/x`. A name with a `..` path element is
  now refused. Only root (or a user instance's owner) can name a
  service, so this hardens rather than closes a hole.
  *Compat:* a service name with a `..` path element is refused.
- **A descriptor `slinit-nspawn` inherited reached the container.**
  An fd the launcher was started with, without close-on-exec, passed
  through to the container's init, so a host file or directory stayed
  reachable from inside past `pivot_root`. Every fd above 2 is now
  marked close-on-exec before the init is executed.
- **`slinit-nspawn` followed the image's symlinks on the host.**
  Before `pivot_root` it created *ROOTFS*`/mnt/old-root` as root, so an
  image whose `/mnt` was an absolute symlink had directories created
  wherever on the host the link pointed (and then failed to start).
  The old root is now pivoted onto the new one and unmounted, with no
  directory created inside the image.
- **`slinit-journalctl --image` mounted an untrusted image with
  setuid binaries and device nodes usable.** The image was mounted
  `-o ro` only; it is now mounted `ro,nosuid,nodev,noexec`. With
  `--image-policy=strict`, refusing a LUKS/LVM/verity device also
  left the loop device attached and the temporary mount point behind;
  both are now cleaned up.
  *Compat:* the image is mounted `nosuid,nodev,noexec`.
- **`slinit-start-stop-daemon --stop --pidfile` signalled whatever
  pid the file named, PID 1 included.** With only a pidfile to match
  on, the pid it held was signalled unchecked: a pidfile naming PID 1
  sent init SIGTERM — a reboot under slinit — and a pidfile in a
  directory the daemon's user owns let that user pick any process for
  root to signal. PID 1, the tool itself and its parent now never
  match, and, as Debian's start-stop-daemon has done since dpkg
  1.19.3, a world-writable pidfile is refused, as is — when it is the
  only criterion — one owned by a user other than root or the caller,
  or writable by another group. `slinit-supervise-daemon` likewise no
  longer signals a pidfile naming PID 1 or itself.
  *Compat:* `--stop --pidfile` alone refuses a pid file not owned by
  root (or the caller), or writable by others; add `--exec`, `--name` or
  `--user`.
- **`KillSession(leader)` could signal a process outside the session.**
  The session record keeps the leader as a bare pid; between the
  leader's exit and the reaper dropping the session the pid can be
  reused, and the session's owner could then have slinit-logind signal
  whatever process got it. The leader is now pinned with a pidfd, must
  still be in the session's cgroup scope, and is signalled through the
  pidfd.
- **`slinit-logind` looked up `GetSession` and `ActivateSessionOnSeat`
  ids as paths unchecked.** The id went straight into
  `sessions/<id>.json`, so `../x` reached any `*.json` under the state
  directory: any bus client could probe for files and, through
  `ActivateSessionOnSeat`'s seat check, have one parsed as a session.
  Both, and the alias objects' lookup, now refuse an id that is not a
  plain session name, as the other session calls already did.
- **`slinit-localed` let a `LANGUAGE` value write other variables
  into `/etc/locale.conf`.** `LANGUAGE` was the one variable
  `SetLocale` did not validate, so `LANGUAGE=en\nLANG=/tmp/evil` was
  written across two lines and read back as `LANG=/tmp/evil`. Each item
  of its colon-separated list must now be a locale name, as systemd
  validates every variable. As a safety net the env-file writer behind
  `locale.conf`, `vconsole.conf` and `machine-info` refuses a value
  holding a control character other than a tab, and writes nothing.
  *Compat:* a `LANGUAGE` item must be a valid locale name.
- **`slinit-logind` handed any device to a session's owner.**
  `TakeDevice` resolved its major:minor in `/sys/dev/char` and
  `/sys/dev/block` and opened whatever it found read/write, so the
  owner of any session — remote or seatless included — could call
  `TakeControl` and then take `/dev/mem` (1:1) or `/dev/sda` (8:0): a
  local root. It now hands out what systemd-logind does
  (`session_device_verify`): character devices of subsystem `drm` named
  `card*`, `input` named `event*` and `hidraw`, the rest refused with
  `NoSuchDevice`, and nothing to a session without a seat. A Wayland
  compositor takes the card and event nodes, so Plasma and GNOME are
  unaffected.
  *Compat:* `TakeDevice` hands out only drm card, input event and hidraw
  nodes, and only to a session with a seat.
- **One local user could flood the journal through `events.sock`.**
  The socket is world-writable and had no rate limit: a single uid
  wrote 222 MiB/s of journal, and vacuum then deleted everyone's history
  to make room. Senders that are neither root nor the daemon's own user
  now get the per-UID limit `/dev/log` already applies (200 messages per
  10 s; the new test stored all 1000 of 1000 before), with a note in the
  journal of how many were suppressed. Root, which PID 1 relays as, is
  not limited.
  *Compat:* non-root senders on `events.sock` are rate-limited as on
  `/dev/log`.
- **A logged message could forge journal lines and drive the terminal.**
  `slinit-journalctl`'s short formats and `-o cat` printed `MESSAGE`
  raw, so a newline in it started what read as another entry with any
  host, unit and PID, and an escape sequence (`\x1b[2J`) reached the
  terminal. As in systemd, continuation lines are now indented to the
  message column, and control characters other than tab and newline,
  DEL, C1 controls and invalid UTF-8 are shown as `\xNN` unless
  `-a`/`--all` is given. JSON and export output are unchanged.
  *Compat:* short and cat output escape control characters unless `--all`.
- **A crafted binary journal could hang or exhaust memory in its
  reader.** An ENTRY_ARRAY whose `next` pointed back at itself was
  walked forever, growing the offset list until memory ran out; every
  item of an ENTRY could name the same large DATA object, which was read
  and copied once per item (62 items of a 256 KiB payload: 33 MB
  allocated for a 275 KiB file; a 2 MiB file could demand 128 GiB); and
  `Verify` checked an object's size as `off+size`, which wraps, so a
  size of 2^64−1 aligned to zero and the walk never advanced. The array
  chain must now move forward, a repeated item is read once, an entry's
  payloads may not exceed the file, and `Verify` bounds sizes without
  overflow. The fuzz corpus gains the self-referential seed.
- **Any local user could forge trusted fields in the binary journal.**
  `events.sock` is mode 0666, and `slinit-journald` stamped only
  `_pid`/`_uid`/`_gid`/`_comm`/`_exe`/`_cmdline` from the kernel: a
  sender's `_boot_id`, `_machine_id`, `_hostname`, `ts`/`mts`, `unit`
  and client fields such as `_PID=1` or `_TRANSPORT=driver` went to disk
  as sent, and the binary reader let the client `_PID` replace the
  kernel-attested one. A forged `mts` also reached the persisted-event
  marker and could suppress PID 1's shutdown tail. A sender that is
  neither root nor the daemon's user now has those fields replaced by
  the receiver's own (its `unit` cleared, so `-u` cannot be spoofed),
  every event is validated (including the 64-field cap) before it is
  stored, and the binary writer drops client fields starting with `_`,
  as systemd-journald does.
  *Compat:* an unprivileged sender's `_`-prefixed fields, timestamps,
  boot/machine id, hostname and unit are replaced by the receiver's.
- **A peer on the `--metrics-listen` port could make PID 1 buffer
  without limit.** The request line and headers were read with
  `bufio.Reader.ReadString`, which keeps appending until a newline, so a
  client that sent none was buffered in full: 256 MiB in 80 ms on
  loopback in the new test, bounded only by the 10 s deadline. Each line
  is now cut at 8 KiB (`431`), headers at 100, and at most 16 scrapes
  are served at once — the rest are closed on accept, because every
  open connection held one of PID 1's file descriptors.
  *Compat:* at most 16 scrapes are served at once.
- **A shutdown broadcast could overwrite any file as root.** `wall`
  takes each terminal from utmp's `ut_line`, which group utmp can write,
  and its escape check kept a leading `..`: a line `../etc/passwd` made
  PID 1 write the banner over the start of `/etc/passwd`. Inside `/dev`
  a line could also name a disk. A line with a `..` element is now
  refused, the open does not follow a symlink, and only a terminal
  (TCGETS succeeds) is written to.
- **`slinit-tmpfiles` dropped the sticky, setgid and setuid bits.**
  The mode column went to Go as `os.FileMode(mode)`, where `01000`,
  `02000` and `04000` are not the special bits, so `d /var/tmp 1777`
  made a world-writable directory without the sticky bit — and on an
  existing `/var/tmp` stripped it again at every boot. `z`/`Z` lost them
  the same way, and set the owner after the mode, which clears
  setuid/setgid on a file. The raw mode now reaches `chmod(2)`, after
  the `chown(2)`.
- **`slinit-checkpath -m 1777` made a directory without the sticky
  bit.** The mode was masked to `0777` and passed to `os.Chmod`, which
  knows the special bits only as `os.ModeSticky` and friends, so
  `01000`/`02000`/`04000` never reached the inode — and an existing
  `1777` directory sitting at `0777` was judged already correct. The
  raw mode now goes to `chmod(2)` and is compared in full, and the owner
  is changed first, since `chown(2)` clears setuid/setgid on a file.
  *Compat:* `-m` is now compared on all 07777 bits, so it also clears a
  setgid bit a directory inherited, as OpenRC's checkpath does.
- **A `d` or `D` entry on a symlink re-moded its target.** `MkdirAll`
  accepts a symlink to a directory, and the chmod and chown that follow
  went through it — so a link planted at a `d` path under `/tmp` (say
  `/tmp/.X11-unix -> /etc`) had `slinit-tmpfiles` make `/etc` world
  writable at boot, and for `D` the link could be planted between the
  wipe and the mkdir. The directory is now opened with `O_NOFOLLOW` and
  changed through the descriptor; a symlink is refused.
  *Compat:* a `d`/`D` line whose path is a symlink fails instead of
  following it.
- **`F /run/secret 0600` left an existing file world-readable.** For
  `f` and `F` the mode was only the `open(2)` create mode: the umask
  cut it on a new file (`0666` came out `0644`), and `F` on an existing
  file kept its old mode with the new content in it. The mode is now
  set on the open descriptor, and the owner too — it was set by path
  after the close, when the path could name something else.
- **A service user could make PID 1 chmod/chown any file through a
  service or socket directory.** For a nested `state-directory` such as
  `myapp/data`, the service user owns `myapp`, and the leaf was checked
  with `Lstat` and then chmod/chowned by path: swapping it for a symlink
  in between (`renameat2` `RENAME_EXCHANGE` in a loop) re-moded the
  target, 0600 to 0777, within a few hundred starts in the new test.
  `socket-permissions`/`socket-uid`/`socket-gid` had the same window
  between bind and chmod, in a directory that is often the service's own
  runtime directory. Directories are now created and opened one
  component at a time without following a symlink the service user
  could have placed, and both mode and owner go through the descriptor;
  the socket is pinned with `O_PATH|O_NOFOLLOW` and must still be a
  socket.
  *Compat:* a symlink in a service directory path is followed only where
  root (or slinit's user) alone can write.
- **A pid file could make a service stop signal PID 1 or slinit's own
  process group.** Any pid that `kill(pid, 0)` accepted was adopted. A
  file naming `1` made the stop send SIGTERM to PID 1 — a reboot request
  when slinit is init — and naming a kernel thread such as `kthreadd`
  made it signal group 0, which `kill(2)` reads as the caller's own
  group: the new test's child received the signal it sent. A pid file
  naming PID 1 or slinit itself is now refused, as systemd does, and the
  daemon group is signalled only when its id is above 1; otherwise just
  the pid is.
  *Compat:* a pid file naming PID 1 or slinit itself is refused.
- **`stop-command` ignored `run-as` for process and bgprocess
  services.** It ran as root, as did `finish-command`, `pre-stop-hook`,
  `control-command-*` and `ready-check-command`, while a scripted
  service's stop script already ran as the user and systemd runs
  `ExecStop=`, `ExecStopPost=`, `ExecReload=` and `ExecCondition=` as
  `User=`. The new tests reported uid 0 for every one of them; they now
  run with the service's run-as user, group and supplementary groups.
  `healthcheck-command`, `unhealthy-command`, `cron-command`,
  `pre-start-command` and `post-start-command` are unchanged.
  *Compat:* `stop-command`, `finish-command`, `pre-stop-hook`,
  `control-command-*` and `ready-check-command` of a `run-as` service
  now run as that user; one that needed root must be moved into a
  separate root service.
- **A hardened run-as service kept root's supplementary groups.** With
  any directive that routes the start through `slinit-runner`
  (`no-new-privs`, seccomp, capabilities, sandboxing…), the runner
  skipped `setgroups` when no `supplementary-groups` was configured, so
  the service ran as `groups=65534(nobody),0(root)`, where the same
  service without hardening got `groups=65534(nobody)`. The runner now
  always sets the supplementary groups, to an empty list when none are
  configured.
- **Credentials stayed readable after a service stopped.** A
  `stop-command` is set up with the same credentials as the main
  command, so a second tmpfs was mounted over
  `/run/credentials/<service>` while the first was still there.
  Cleanup unmounted only the top one, removing the files then failed
  with "read-only file system", and the secret under it could still be
  read. A stop-command now uses the credentials directory the running
  main command has instead of mounting its own, setup clears any mount
  still at the path (one left from before a re-exec) before mounting,
  and cleanup unmounts until none is left.
- **`chroot` was silently ignored outside `type = process`.** It, and
  `lock-file`, were applied only to process services, so a scripted or
  bgprocess service configured into a jail ran outside it. `chroot` now
  refuses to load on any other type rather than run unjailed — a
  service that loaded on 4.0.2 with it no longer does (this includes a
  systemd unit loaded directly with `RootDirectory=` on `Type=forking`
  or `oneshot`). `lock-file`, `new-session` and
  `close-stdin`/`close-stdout`/`close-stderr`, equally ignored there but
  confining nothing, say so on stderr and still load.
  `slinit-openrc-convert` no longer writes a `chroot` it cannot apply:
  it warns that the bgprocess daemon will run outside the jail (a
  wrapped script leaves the chroot to openrc-run).
  harmless, now say so on stderr and still load.
  *Compat:* `chroot` on a type other than `process` now fails the load.
- **`slinit-logind` could send the wrong file in a `TakeDevice` or
  `Inhibit` reply.** godbus sends a reply's descriptors by number after
  the method has returned. `TakeDevice` returned the number of the
  daemon's own copy of the device, which a concurrent `ReleaseDevice`,
  or the controller leaving the bus, could close first; the kernel could
  then reuse the number for another file and the compositor would be
  handed that. `Inhibit` read the number of a file a timer closes,
  which `go test -race` reported. Each reply now carries a duplicate of
  its own, closed once the reply has had time to go out.
- **Read-only sandbox mounts left every mount below them writable.**
  `protect-system`, `protect-home = read-only`, `read-only-paths`,
  `bind-read-only-paths` and `protect-kernel-tunables` bound the path
  recursively but remounted read-only only the one mount at the path, so
  the submounts the bind brought along stayed writable:
  `/run/user/<uid>` under `protect-home = read-only`,
  `/proc/sys/fs/binfmt_misc` under `protect-kernel-tunables` (where a
  service could register an interpreter for every binary), and any
  separate filesystem below `/` under `protect-system = strict`. Every
  mount below the path is now remounted read-only too. Under `strict`
  the mounts at or below `/dev`, `/proc`, `/sys`, `/run`, `/tmp` and
  `/var/tmp` are left as they were, as documented, and so are the
  `temporary-filesystem` and `protect-home = tmpfs` mounts; a
  `read-write-paths` or `bind-paths` entry makes writable again the
  mounts below it that the sandbox made read-only, and only those. A
  `read-write-paths` entry below a `read-only-paths` one stays a
  writable hole in it, as in systemd, where the deeper path wins.
  *Compat:* under `protect-system`, `protect-home=read-only` and
  `read-only-paths`, separate filesystems below the path (a separate
  `/home`, `/var/...`, `/boot/efi`) are now read-only too; list them in
  `read-write-paths` if the service writes there.
- **A read-only sandbox mount lost its `noexec`, `nosuid` and `nodev`,
  and failed to start in a user namespace.** The read-only remount
  passed only `MS_RDONLY`, and a bind remount replaces a mount's flags:
  a `noexec` tmpfs listed in `read-only-paths` (or under
  `protect-system`, `protect-home = read-only`,
  `bind-read-only-paths`, `protect-kernel-tunables`) became executable
  in the service. Where those flags are locked — slinit in an
  unprivileged container, below the user namespace that made the mount —
  the kernel refused the remount with EPERM and the service did not
  start. Each remount now repeats the mount's own flags.
- **`capability-bounding-set` could leave a newer kernel's capabilities
  in.** `slinit-runner` dropped capabilities 0 to 40 whatever the
  kernel knew, so one added after Linux 5.9's `CAP_CHECKPOINT_RESTORE`
  stayed in the bounding set of a service whose list leaves it out. It
  now goes up to the kernel's `/proc/sys/kernel/cap_last_cap`, falling
  back to 40 where that cannot be read.
- **A systemd unit loaded directly ran without most of its sandbox.**
  `ReadOnlyPaths=`, `ReadWritePaths=`, `InaccessiblePaths=`,
  `BindReadOnlyPaths=`, `TemporaryFileSystem=`, `ProtectProc=`,
  `ProcSubset=`, `PrivateNetwork=`, `CapabilityBoundingSet=` and
  `AmbientCapabilities=` were dropped with a note, although slinit has
  each, so the service started with the host's network, every path
  writable and visible, and its full bounding set. They are now
  translated (by `slinit-systemd-convert` too): a `-` path that does not
  exist is left out, as systemd ignores it; `CapabilityBoundingSet=~…`
  keeps every other capability, and repeated assignments add up as in
  systemd; `TemporaryFileSystem=` gets systemd's `mode=0755`;
  `PrivateNetwork=yes` becomes `namespace-net = yes`, whose loopback
  interface, unlike systemd's, stays down. What slinit cannot express
  stays out with a warning: a `+` path, a `%` specifier, a `norbind`
  bind, `noexec` on a temporary file system, and an empty
  `CapabilityBoundingSet=`.
  *Compat:* a unit loaded directly now gets its `ReadOnlyPaths=`,
  `InaccessiblePaths=`, `PrivateNetwork=` (loopback down), capability
  sets and the rest.
- **`protect-kernel-tunables`, `-modules`, `-logs` and `protect-clock`
  did less than the systemd settings they claim to match.** They
  filtered system calls and made `/proc/sys` read-only and `/dev/kmsg`
  empty, while systemd also makes `/sys` and the other kernel knobs in
  `/proc` (`/proc/sysrq-trigger`, `/proc/irq`, `/proc/bus`, `/proc/fs`
  and the rest of its table) read-only, hides `/proc/kallsyms`,
  `/proc/kcore`, `/proc/kmsg` and `/usr/lib/modules`, and takes
  `CAP_SYS_MODULE`, `CAP_SYSLOG`, `CAP_SYS_TIME` and `CAP_WAKE_ALARM`
  out of the bounding set: a service could still write
  `/proc/sysrq-trigger` or `/sys`, or read the kernel's symbol table.
  slinit now applies the same tables (skipping paths that do not
  exist; `/sys/fs/cgroup` and `/sys/fs/selinux` keep their flags), and
  `protect-kernel-modules` now gives the service a private mount
  namespace too. Only `protect-clock`'s read-only RTC devices, which
  systemd sets through the device cgroup controller, are not done; the
  man page says so.
  *Compat:* `protect-kernel-tunables` makes `/sys`, `/proc/irq`,
  `/proc/bus` and more read-only; `protect-kernel-modules` implies a
  private mount namespace; the four knobs drop their capabilities from
  the bounding set.
- **An offline `slinitctl disable` could delete a file outside the
  service directory.** The offline enable and disable joined the name
  to the waits-for.d path without checking it, so `slinitctl -o -d sd
  disable ../../victim` removed `victim` beside `sd`, and enable could
  plant a symlink anywhere. Offline enable and disable now refuse a
  service or `--from` name that is not a valid service name or has a
  `..` path element, instance argument included, as the daemon's
  loader already does online.
- **PID 1 stacked a new `/proc` on every boot, dropping `hidepid`.**
  slinit mounted proc on `/proc` without looking whether it was there
  already, so each boot from an initramfs that mounts it, and each soft
  reboot, added another procfs on top (3, 4, 5, 6 measured), and the one
  every process saw had none of the options set on the first —
  `hidepid=invisible` included, so other users' processes became
  visible again. `/proc` and `/sys` are now mounted only when no
  filesystem of that type is mounted there.

### Changed

- **`""` in a `command` (and the other command settings) is now an empty
  argument**, as in dinit, instead of nothing. *Compat:* a service file
  that wrote `""` expecting it to vanish now passes an empty argument.
- **An interrupted or timed-out start could hang for good, and failures
  were reported two or three times.** A stop arriving while a process or
  bgprocess service was STARTING sent SIGINT and left the service
  STARTING with no stop-timeout, so a process that ignored SIGINT kept it
  there forever; the start-timeout did the same, and a process that
  closed its readiness fd without signalling, but kept running, left the
  service STARTING with the process alive. dinit moves to STOPPING and
  arms the stop-timeout, which escalates to SIGKILL, and brings down a
  process whose readiness pipe closed; slinit now does the same. Because
  a failed start now ends in STOPPING, the process's exit no longer
  counts as another failed start: a timed-out start is reported once,
  not three times, and a start cancelled by `slinitctl stop` is a normal
  stop, not a failure. A smooth recovery whose new process never becomes
  ready now fails the recovery, as in dinit, instead of failing a start
  on a STARTED service.
  *Compat:* a start cancelled by a stop is no longer reported as a
  failure (`is-failed`), and a process that closes its readiness fd
  without signalling is stopped.
- **Stopping a scripted service during its start was reported as a
  failed start, and could reboot the machine.** For a
  `start-interruptible` scripted service, a stop arriving while the start
  command ran sent SIGINT and left the service STARTING: the command's
  death was then taken for a failed start — `is-failed`, a FAILEDSTART
  event, and the `failure-action` (measured: `reboot` on a plain
  `slinitctl stop`) — the stop command never ran, and a start command
  that ignored SIGINT kept the service STARTING for good. As in dinit,
  the service now moves to STOPPING with the stop-timeout armed, which
  kills a command that ignores the signal; when the command exits with a
  failure status the service stops, and when it completes or dies of the
  signal the stop command runs to clean up.
  *Compat:* a cancelled scripted start is a normal stop, not a failure,
  and the stop command now runs after a start command killed by the
  cancellation.
- **A scripted start-timeout killed the start command outright and
  skipped the stop command.** The start-timeout of a scripted service
  sent SIGKILL at once and failed the start without running the stop
  command, so whatever the start command had set up was left behind.
  dinit interrupts the start as a stop would: SIGINT, STOPPING with the
  stop-timeout armed, SIGKILL only when that expires, and the stop
  command once the start command has died of the signal or completed.
  slinit now does the same; the start is still reported failed once,
  with reason `timed-out`.
  *Compat:* a timed-out scripted start command gets SIGINT and up to
  `stop-timeout` to exit before SIGKILL (one more `start-timeout` when
  `stop-timeout` is 0), and the stop command runs after it unless it
  exits with a failure status.
- **`slinit-check` did not look where slinit looks.** Its default
  system directories were `/etc`, `/usr/lib` and `/lib` `slinit.d`; the
  daemon's are `/etc`, `/run`, `/usr/local/lib` and `/lib`. A service in
  `/run/slinit.d` or `/usr/local/lib/slinit.d` was reported "not found",
  and one in `/usr/lib/slinit.d`, which slinit never loads, was checked.
  The user list also lacked `~/.config/slinit.d` beside a set
  `XDG_CONFIG_HOME`, and `$XDG_RUNTIME_DIR/slinit.d`. Both lists now
  match the daemon's.
- **`infinity` or an enormous number of seconds wrapped to a negative
  duration.** Durations are parsed as a decimal number of seconds, and
  `inf`, `infinity`, `1e300` or anything past about 292 years converted
  to the most negative duration, which passed the non-negative check
  and was then read as the opposite of what was written — a huge
  `restart-limit-interval` let every restart through. Such values now
  saturate at about 146 years, i.e. "as long as there is", and still
  load as before; `nan` is refused.
  *Compat:* `restart-delay = infinity` now means never restart (it meant
  restart at once), and `restart-limit-interval = infinity` limits
  restarts over the whole run (it meant no limit).
- **`start-on-path-changed` on a file died the first time the file was
  replaced.** The watch sat on the file's inode, so a file replaced by
  renaming a new one over it — the way editors and package managers
  write files — produced only the old inode's removal: the service did
  not start, the watch was gone, and the trigger never fired again.
  The file's directory is now also watched for the file's name being
  created, renamed or removed (not for writes, so writes to other files
  there do not wake slinit), and the replacement is watched once the
  trigger re-arms; the same holds for `start-on-path-modified`.
  *Compat:* removing the file also fires the trigger.
- **`slinit-start-stop-daemon --stop` without `--retry` could wait
  forever.** The default schedule was the signal with no timeout,
  which the wait loop read as "until the process exits", so
  `--stop --signal HUP` to make a daemon reload never returned. As in
  OpenRC, the default is now the signal and up to 5 s for the process
  to exit (exit status 4 if it does not), and with `--oknodo` the
  signal is sent and the tool returns at once.
  *Compat:* without `--retry`, `--stop` waits 5 s and fails if the
  process is still there; use `--oknodo --signal HUP` to send a reload
  signal.
- **`unload` detached a service another client still held.** Unload
  checked only dependents, not whether another control connection had
  the service open; dinit's `has_lone_ref` requires the unloading
  connection to be the only one. The other client's handle then drove
  an object outside the set — a start through it ran a service that
  was in no list, could not be found and was not stopped at shutdown.
  Unload is now refused (NAK) while another client holds the service.
  *Compat:* `unload` is refused while another client (slinit-monitor, a
  waiting slinit-mount) holds the service.
- **`Z /path - - -` made a whole tree `0644` and root-owned.** For
  `z`/`Z`, tmpfiles.d(5) reads a `-` or missing mode, user or group as
  "leave it alone", but `slinit-tmpfiles` filled in the creation
  defaults, so every directory below lost its search bit, every script
  its execute bit, and the tree was handed to root. Those columns are
  now left unchanged, and no `chown(-1, -1)` is issued (it alone clears
  setuid on a file). A `d`/`D` with no mode also made a `0644`
  directory; it now gets `0755`, as in tmpfiles.d(5).
  *Compat:* a `d`/`D` line with `-` as its mode now creates the
  directory 0755 (it was 0644).
- **A binfmt.d line named `status` unregistered every format.**
  `slinit-binfmt` unregisters an existing format of the same name by
  writing `-1` to `binfmt_misc/<name>`, and `binfmt_misc/status` reads
  `-1` as "remove all" — so `:status:M::...` in any binfmt.d file wiped
  qemu-user, Wine and every other handler at boot. The names `status`,
  `register`, `.` and `..` are now a parse error.
  *Compat:* the names `status`, `register`, `.` and `..` are refused.
- **`slinit-sysctl` could not set a key for a VLAN interface.** Every
  `.` in a key became `/`, so `net.ipv4.conf.eth0/100.rp_filter` and
  `net/ipv4/conf/eth0.100/rp_filter` both went to
  `net/ipv4/conf/eth0/100/rp_filter`, which does not exist. Keys now
  follow sysctl.d(5): if the first separator is `.`, dots and slashes
  swap; if it is `/`, the key is used as is. `.` and `..` elements are
  refused explicitly, since a slashed key now keeps its dots.
  *Compat:* a key whose first separator is `/` is used as written.
- **`slinit-logind`'s `TerminateSession`, `TerminateUser` and
  `TerminateSeat` killed nothing.** They, and the user and seat
  objects' `Terminate`, only dropped the session's records: every
  process of the session kept running, no longer tracked by anything,
  so `loginctl terminate-user` left the user's desktop up. As systemd
  stops the session's scope, each process in the scope now gets
  SIGTERM, SIGCONT and SIGHUP, and whatever is left 5 s later is
  SIGKILLed through the scope's `cgroup.kill`. Only the session's own
  cgroup is signalled, and the call does not wait out the 5 s.
  *Compat:* terminating a session SIGTERMs, then SIGKILLs, the processes
  of its scope.
- **`slinit-logind`'s User objects never changed after the first
  login.** `Sessions` and `Display` were computed when the user's first
  session registered the object and never again, so a second login was
  missing from them and a session that had logged out stayed listed;
  `State` was always `active`, and `GID` reported the uid. All three
  now follow the user's sessions as they come and go and as the
  foreground VT moves (`online` when none of them is in front), and
  `GID` is the primary group from the user's passwd entry.
  *Compat:* `User.State` is `online` when none of the user's sessions is
  in the foreground.
- **`rc-service <service> status` exited 0 for a stopped service.** It
  handed over to `slinitctl status`, which succeeds whatever the state,
  so a script testing `rc-service foo status` to see whether foo runs
  always saw it running. It now exits as OpenRC's status does: 0
  started, 3 stopped, 4 stopping, 8 starting and 32 for a service that
  stopped on a failure (OpenRC's "crashed").
  *Compat:* `rc-service status` exits 3 for a stopped service, as OpenRC
  does.
- **`rc-service <service> reload` did not signal the daemon.** It was
  passed through to `slinitctl reload`, which re-reads the slinit
  service description and leaves the running process alone, and
  reported success — while OpenRC's reload runs the script's
  `reload()`, which tells the daemon to re-read its own configuration.
  It now runs `slinitctl reload-signal`, sending the signal named by
  the service's `reload-signal`, and fails, as OpenRC does for a script
  without `reload()`, when there is none. `slinitctl reload` still
  re-reads the description.
  *Compat:* `rc-service reload` sends the configured `reload-signal` and
  fails without one; `slinitctl reload` still re-reads the description.
- **`slinit-openrc-convert` had `command_background` backwards.** In
  OpenRC, `command_background=yes` means the daemon stays in the
  foreground and start-stop-daemon backgrounds it and writes the
  pidfile; the converter made it a `bgprocess` waiting on that pidfile,
  which nothing wrote, so the service sat in STARTING until its start
  timed out. It is now `type = process` (as are daemons kept in the
  foreground by `command_args_foreground` or `supervise-daemon`), and a
  script with a `pidfile` but no `command_background` — a daemon that
  forks itself — becomes the `bgprocess`. A script with neither is
  converted to `process` with a warning.
  *Compat:* converting the same script again gives a different service
  type.
- **The systemd, runit and OpenRC converters said nothing about what
  they lost unless asked.** Their warnings — a directive dropped, a
  command that will not behave as it did — were printed only with
  `--verbose`, so a plain conversion of a lossy file printed nothing.
  Warnings are now always printed on stderr, as
  `slinit-immortal-convert` already did; notes, about mappings that did
  happen, still need `--verbose`. The immortal converter's man page,
  which still said both needed it, is corrected too.
  *Compat:* WARN lines print by default; NOTE lines still need
  `--verbose`.
- **As PID 1, slinit mounted a fresh tmpfs over a `/run` that was
  already mounted.** `--run-mode=mount`, the default, is documented as
  leaving an existing `/run` mountpoint alone, but mounted over it
  anyway, hiding what the initramfs left there (the udev database,
  cryptsetup state). It now keeps a `/run` that is already a mounted
  tmpfs or ramfs (a mount root by statx, not merely a different device
  number, which every btrfs subvolume has); `--run-mode=remount` still
  gives an empty one.
  *Compat:* booted from an initramfs that mounts `/run`, the system
  keeps the initramfs's `/run` and its contents and mount options; use
  `--run-mode=remount` for the old fresh tmpfs.
- **`slinit-journalctl --directory` and `--image` queried each file on
  its own, and `--file` ignored boots and cursors.** `-n 3` printed
  three entries per file, `-r` reversed each file in turn, `-b -1` and
  `-b 0` printed every boot, `--list-boots` printed entries instead of
  boots, a malformed cursor was silently ignored and `--show-cursor`
  printed nothing. The files are now read as one journal, ordered as
  `--list-boots` orders boots (the order they were written, then
  monotonic time within a boot), and `-b`, the filters, the cursor
  options, `-n` and `-r` apply once across them; `-b` counts over the
  boots the files hold, and a cursor is checked and applied. The files
  are streamed: only matching entries are held, and with `-n` only the
  last N of each boot.
  *Compat:* with these sources `-b` and `-b 0` select the newest boot
  in the files instead of printing every boot, and entries from
  several files come in journal order rather than file by file.
- **`slinit-journalctl --cursor-file` printed the last entry again on
  every run.** The file holds the cursor of the last entry already
  shown, but the next run started *at* it rather than after it
  (measured: a second run with nothing new printed one entry). It now
  starts after it, as journalctl(1) does, and keeps the entries that
  share its time (a binary journal keeps microseconds): the first entry
  at that time, the one already shown, is skipped, not the time.
  *Compat:* a run no longer prints the entry the file names, so each
  poll prints one entry fewer; when the previous run ended on several
  entries of one time, those after the first are printed again.
- **`slinit-journalctl -f` ignored `-n` with a filter, and ignored the
  cursor options.** With `-t`, `-T`, `-g`, `--invocation` or
  `--namespace`, the buffered entries printed before following were
  not limited by `-n` (measured: `-f -n 3 -t sshd` printed 10), and
  `-c`/`--after-cursor`/`--cursor-file` were not applied (measured:
  `-f --after-cursor` with the newest entry's cursor printed all 20
  buffered entries instead of none). Both now apply as they do without
  `-f`.
  *Compat:* `-f -n N` with one of those filters prints at most N
  buffered entries, and a cursor option now positions the buffered
  part. The cursor reaches the daemon as a start time, which it also
  applies to new events, as with `--since`: one stamped before it (the
  clock stepped back) is not shown. `-f` reads `--cursor-file` but does
  not update it.
- **`slinit-journalctl -o export` split an entry at a newline in a
  value.** Every field was written as `KEY=value`, so a multi-line
  `MESSAGE` ended the entry at its blank line and its later lines were
  read as fields of their own (measured: two entries parsed as four,
  with a `CUSTOM_KEY` taken from the message text). A value holding a
  control character or invalid UTF-8 is now written in the export
  format's binary form, as systemd does: the key, a newline, a
  little-endian 64-bit length, the value, a newline.
  *Compat:* `-o export` output for such a value changes from the raw
  text to the binary form, which readers of the export format such
  as systemd-journal-remote expect; a script that read export output
  as plain lines sees the length-prefixed form for those fields.

### Fixed

- **Hooks froze every other service while they ran**:
  `pre-start-command`, the env-generator, `pre-stop-hook`, the stop
  `control-command-*` and `finish-command` ran while slinit held its
  scheduling lock, so for up to `hook-timeout` no other service could
  start or stop and `slinitctl` hung. They now run on their own while the
  service waits in STARTING/STOPPING, and the transition continues when
  the hook ends; the order is unchanged (pre-start before the fork,
  pre-stop before the stop signal, finish before a restart). A stop
  during a pre-start kills the hook. A reload is refused while an
  on-demand pre-start or a recovery env-generator runs.
  `exec-condition` is evaluated off the lock too. A start arriving while
  a stop waits keeps the process the stop left running, even when that
  process exits before the start gets a start slot or the console; no
  new run begins while a hook of the previous one still runs, and no
  hook starts after the shutdown's final kill.
- **A hook cancelled as it finished stalled 5s**: when its context ended
  just as it exited, slinit took the status for lost and waited 5s for
  it, then logged `ad-hoc command status lost`; the same for a main
  process whose wait reported a context or `WaitDelay` error.
- **`slinitctl edit` failed for every service**: it asked the daemon for
  the loader's search path and expected a reply the daemon never sends.
  It now asks for the service's own load directory and opens the file
  the loader read (full name, template base name, or `NAME.service`).
- **`slinitctl activate-profile` did not leave services running**: the
  services it reported as started were stopped again by the state
  machine. Profile swaps now start and stop services as
  `slinitctl start`/`stop` do.
- **The control socket could drop a client mid-request** when a packet
  straddled the 30s idle deadline.
- **`condition-path-is-mount-point`** reported `/proc/`, `/proc/.` and
  `/proc//` as not mount points, and judged a symlink by the directory
  it sits in rather than by its target.
- **A bgprocess daemon that ignores SIGTERM and never called `setsid()`
  stayed STOPPING forever**: the stop-timeout SIGKILL was sent to a
  process group the daemon does not lead. It now reaches the daemon's
  group, as the stop signal does.
- **`slinitctl --pin stop` on a service already stopped did not pin it**:
  the reply said "already stopped" and the pin was dropped, so the next
  start, a dependent's or `start-all`'s, brought it up. It is pinned now,
  as in dinit and as `--pin start` already did for a running service.
- **`nice=` with `sched-policy = batch` or `idle`** was undone (as root)
  or made the policy fail with EPERM (unprivileged); likewise
  `slinit-start-stop-daemon --nicelevel` with `--scheduler batch|idle`.
- **Opening a path inside a container or image could fail under load**:
  `openat2` reports `EAGAIN` when a rename or mount anywhere raced its
  check; slinit now retries, then resolves the path component by
  component.
- **Hooks could freeze PID 1 or outlive their service**:
  - a hung `env-generator` blocked every start, stop and `slinitctl`
    command (it ran with no timeout under the global lock); it is now
    bounded by `hook-timeout`, its output capped at 64 KiB, and it runs
    once per start instead of for every hook and ready-check poll (a
    service without an env-generator still sees `slinitctl setenv` in
    its hooks at once);
  - a timed-out hook was killed but its children were not; the whole
    process group is killed now;
  - `ready-check-command` had no timeout and kept running after a failed
    start or a stop; it now ends with the start, and each attempt is
    bounded by 30 s (not `hook-timeout`), so a hung attempt is retried
    and a slow one such as `pg_isready -t 10` still passes;
  - `post-start-command` was never cancelled: it outlived the stop and
    overlapped itself across restarts.
  - hooks that set the service's variables lost slinit's own
    environment (PATH, HOME, container variables); every hook now gets
    it, filtered by `pass-environment`/`unset-environment` like the main
    process.
- **systemd units translated Exec lines and timeouts wrongly**:
  - `TimeoutStartSec=`/`TimeoutSec=` were ignored, so every unit got a
    60 s start timeout and a long `Type=oneshot` was interrupted;
    a oneshot now has none by default, as in systemd;
  - Exec words were split by slinit's rules: `""` vanished, C escapes
    were lost and `;` between commands became an argument; they are now
    split as systemd's `extract_first_word` does and written back so the
    argv is exact;
  - the `-` (ignore failure), `:` (no expansion) and `|` (shell) prefixes
    were dropped with a hidden note; `-` and `:` are honoured where slinit
    can express them, `|` runs through `/bin/sh -c`, and the rest warn;
  - a unit with `User=` and `ExecStartPre=`/`ExecStartPost=` now warns
    that slinit runs those hooks as root;
  - `$` is expanded only where systemd expands it (a whole-word `$NAME`,
    `${NAME}`); `sh -c 'echo $HOME $1'` keeps its `$` for the shell
    instead of losing them at load time;
  - an `@argv0` with a newline could inject settings into the generated
    file; such an argv0 is dropped with a WARN;
  - an unparseable `TimeoutStartSec=`/`TimeoutSec=`/`TimeoutStopSec=` is
    ignored with a WARN, as in systemd, instead of failing the unit.
- **`pre-start-command`/`post-start-command` on a non-process service
  were ignored silently**; loading one now warns.
- **slinit-openrc-convert produced services that lost arguments or did
  not load**:
  - a `command_args` built from shell variables or set inside `if`/`case`
    (upstream rarpd, syslogd, nscd) became a command that loads with the
    arguments gone; such scripts now go through the openrc-run wrapper,
    with a WARN;
  - a quoted value spanning lines was cut at the first line;
  - a one-line `depend() { need net; }` was dropped;
  - wrapped scripts carried `${respawn_period:-60}`-style values that the
    loader rejects (upstream agetty), and `command_user` made openrc-run
    itself run as that user;
  - every start-stop-daemon script got `restart = yes`, though OpenRC
    respawns only under `supervisor=supervise-daemon`.
- **slinit-runit-convert mistranslated `chpst`**: grouped flags
  (`-P0`, `-Pu nobody`) lost every letter after the first, so
  `chpst -Pu nobody daemon` became `command = nobody daemon` with no
  run-as; and `chpst -e DIR` (an envdir) became `env-file = DIR`, which
  fails to read, so the service started without its variables. It now
  parses flags like getopt and emits `env-dir`, resolving a relative
  directory against the service directory.
- **slinit-cgtop overstated CPU% on large trees** (about 300% for one
  busy core with 20k cgroups): it divided by `--delay`, not by the time
  between the two reads. `machinectl` also showed root's containers as
  dead to other users (EPERM was taken for "no such process").
- **OpenRC helper parity (`slinit-fstabinfo`, `slinit-mountinfo`,
  `esyslog`)**:
  - `fstabinfo` obeyed an inherited `EINFO_QUIET`, so in a quiet boot
    `$(fstabinfo --passno =2)` was empty and fsck checked nothing; like
    OpenRC it now ignores it and only `-q` silences.
  - `mountinfo -q` printed anyway.
  - `mountinfo` printed decoded mount points, so `/mnt/my share` split
    into two words in `for x in $(mountinfo ...)`; it prints them escaped
    as `/proc/mounts` does.
  - `mountinfo -e`/`-E` applied the netdev test to mounts fstab does not
    list; they now follow OpenRC's `process_mount()` (*Compat:* `-e`
    with no arguments also lists mounts fstab does not know).
  - `esyslog`/`elog` took `LEVEL.FACILITY`; `FACILITY.LEVEL` (OpenRC,
    logger) works now and the old order is still accepted.
- **An installed slinit-supports said "No" to real directives.** It
  discovered directive and opcode names from `./pkg/config/parser.go`
  relative to its working directory and fell back to the curated table
  without it, so `cd / && slinit-supports capabilities` exited 1 and
  `--list-all` printed 198 lines instead of 387. The lists are now
  generated into `pkg/features/zdiscovered.go` by `tools/featuresgen`
  (`go generate ./pkg/features`) and compiled in; a test fails when the
  committed file is stale. `exec-condition` and `assert-exec-condition`,
  matched before the parser's directive switch, were missing even from
  the repository and are found now.
- **slinit-supervise-daemon `--stop` orphaned the daemon and returned
  0**: the `--retry` given to `--stop` never reached the supervisor and
  the wait gave up early, SIGKILLed the supervisor and left the daemon
  running under PID 1 with stale pidfiles. The schedule is handed over
  (`PIDFILE.retry`), the wait covers it, a hung supervisor is killed
  together with its verified daemon, and the exit is 4 if the daemon
  survives. `--retry` also accepts `forever` and `-SIG`, a `--user`
  daemon keeps its supplementary groups, and the respawn delay resets
  after a run of `--respawn-period`.
- **slinit-journal-migrate left a partial journal behind and exited 0
  on a lost fsync.** A line longer than 513 KiB aborted the run part
  way (bufio.Scanner's ErrTooLong) with the events before it already
  written, so the re-run wrote them twice; such a line is now skipped
  and counted. The output is written to a hidden temporary file and
  renamed into place only once complete and fsynced, so a failed run
  leaves nothing. The final Close (header + fsync) error used to be
  only printed; it now fails the run. An existing `YYYY-MM-DD.journal`
  in `--to` is refused instead of appended to (it was either an
  earlier migration or live slinit-journald's file). Shutdown tails
  (`shutdown-*.jsonl`) are migrated after their day's file instead of
  after every day file.
- **A `slinit-nspawn` container that read its terminal spun at full
  CPU.** The container ran in its own process group while the
  terminal's foreground group stayed the launcher's, so the init's read
  got SIGTTIN, which a PID 1 does not act on, and restarted forever.
  When the launcher is the terminal's foreground group the container now
  takes that place, and the launcher takes the terminal back when it
  exits. *Compat:* Ctrl-C reaches the container's init straight from the
  terminal instead of being forwarded by the launcher; Ctrl-Z no longer
  stops the launcher.
- **Closing `slinit-nspawn`'s terminal left the container running.**
  SIGHUP killed the launcher, which caught only SIGTERM and SIGINT, and
  the container had no parent death signal: it ran on unreaped, its
  registry entry stayed. SIGHUP is now forwarded to the init as SIGTERM
  and the launcher waits for it as for SIGTERM, and the init gets
  SIGKILL as its parent death signal, as under systemd-nspawn, so a
  launcher killed outright takes the container with it. A launcher
  started under `nohup` keeps ignoring SIGHUP.
- **`slinit-nspawn` passed its whole environment to the container.**
  The init inherited the launcher's credentials, SSH agent socket and
  the internal `_SLINIT_NSPAWN_*` launch parameters, so an
  `slinit-nspawn` run inside the container took the child path and
  failed. The init now gets systemd-nspawn's set: `PATH`,
  `container=slinit-nspawn`, `TERM`/`COLORTERM`/`NO_COLOR` from a
  terminal (else `TERM=dumb`), `HOME=/root`, `USER` and `LOGNAME`; and
  the new `--setenv`/`-E NAME[=VALUE]` adds or overrides entries.
  *Compat:* a container that relied on a variable from the launcher's
  environment needs `--setenv NAME`.
- **slinit-start-stop-daemon `--exec` never matched through a symlinked
  directory** (merged /usr: `/usr/sbin -> bin`): `--start` launched a
  duplicate each time and `--stop` left the daemon running and returned
  0. The executable is now compared by device and inode, as Debian's
  does, with the path compare kept for a binary an upgrade replaced.
  An `--exec` that is itself a symlink (a busybox applet) is compared
  by name with its directory resolved, as OpenRC does.
- **slinit-start-stop-daemon `--chuid` dropped the user's supplementary
  groups** (Go's setgroups(0)) and a numeric `--chuid` kept the caller's
  gid. The child now gets the user's groups, as initgroups gives them.
- **slinit-start-stop-daemon `--retry` refused `forever` and the `-SIG`
  forms** OpenRC and Debian document, so such a stop sent nothing; a
  schedule ending in a signal waited forever and a timeout of 0 never
  ended. All three now behave as upstream.
- **slinit-start-stop-daemon `--name` longer than 15 bytes never
  matched** (the kernel truncates comm). It now warns and compares the
  first 15 bytes.
- **slinit-sysctl ignored all of systemd's `50-default.conf`**: one glob
  key (`net.ipv4.conf.*.rp_filter`) or `-key` exclusion line failed the
  whole file, so `fs.protected_*`, `kernel.sysrq` and the rest were never
  set. A bad line is now reported and skipped; globs are expanded and
  `-key` lines exclude keys from them; all files form one set where a
  later assignment wins. A missing key is a warning and EROFS/EACCES/EPERM
  are ignored, as in systemd, unless `--strict`. The exit status is still
  1 after a bad line.
- **slinit-sysusers applied lines in file order**, so a `u`/`m` line
  naming a group declared later (or in a later file) failed and a
  `g name GID` after `u name` got an automatic GID. Like
  systemd-sysusers it now reads every file first, adds the users and
  groups that `m` lines imply, then creates all groups, all users and
  the memberships; a conflicting duplicate loses to the first with a
  warning.
- **A SIGTERM during slinit-watchdogd's setup reset the board**: the
  handler was installed after the device was opened, which arms the
  watchdog, so a stop in that window killed the daemon with the timer
  running and no magic close. Signals are now caught before the open.
- **slinit-monitor split a substituted value into several arguments**:
  `%n`, `%s` and `%v` were replaced in the whole command line before it
  was split, so a value with spaces or quotes became extra (even
  option-like) arguments, and a `%v` inside a service name was expanded
  again. The command is now split first and each argument substituted
  once, as dinit-monitor does.
- **slinit-inetd delayed the peer's EOF until the handler exited**: the
  parent kept its copy of the connection until `wait`. It is closed as
  soon as the handler starts, like classic inetd; the connection still
  counts against the limits until the handler exits.
- **slinit-killall5 killed the script that called it inside a PID
  namespace whose session leader is outside** (a container): getsid(0)
  is 0 there and the own-session guard only protected sessions above 0.
  Session 0 is now protected like any other, as sysvinit compares it.
- **slinit-binfmt sent trailing blanks to the kernel**, which rejected
  the rule with EINVAL. Lines are now stripped at both ends, as
  systemd-binfmt does.
- **Stopping a paused service waited out its stop timeout, and with
  `stop-timeout = 0` never finished** (a shutdown then hung): the
  stopped process kept the TERM pending. It is now sent SIGCONT after
  the stop signal, as systemd does, and the paused flag no longer
  outlives the process.
- **`pause`, `continue` and `signal` raced the state machine**, reading
  and signalling a pid the exit handler could clear (and the pid be
  reused) meanwhile; they now run under the service lock.
- **`unload` could hand another client a handle to the service it was
  removing**, which could then be started outside the set; the checks
  and the removal are now one step, and a reload no longer brings back a
  name another client just unloaded.
- **A repeated `enable` never retried a persistent link that had failed**
  (read-only `/` early in boot), and the failure was reported as
  success. The link on disk now decides, and a failure is a NAK with
  the reason.
- **An immediate shutdown left an earlier scheduled one armed**, and an
  immediate soft-reboot left `/run/nologin` behind, refusing non-root
  logins after it.
- **`once` turned automatic restart off for good**; it now applies to
  that run only, as runit's `sv once` does.

- **`rc-service --exists` said a stopped service did not exist** (and
  printed its state); like OpenRC's, it now succeeds silently whenever
  the service resolves.
- **A persisted pin for a service named `*.tmp` was lost at boot.**
- **The utmp walks (shutdown wall, `shutdown.allow`) could restart or
  miss entries** while the utmp writer ran; they are serialized.

- **Process and bgprocess services diverged from dinit in ways that
  left the wrong state:**
  - a crash while a hard dependent was still stopping relaunched the
    process at once, past its `restart-delay`, and the relaunch was then
    stopped again; it now restarts through `Stopped()` as dinit does;
  - a process that exited by itself while its service waited for
    dependents to stop went STOPPED under a running hard dependent;
  - a bgprocess smooth recovery whose daemon wrote its pid file late was
    left STARTED with no tracked pid (the daemon then survived shutdown),
    and a failed smooth recovery left the hard dependents STARTED and
    orphaned the new daemon;
  - a bgprocess whose daemon died while its `stop-command` still ran went
    STOPPED early, and that stop-command later sent SIGTERM to the next
    daemon started (a data race on the stop pid as well).

- **slinit-journald in volatile fallback pruned the wrong directory**, so
  `/run` filled without limit; vacuum now follows the directory in use,
  sized to that filesystem (10% max, 5% kept free, as systemd). The
  default binary format now falls back to the volatile directory at
  start-up too, instead of exiting when `/var` is read-only or full.
- **`shutdown -k` kexec'd instead of only warning** (as sysvinit and
  systemd's `shutdown -k` do), **`shutdown now -r` powered off**
  (options after the time were taken as the message), and
  `shutdown -c "reason"` failed with "invalid time".
- **slinit-nuke died with its SSH session** before sending SIGKILL.

- **systemd unit conversion:** `ExecStart=@path name args` shifted
  every argument (the argv0 alias became argv[1]); it now sets
  `command-argv0`. Specifiers (`%n %N %p %i %t %S %C %L %E %%`) passed
  through literally and are now expanded, others warned about.
  `SupplementaryGroups=` is mapped, `PrivateUsers=` is a visible warning,
  and `Group=` without `User=` means root with that group.
- **runit conversion:** `chpst -u user:grp:grp2` produced a `run-as` no
  start could resolve, and `chpst -b` an unknown `argv0` setting; both
  now convert to settings that load. slinit-check reports a `run-as`
  that cannot be resolved.

- **Every journal event's monotonic timestamp was about twice the
  uptime**, and jumped a second at each second boundary: the seconds were
  counted twice. `-o short-monotonic`, the binary journal's monotonic
  fields and `__MONOTONIC_TIMESTAMP` showed it.
- **Performance, measured on the hot paths:**
  - a state transition's journal emit no longer makes three credential
    syscalls and a raw clock syscall per event, nor probes the journald
    socket on every event while it is absent: start/stop of 1000
    services took 3.58 ms and now 1.55 ms without slinit-journald
    (8.27 → 6.71 ms with it);
  - a service's output line is emitted to the journal outside the
    rotator's lock, with no allocation when no journal is set up;
  - `slinitctl list` sends the reply in a few writes instead of one per
    service (1000 services: 816 → 122 µs end to end), and a service
    event goes to each subscriber in one write instead of two;
  - the exit router no longer scans its whole pending table for every
    orphan it reaps (15 µs → 160 ns at the table cap);
  - a shutdown with a `stops-last` service no longer rescans every
    service on each queue pass, and a service with many dependencies no
    longer rescans them from the start each time one comes up.

- **Slow `system-down` hooks or `ifdown` used up the shutdown budget**
  before any service was told to stop, so every service was then
  force-killed. The emergency timer is now armed after the pre-shutdown
  hooks, which are capped at the emergency timeout themselves.
- **The hardware watchdog was disarmed before the final shutdown steps**,
  so a hang there was never caught. For a reboot it is now left armed
  with a 10-minute timeout, as systemd's shutdown watchdog does.
- **After a `remain` shutdown PID 1 could never shut down gracefully**:
  the event loop was gone and later requests were held for ever. PID 1
  now returns to an event loop, as dinit does.

- **Path and mount activation stayed on the configuration a service was
  first loaded with.** A reload that changed `start-on-path-*` kept
  watching the old path, unload then leaked that watch (and a later load
  of the path failed "already registered"), and after a type-change
  reload a trigger started the replaced record. Reload now moves the
  watches, and triggers find the service by name.
- **A path watch died silently** when its directory was removed and
  recreated, or when the inotify queue overflowed; both are re-armed.
  A path-activated service that kept failing was restarted in a tight
  loop with no limit; triggers are now limited as systemd's path units
  are (200 per 2 s), and the re-arm runs off the service lock.
- **The path and service-directory watchers woke PID 1 five times a
  second while idle**; they now sleep until there is something to do.
- **`/metrics`, `/status` and the control socket's status and list
  replies read service state without the lock** (data races under
  `-race`); they are built under the graph lock. The metrics endpoint
  gives a request 2 s instead of 10 s to arrive, so idle connections no
  longer hold every slot.

- **Force-failing a service from the Ctrl-B boot debugger could freeze
  PID 1 for good**, and an open debugger menu or shell froze every start,
  stop and control command while a console service waited for it. The
  force-fail runs off the lock, and a console service starting while the
  menu is open no longer waits for the operator. Stopping the debugger
  also no longer costs up to 200 ms under the service lock on every
  default boot, and a timed-out menu no longer swallows the next key.
- **Shutdown could hang for ever on a dead NFS or CIFS server**, with the
  hardware watchdog already disarmed. Sync now gives up when writeback
  stops making progress, as systemd's does; each unmount is bounded at
  90 s and falls back to a lazy detach, and network filesystems are
  unmounted with MNT_FORCE first.
- **A long SIGPWR power hook stalled the event loop**: orphan reaping,
  Ctrl+Alt+Del, SIGTERM and even a shutdown the hook itself asked for
  waited for it. Hooks run on their own worker, one at a time.
- **`systemd.confirm_spawn` could freeze the state machine** at the
  first unanswered prompt; it now assumes yes after 30 s.

- **slinit-sysusers failed on `u NAME` when a group NAME existed**
  (`g foo` followed by `u foo`): useradd tried to create the group again.
  The existing group is reused, as systemd-sysusers does.
- **One malformed fstab line, or a line over 64 KiB (a long overlay
  entry in `/proc/mounts`), made the whole table unreadable.** Bad lines
  are skipped, as util-linux does.

- **A failed reload left the dependency graph half-applied.** A
  type-change reload refused over `consumer-of` had already moved the
  dependents to a record no longer in the set; it also never checked for
  a dependency cycle. Every step that can fail now runs before an edge
  moves. A bundle (`bundle-of`) reloaded into an empty `type = process`
  when stopped and could never be reloaded when started; and a reload
  that changed `run-as` or `load-options` kept the old `USER`, `HOME`
  and `DINIT_*` values.

- **slinit-check reported systemd units and init.d scripts PID 1 loads
  as "not found"**: it did not enable the fallbacks the daemon enables.
- **slinit-journald parsed every datagram before rate-limiting its
  sender**, so a local user over the limit still cost a full JSON decode
  per message. Untrusted senders are limited first.

- **A dependency cycle loaded without error and then hung.** `a:
  depends-on: b` with `b: depends-on: a` loaded, and both services sat
  in STARTING for ever once started; a cycle reachable from `boot` hung
  the boot. The loader's cycle check could never fire, because a service
  is in the set before its dependencies load. Every dependency that
  waits for its target (depends-on, depends-ms, waits-for, prepared-by,
  and their `.d` forms) now refuses a cycle at load, as dinit does;
  `before`/`after` pairs still load. *Compat:* a configuration with such
  a cycle now fails to load instead of hanging.
- **Signal names other than nine were refused, and any number was
  accepted.** `watchdog-signal = SIGABRT` (documented as the default),
  SIGWINCH, SIGPWR and others failed to parse, so systemd units with
  `KillSignal=SIGWINCH` could not load; `term-signal = -9` or `4096`
  loaded and failed at stop time. Every kernel signal name now resolves,
  with or without `SIG`, and numbers are limited to 0..64.
- **A masked systemd unit was loaded anyway.** A `foo.service` linked to
  `/dev/null` in `/etc/systemd/system` was skipped and the search went on
  to `/usr/lib/systemd/system`; an empty unit file was loaded as an
  empty service. Both now mean masked: the unit is not loadable, and a
  `Wants=` naming it is dropped, as in systemd.
- **The system-up hooks, ifup and rc.local ran with the service-set lock
  held.** An rc.local that ran `slinitctl start` deadlocked until its
  5-minute timeout, and a slow ifup froze every start, stop and exit for
  up to 90 seconds. They now run off the lock; the utmp boot record goes
  through the utmp queue.
- **A stopped service could be SIGKILLed at once instead of getting its
  stop timeout.** A start-timeout tick received just before a stop
  re-armed the timer was handled with the new timer's purpose; the
  mirror case interrupted a restarted instance's start. Process,
  scripted and bgprocess services ignore a tick from a replaced timer.
- **A watchdog or OOM watcher of a finished run could stop the next
  run** when it fired just as the process exited and was restarted.
- **Stopping a service waited for its in-flight health check with the
  lock held**, freezing the state machine for up to the check interval
  plus the unhealthy-command timeout; the check is now cancelled. A
  health checker that reached its failure threshold as the process
  restarted no longer stays disabled for every later instance.

- **`slinitctl attach` could stop accepting clients for a service, and
  the service's console then blocked.** A client dropped while its
  scrollback was still being sent left the drop waiting for an input
  forwarder that had not started yet: the accept loop, or the output
  pump and then the vtty's Close, waited for ever. This is the cause
  of the long-open "vtty Close hang" CI flake. The forwarder now starts
  before the client is visible.
- **`log-level-max = emerg` turned the filter off** instead of keeping
  only emergencies.
- **Every journal event dialed `events.sock` when slinit-journald was
  not running**, 20 times the cost of storing the event. A failed dial
  is now retried after a second, or as soon as the socket file appears.

- **Socket-activated services never got `LISTEN_PID`**, so
  libsystemd's `sd_listen_fds()` returned 0 and the daemon ignored the
  socket slinit passed it (and then failed to bind the port itself). The
  variable has to be the service's own pid, known only after the fork;
  a service given `LISTEN_FDS` (sockets, stored fds, `open-file`) now
  runs through slinit-runner, which exports its own pid, kept across
  exec. Functional case 37 checks it.

- **A `run-as` service could not read its own credentials**:
  `/run/credentials` was created 0700 root, so `$CREDENTIALS_DIRECTORY`
  below it was out of reach. It is 0755 now, and a 0700 one left by an
  older slinit is opened up.
- **Missing parents of a service directory got the leaf's mode**, so
  `state-directory = myapp/data` with 0700 left `myapp` closed to the
  service's user. Parents are created 0755, as systemd does.

- **`slinitctl action` buffered all of an action's output in PID 1**
  before keeping the tail it replies with, so an action that printed
  without end grew PID 1's memory without end (64 MiB of output cost
  256 MiB). Only the tail is kept now.

- **A control client that stalled past the write deadline was left
  hanging for ever.** The timed-out connection was only marked closed;
  the socket stayed open, so a `slinit-journalctl -f | less` scrolled
  back for a few seconds got a possibly torn packet and then no more
  data and no EOF. Any failed write now closes the socket.

- **`shared-logger-lossy` had no effect on a logger that depends on its
  producer**, which is how a shared logger is normally set up so that
  its stdin is wired. Loading the logger loaded the producer first, and
  the producer created the multiplexer before the logger's
  `shared-logger-lossy` and `shared-logger-queue-size` were recorded,
  so producers blocked on a slow logger instead of dropping lines.
  Found by functional case 103, which set the two directives on the
  producer, where they do nothing, and checked only that some lines
  arrived.
- **`success-action`, `failure-action` and `start-limit-action` froze
  the daemon.** The action was started from inside the service's stop
  handling, which holds the scheduling lock, and the shutdown it starts
  takes the same lock to stop every service. The daemon logged
  "Shutting down slinit (...)" and stopped there: no service stopped,
  the control socket answered nothing, SIGTERM was ignored, and as PID 1
  a `failure-action = reboot` left the machine hung instead of
  rebooting. The action now runs once the lock is released. Found by
  functional case 124, which had been checking only that
  `success-action = none` parsed.
- **`restart-kill-signal` was never sent.** It was chosen only while the
  service was in an automatic restart, a state entered after the process
  has already exited by itself, when there is nothing left to signal; a
  `slinitctl restart` stopped the service with the term signal. A stop
  that is the first half of a restart (from `slinitctl restart`, or a
  stop request carrying the restart flag) now sends
  `restart-kill-signal`, as systemd's `RestartKillSignal=` does for a
  restart job; a plain stop still sends the term signal. Found by
  functional case 182, which had been checking only that the service
  started.
- **`slinit-journalctl -k` was empty when PID 1 started without a
  mounted `/dev`.** The kernel-log reader opened `/dev/kmsg` before
  PID 1 mounted devtmpfs, so on a boot straight from an initramfs (or a
  kernel that does not mount devtmpfs itself) the open failed, the
  reader was skipped without a word, and no kernel message reached the
  journal for the whole boot. It is now started again once `/dev` is
  mounted; it replays the kernel buffer from the start, so nothing is
  lost. Found by functional case 203, which used to accept an empty
  `-k`.
- **`slinitctl reset-failed` left the service failed.** It cleared the
  start-failed flag, but `is-failed` also reads why the service stopped,
  and a failed start or a failing exit leaves that reason behind; so
  `is-failed` kept answering "failed" after the reset, for a missing
  binary and a non-zero exit alike. A reset now also returns a stopped
  service's stop reason to a normal stop (its exit status is kept and
  still shown by `status`). Found by functional case 158, which had
  been checking only the CLI's confirmation text.
- **`exec-search-path` did nothing on most services.** The PATH it sets
  was applied only while building the service's own environment, and
  that step returned early when the service had no environment of its
  own (no `env-file`, no `setenv`, no global environment), which is
  the usual case. The child then inherited PID 1's PATH. It now gets
  the configured PATH either way. Found by functional case 190, which
  had been checking only that the service started.
- **The first JSONL event after a crash was lost.** A crash in the
  middle of a write leaves the file ending in part of a line, and the
  restarted sink appended the next event to that fragment; readers skip
  a line that does not parse, and the event went with it. The fragment
  is now ended before anything is appended, so it stays a bad line of
  its own.
- **A start on a full disk kept the binary journal down for the rest of
  the day.** Creating the day's `.journal` file wrote its hash tables
  before its header, so a full disk left a 4096-byte file with no
  header; every later start of `slinit-journald` failed with "bad
  magic" and exited until the next UTC day's file name. A failed create
  now removes what it wrote, and a day file found without a journal
  header is kept as `<name>.<ns>.corrupt` (never deleted, and not read
  as a journal) and a new file started. A file with a valid header this
  version cannot read is left alone, as before.
- **The journal stopped for good after one failed write.** In the
  JSONL sink a write that failed on a full disk kept failing every
  later event, and every flush and rotation, after space came back
  (0 of 10 written), and left a partial line at the end of the file.
  The binary sink (the default) lost its file when a rotation could not
  rename or create one, and refused every event after it with
  "binary sink closed". Both kept that state until `slinit-journald`
  restarted. A failed write or fsync now drops and counts only the
  events that did not reach the file whole, cutting it back to the last
  complete line it holds (an fsync error after complete writes cuts
  nothing), and a sink without a file reopens one on a later event, at
  most once a second, or on `--rotate`. A rotation that failed is not
  tried again for a second, and does not count the event that triggered
  it, which was written, as a write error. The binary sink also starts a new file when the one
  it writes is removed under it, instead of writing into the removed
  file.
- **The JSONL journal was never vacuumed.** With `--format=jsonl` and
  `--compress` (the default) every rotated file is gzipped to
  `.jsonl.gz`, and the vacuum after each rotation matched `.jsonl`
  only, so `-vacuum-files`, `-vacuum-size` and `-vacuum-age` pruned
  nothing: 6 rotated files were kept with `-vacuum-files=2`. Compressed
  files are vacuumed now, each with the `.idx` of the file it was made
  from.
- **`slinit-journalctl --flush` destroyed the day's persistent journal.**
  A boot that started on the volatile journal wrote the same
  `<date>.jsonl` (or `.journal`) name an earlier boot that day had
  persisted, and the flush renamed the volatile file over it: the
  earlier boot's 3 lines for the day became 0. The file already in the
  persistent directory is now rotated aside first, under a rotated name
  (`<date>.<ns>.jsonl` with its `.idx`), so both boots are kept and read
  in the order they were written; the cross-device copy no longer
  truncates an existing file either.
- **A service restarting after its `waits-for` dependency was stopped
  hung in STARTING.** Stopping a `waits-for` (or reached `depends-ms`)
  dependency breaks the link and leaves the dependent running, as
  documented; but when the dependent then restarted — its process died
  under `restart = always`, or a restart-delay ran out — it waited for
  the stopped dependency, which nothing was going to start, and never
  came back. A soft dependency the service no longer holds is not waited
  for on such a restart; a fresh start still starts it and waits for it.
- **`slinitctl rm-dep` could leave a service STARTING for good.**
  Removing the dependency a starting service was waiting for dropped the
  link but not the wait, so the service never re-checked its remaining
  dependencies and never finished starting. It now goes on with the
  dependencies it still has. (dinit has the same gap.)
- **`slinitctl --force stop` could mark a service failed that had not
  failed.** When a forced stop reached a dependency whose own target was
  STOPPED, every hard dependent was given the `dependency-failed` reason,
  including one the operator had already stopped cleanly — so
  `slinitctl is-failed` turned true for it — and including dependents of
  a dependency that was itself stopped on request. As in dinit, a
  dependent already STOPPED is left alone, and the others stop as
  `dependency-failed` only when the dependency's own stop was a failure.
- **Shutdown could wait the emergency timeout with every service
  stopped.** The scheduler ran one pass over the propagation queue and
  then a transition, so a release queued during that pass waited until
  after the transition: a dependency could reach STOPPED still counted
  as required, and the release that came later found it STOPPED and
  never took it off the active count. After a crash restart in a
  dependency chain, `CountActiveServices` stayed above zero with nothing
  running and shutdown waited out its timeout. The propagation queue is
  now drained completely before each transition, as dinit does.
- **Triggering a service queued for a start slot stalled later starts.**
  With `--parallel-start-limit`, `slinitctl trigger` on a triggered
  service still waiting for a slot started it at once, past the limit,
  and when the slot later came the service took it and never gave it
  back: every later start waited for the slow-start threshold. The
  trigger now latches until the slot (or the console) is granted, as it
  does while dependencies are starting, and a slot granted to a service
  that is no longer starting is released at once.
- **A soft reboot turned a dependency's inherited pin into its own.**
  A start pin holds the pinned service's hard dependencies up, but only
  for as long as that pin lasts. The soft-reboot snapshot recorded the
  dependencies as pinned in their own right, so after the soft reboot
  `slinitctl unpin` and `stop` of the dependent left them running and
  pinned, where before it they stopped. Only a service's own pin is
  recorded now; the inherited one comes back with the dependent's.
- **Several control commands changed service state without the
  scheduling lock.** `slinitctl release`, `trigger`/`untrigger`,
  `stop --pin`, `once`, `reset-failed` and `restart` changed a service
  from the connection's goroutine while the event loop could be changing
  the same service and queues, and so did the pin and trigger replay of a
  soft reboot's snapshot and of the persistent pin store at boot;
  `go test -race` reported each. A trigger can complete a start and a
  release can stop a service, so both reached the dependency and
  propagation queues unlocked. They now go through ServiceSet wrappers
  that take the lock and drain the queues, as `start` and `stop` did.
- **`system-call-architectures = native` alone killed the service.**
  Set without a `system-call-filter` list — as were `system-call-log`
  and `system-call-error-number` — it compiled to an empty allowlist,
  which refuses every syscall: the service died with SIGSYS at its
  first one. The systemd unit converter maps
  `SystemCallArchitectures=native`, common in units, so such a unit
  could not run. No list now means no filter: the architecture check
  still applies and every native syscall is allowed, as under systemd.
- **The boot debugger's menu could freeze or deadlock PID 1.** When the
  boot service reached STARTED, slinit stopped the Ctrl-B debugger from
  inside the service-event listener, which runs with the scheduling
  lock held; with the menu open, Stop waited for it to close. Every
  start, stop and control command waited too, and choosing `[f]` in the
  menu — which needs that lock — deadlocked PID 1 for good. The
  debugger is now stopped outside the lock.
- **A signal to PID 1 after the event loop ended panicked the kernel.**
  When its loop returned, slinit released the shutdown signals with
  `signal.Stop`, which hands them back to the Go runtime — whose action
  for SIGINT, SIGTERM, SIGHUP and SIGQUIT is to exit. The final
  shutdown sequence, a soft reboot's hooks and sweep, and a
  `ShutdownRemain` hold all run after that point, so a Ctrl+Alt+Del or
  a stray `kill -INT 1` there was `Attempted to kill init!`. As PID 1
  the signals now stay claimed until slinit is done.
- **A pin persisted just before a power cut could vanish.** With
  `--persist-intent`, a pin's file was written to a temporary name and
  renamed into place without an `fsync`, so after a power cut the file
  could be there but empty, and the next boot silently dropped the pin.
  The file is now synced before the rename and the directory after it,
  as the soft-reboot snapshot already was.
- **The services-dir watcher lost services without a word.** When more
  files changed at once than the kernel's inotify queue holds
  (`max_queued_events`, 16384 by default), the overflow was ignored:
  16484 new files were reported as 8192. And a services-dir removed and
  created again was never watched again. The watcher now rescans its
  directories after an overflow, and re-adds the watch on a removed
  directory once it exists again, rescanning it.
- **A soft reboot reverted edits to the env-file.** The soft-reboot
  snapshot recorded the whole global environment, env-file values
  included, and replayed it over the env-file the new generation had
  just read, so a variable changed or removed in that file came back
  with its old value. As `slinit(8)` documents, only values set with
  `slinitctl setenv-global` are recorded now.
- **Only one `start-on-mount` service per path ever fired.** The mount
  watcher kept a single registration per path, so when two services
  waited for the same mountpoint, or both set `start-on-mount = yes`,
  only the one loaded last started; unloading either removed the
  other's trigger too. Registrations are now kept per service.
- **Saving a service file in vim could unload the service.** The
  services-dir watcher folded each burst of events by "removal wins",
  so vim's save (rename to `svc~`, write a fresh `svc`) or `rm` then
  `cp` reported a file that was still there as removed, and nothing
  reported it back. And since the handler gets only the name, removing
  a shadowed copy in one directory unloaded the service another
  directory still provided. The watcher now judges each burst from what
  is on disk when it settles, and reports a removal only when no
  watched directory provides the name any more.
- **Removing a service file unloaded a service others depend on.**
  With `--watch-services-dir`, a removed file unloaded its service as
  soon as it was stopped. `slinitctl unload` also refuses while another
  loaded service depends on it, or another client holds it; the watcher
  skipped both checks, so the unload stripped the `depends-on` edge and
  the dependent then started without its hard dependency. The watcher
  now applies the same checks, under the lock the unload takes, and
  leaves the service loaded with a warning otherwise.
- **Writing to the readiness fd a second time killed the service.**
  Without a watchdog, slinit closed its end of the readiness pipe as soon
  as the service was ready, so a later write — a daemon that reports
  ready again after a reload, say — died of SIGPIPE. dinit keeps reading
  the pipe until EOF; slinit now drains it too, and closes it when the
  process exits or is stopped.
- **A scripted service whose start once timed out could never start
  again.** The timeout set the stop reason to `timed-out`, and the
  start-command's exit handler read that reason to mean "this attempt
  timed out", while nothing reset it: every later start, however quick
  and successful, was failed as "start command completed after timeout".
  The timeout is now recorded per attempt.
- **A smooth recovery of a ready-notification service left the new
  process's start-timeout running.** The recovered process signals ready
  while the service is already STARTED, and that signal was dropped as
  meaningless. So the start-timeout armed for the new process was never
  cancelled — it later sent SIGINT to the healthy process and failed a
  STARTED service — the watchdog was never re-armed, and the readiness
  pipe was closed, so the first keepalive killed the process with
  SIGPIPE, over and over until the restart limit stopped the service.
  The signal now settles the timer and re-arms the watchdog.
- **A smooth recovery that had to wait out `restart-delay` never
  relaunched.** When a `smooth-recovery` process or bgprocess service
  crashed sooner than `restart-delay` after its last start, the wait for
  the relaunch was armed on a timer that only the process monitor reads
  — and the monitor had already returned with the dead process. The
  service sat STARTED with no process for good, its dependents still
  believing it was up. The relaunch now runs from its own timer, and a
  stop during the wait calls it off.
- **A relative `waits-for.d` in an `@include`d fragment read the wrong
  directory.** `depends-on.d`, `depends-ms.d`, `waits-for.d` and
  `prepared-by.d` were always resolved against the main service file's
  directory, so one written in a fragment, a conf.d overlay or a
  `.override` file in another directory named a directory slinit never
  read, and its dependencies were silently dropped. dinit resolves them
  against the file that contains the setting; slinit now does too, and
  `slinitctl enable` writes into that same directory. A setting in the
  service file itself resolves as before.
- **A command that left a child in the background held its caller.**
  Commands slinit runs itself and reads the output of — `run-action`,
  env generators, the power (SIGPWR) hook, the OpenRC `depend` parser,
  `apparmor_parser` — waited for EOF on their output pipe, which a
  background child holds open: the caller waited for as long as that
  child lived. Output is now read for at most 2 s after the command
  exits, and its exit status is reported as before.
- **A container that exited non-zero left its `slinit-nspawn`
  registry entry behind.** The launcher exited with the container's
  status straight from its wait, skipping the registry cleanup, so
  `slinit-machinectl` went on listing the container. The entry is now
  removed on every exit, and an init killed by a signal gives
  128 + the signal number instead of 255.
- **`autofs-type = direct` set up an indirect autofs mount.** The
  mount options never carried `direct`, and the kernel takes a mount
  without it as indirect, so a direct unit's mount point behaved as a
  directory of keys instead of triggering its own mount. `direct` is
  now passed.
- **`slinit-mount` never unmounted an idle filesystem.** The expiry
  sweep's ioctl number was wrong (`_IO` where the kernel defines
  `_IOW(…, int)`), so every sweep failed and `timeout=` had no effect;
  two unused ioctl numbers (`AUTOFS_IOC_PROTOVER`, `AUTOFS_IOC_EXPIRE`)
  had the wrong sizes as well. The sweep now also runs off the event
  loop: the kernel holds the ioctl until the daemon answers the expire
  request it sends, and the loop is what reads that request.
- **A DHCP client started by `ifup -a` died at its first lease
  renewal.** The output of ifup was read through a pipe that was
  closed as soon as ifup exited, so a client ifup left in the
  background with that output (busybox `udhcpc`) was killed by SIGPIPE
  the next time it wrote, and the interface lost its address. The
  pipe is now read until the last process holding it closes it.
- **A daemon started from rc.local held boot for five minutes, then
  was killed.** rc.local and the hook scripts read their output to EOF
  before waiting for the script, so a background child that inherited
  the output (`daemon &`) kept the wait going: rc.local was held for
  its whole 5 min timeout, logged as failed, and the timeout's
  process-group kill took the daemon down; a child in its own session
  (`setsid … &`) held a hook until it exited, past any timeout. The
  script is now waited for itself, a script that exits on its own has
  nothing killed, and its output pipe is read until the last holder
  closes it, so a daemon writing to it later is not killed by SIGPIPE.
- **A sleep hook could hold a suspend for ever.** As with the shutdown
  hook, the hook's output went to a pipe and `Wait` waited for EOF on
  it, so a hook that left anything running in the background held the
  suspend for as long as that child lived, and a hook that hung held it
  for good. The hook is now bounded the same way: 90 s for the hook, and
  2 s for its output after it exits.
- **One long output line could wedge a service.** The shared logger
  and the standalone `log-forward-udp` path read a service's output pipe
  with `bufio.Scanner`, which stops for good on a line longer than its
  64 KiB buffer. Nothing drained the pipe after that: the service
  blocked in `write(2)` once the pipe filled (shared logger), or wrote
  into a pipe whose read end had been closed (UDP forwarding). A longer
  line is now passed on in 64 KiB pieces and reading goes on to EOF.
- **`slinit-start-stop-daemon --exec` lost a daemon once its binary was
  upgraded.** It compared `/proc/PID/exe` with the path exactly, and
  for a binary replaced on disk that link reads `<path> (deleted)`: a
  `--stop` found nothing and left the old daemon running, and a
  `--start` launched a second one. The suffix is now ignored, as
  Debian's start-stop-daemon and OpenRC's exe matching do.
- **Two path triggers in one directory: only the last one fired.**
  inotify keeps one watch per inode, so a second `start-on-path-*`
  watch on the same directory got the same descriptor and replaced the
  first one's event mask, and slinit's table kept only the last service
  for it: the first never fired, and stopping either service's trigger
  removed the watch the other still needed. Every service sharing a
  watch now gets its events, the masks are combined, and the watch is
  removed only when its last user goes.
- **A shutdown hook that started a background process wedged
  shutdown.** The hook's output was collected through a pipe, and the
  wait for it lasted until every holder of the pipe had closed it, so a
  child the hook left running held shutdown for as long as it lived,
  with no timer left at that stage to rescue it. The output is now
  waited for at most 2 s after the hook exits. The hook itself is still
  waited for until it exits, as dinit waits for it.
- **A stray option on the kernel command line panicked the kernel.**
  As PID 1 slinit receives every boot parameter the kernel did not
  consume, and parsed them with Go's exit-on-error flag handling, so an
  unknown option (`-z`, `-h`) or one of slinit's own without its value
  (sysvinit's emergency `-b` and auto `-a`) exited init: "Attempted to
  kill init!". As dinit does while processing system arguments, PID 1
  now reports and drops such words and boots; a value that fails to
  parse is reported and the rest of the line skipped. Outside PID 1 a
  bad option still stops slinit.
- **`switch-root` could delete the new root's files.** The initramfs
  cleanup removed every top-level entry of the old root except the one
  named exactly like NEWROOT, without the device check its comment
  promised. A nested NEWROOT such as `/mnt/root`, which the precheck
  accepts, had `/mnt` removed recursively — and with it everything on
  the real root. As util-linux and busybox `switch_root` do, the
  cleanup now recurses and deletes only entries on the old root's
  device, never descending into another mount, NEWROOT, or past an
  ancestor of it.
- **A timer from one start attempt could act on the next.** The
  job-timeout, runtime-max, start-delay and start-when-idle timers check
  only the service's state when they fire. One that fired while the
  scheduling lock was held across a stop and a new start — an
  auto-restart, a `restart` — could no longer be recalled, and then
  failed the new attempt at once (job-timeout), stopped the new run
  (runtime-max), or launched the new attempt without its delay, after
  which the new attempt's own timer launched a second process
  (start-delay, start-when-idle). Each callback now acts only if it is
  still the armed timer.
- **`options = starts-on-console` never started.** The service queued
  for the console, and the queue was only pulled when a service holding
  the console released it — so with the console free, nothing ever
  handed it over and the service stayed STARTING; a process service was
  never forked. (The 3.1.6 `Known` note calling the console queue
  vestigial was wrong: `queueForConsole` appends to it.) The first
  waiter now gets a free console at once, as in dinit, and leaving the
  queue keeps the others in order. Acceptance case 187 no longer
  accepts a stuck STARTING as environmental.
- **A relative `SetTime` through `slinit-timedated` set the clock
  behind by the time its polkit prompt took.** The new time was
  computed before authorization, so moving the clock by 90 s with a
  prompt answered after 40 s landed 40 s short. The request is now
  checked again once authorized, as systemd re-runs the method: the
  offset counts from then, and a time-sync service started meanwhile
  refuses it.
- **`slinit-logind`'s `KillSession` with `who=leader` killed the whole
  session.** It wrote the scope's `cgroup.kill`, which is SIGKILL to
  every process, whatever signal was asked for, and any `who` other
  than `leader` was taken as `all`. As in systemd, `leader` now sends
  the requested signal to the leader alone, `all` (or empty) signals
  the session, and anything else is refused with `InvalidArgs`.
- **A service stopped while waiting for a `--parallel-start-limit` slot
  was started anyway.** Its waiter stayed queued, and when the slot
  freed it brought the now STOPPED service up; the second
  `ServiceInactive` left the active count at -1, so shutdown, which
  waits for 0, sat out the emergency timeout. Each start/stop cycle
  while waiting also parked a goroutine for good and added one more
  bring-up. Stopping now withdraws the wait — it is interruptible like
  the console wait, since nothing has run yet — the woken waiter checks
  its wait is still current, and a withdrawn wait wakes its goroutine
  so it exits.
- **An interrupted start kept its `--parallel-start-limit` slot for
  good.** Only a completed or failed start gave the slot back; one
  stopped while STARTING went STOPPED still holding it, and every later
  start waited behind it. Such a start now releases its slot. A starter
  past the slow threshold also stops counting as documented: waiters
  used to be woken only when some start ended, so a slow one still held
  them back while a newcomer could take the free slot ahead of them. A
  timer now wakes the queue when the oldest starter turns slow, and a
  newcomer queues behind those already waiting.
- **A dependency could take the graph past the 32-level depth cap.**
  Depths are recalculated through the dependents of whatever changed,
  but each service only once: in a diamond (`a` on `b` and on `c`, `c`
  on `b`) `a` was reached through `b` before `c` had its new depth, and
  kept a stale one. A test chain gave `a` a true depth of 33 that was
  accepted at a recorded 32. A service is now recalculated again when
  one of its dependencies changes later. The recalculation also checked
  for duplicates with a linear scan under the queue lock — 38 ms for a
  dependency added under a service with 8000 dependents, 1 ms now.
- **One line over 256 KiB on PID 1's stdout or stderr could hang PID 1.**
  The catch-all logger read its pipe with a `bufio.Scanner`, which stops
  for good at the first line longer than its 256 KiB limit: the drain
  returned, nothing read the pipe again, and once its 64 KiB filled the
  next write to PID 1's own stderr blocked forever. The new test's write
  after such a line was still blocked after 2 s. The drain now reads
  until EOF and passes an overlong line on in 256 KiB pieces.
- **A garbage collection could close PID 1's stdout and stderr.** The
  catch-all logger's start, `ReattachStdoutErr` and stop each pointed
  `os.Stdout`/`os.Stderr` at a new `*os.File` for fd 1 and 2 and dropped
  the old one, and Go closes a dropped file's descriptor when the GC
  finalizes it — so the next collection could close fd 1 and 2, the
  catch-all pipe, and let the next `open` reuse those numbers. The new
  test saw both closed after start, reattach, stop and a GC; in this
  package's own tests it silently took the test binary's output with it
  (11 of 60 runs failed at `GOGC=50`). The replaced files are now kept.
- **Appending to a binary journal got slower the larger the file.**
  The DATA hash table had a fixed 233 buckets and the dedup walk read
  and allocated the payload of every node in a bucket's chain before
  comparing hashes, so each append was linear in the file: 25 µs per
  event while the file held 0–20k events, 243 µs at 100–120k. The walk
  now compares the stored hash first, and a new file sizes its DATA
  table from the rotation size the way systemd does (about 233k buckets
  at the default 128 MiB). The count lives in the table object, so
  older files reopen with the table they have. An append at 50k events
  went from 112 µs to 6 µs in the new benchmark.
- **`slinit-inetd` stopped serving when it ran out of descriptors.**
  Its accept loop meant to ride out `EMFILE`, but it only retried
  errors Go calls timeouts, and `EMFILE`/`ENFILE`/`ENOBUFS`/`ENOMEM`
  are not — so a burst of connections that filled the descriptor table
  ended the listener for good. It now retries those with a backoff
  (5 ms doubling to 1 s), and when every listener has really failed it
  exits 1 instead of 0, so `restart = on-failure` restarts it.
- **A failing accept spun a CPU in PID 1.** The accept loop of a
  service's virtual TTY (`vtty`) retried any error other than its own
  Close immediately, and so did `slinit-logouthookd`'s, which also
  logged each attempt; `EMFILE`, the usual cause, lasts until
  descriptors are freed. A test with a listener failing with `EMFILE`
  counted 60 million retries in 300 ms. Both now back off from 5 ms to
  1 s, as the control socket's loop already did.
- **A control client could crash PID 1 by taking a second handle.** A
  connection's handle maps were written by the connection's goroutine
  and read, through `ServiceEvent`, by whichever goroutine was changing
  a service's state, with no lock between them: Go's unrecoverable
  `concurrent map read and map write`, which in PID 1 is a kernel
  panic. `slinit-monitor` with two names, `add-dep` and `enable` all
  take a second handle while the first service can be changing state.
  The new test crashed 5 runs out of 5 in about 5 ms.
- **A control client that stalled inside a packet had its payload run
  as commands.** The control connection re-arms a 30 s read deadline to
  look at the server's state, and treated every timeout as idleness —
  including one after a packet's header had been read. The payload that
  followed was then parsed as new packets: a wall-notice whose text
  held the bytes of a shutdown command rebooted the machine in the new
  test. A timeout after part of a packet now closes the connection.
- **`catlog --clear` of a large log buffer lost the log and printed
  nothing.** A reply is one packet of at most 65535 bytes, but
  `log-buffer-size` has no upper bound and the file-log tail read 65536
  bytes: the reply failed to send, the client saw the connection close,
  and with `--clear` the buffer had already been emptied. The same held
  for a `run-action` printing more than 64 KiB. These replies now carry
  the newest output that fits.
- **A reload that changed a service's type left other clients'
  handles on the old object.** Only the reloading connection's handle
  was moved, and not its event subscription, so `slinit-monitor` or any
  other open client acted on a service no longer in the set and heard
  nothing more about it. Every connection's handles and subscriptions
  now move to the new object.
- **One failed start could block a `lock-file` service until slinit
  restarted.** A start that failed after the lock was taken — a missing
  `standard-input-file`, an `open-file` that could not be opened, a
  missing `slinit-runner` or `slinit-inetd`, a cgroup delegation error —
  returned without closing the lock's descriptor, so its flock stayed
  held and every later start failed "lock-file already locked"; the
  credentials tmpfs and terminal descriptors leaked the same way. Only
  a failure of the fork itself cleaned up. Every failure before the
  child starts now releases what the start had acquired.
- **Two overlapping sleep requests to `slinit-logind` both ran.** A
  `Suspend` (or any sleep call, or the lid) arriving while another sleep
  was in flight went through the whole handshake as well: PID 1 was
  asked to sleep twice in a row, and the first one's
  `PrepareForSleep(false)` told lockers the sleep was over while the
  second was still under way. As in systemd, the second is now refused
  with `org.freedesktop.login1.OperationInProgress`.
- **`slinit-logind` ignored `InhibitDelayMaxSec`.** The setting was
  read from `logind.conf` and reported as `InhibitDelayMaxUSec`, but a
  sleep always waited the built-in 5 s for delay locks to clear. The
  configured value is now the cap; without one it is still 5 s.
- **A full `/run` could make `slinit-logind` reuse a live session's
  id.** The session-id counter was rewritten in place, so a write that
  failed left it empty; it then read back as 0 and the next login was
  handed `c1` again, overwriting the record of a session still running.
  The counter is now replaced through a temporary file and a rename,
  and an id whose session record exists is never handed out.
- **`slinit-logind` reported `NCurrentInhibitors` as 0 whatever was
  held.** It counted files in a state directory nothing writes; the
  locks are kept in memory. It now counts the locks held.
- **`slinitctl run --collect` and `run --type scripted --wait` always
  failed with "unexpected reply: 101".** A handle the connection holds
  reports its service's state changes unasked, and `run` re-loads the
  unit it just started while that unit is changing state; loading a
  service read the next packet as its reply, so it took the pushed
  event for one. `--collect` then left the transient unit loaded and its
  file on disk. Every command reply is now read past such events, which
  are kept for whatever waits on them.
- **`slinitctl run --type scripted --collect` waited for ever.** A
  scripted unit stays STARTED once its command has finished, and
  `--collect` waits for STOPPED; the "unexpected reply" failure above
  used to end the wait first. A finished scripted unit is now stopped,
  then unloaded and its description removed.
- **`slinitctl run` re-interpreted `$` and backslashes in the command.**
  It double-quoted each argument into the transient description but
  escaped only `"`, so the parser expanded `$VAR` and took a backslash
  as an escape: `run -- showargs 'a\b' 'HOME=$HOME'` ran `showargs ab
  HOME=/home/…`. `$` is now written as `$$` and a backslash doubled,
  so the service gets the arguments exactly as given; an argument
  with a newline, which the file cannot hold, is refused.
- **`rc-status ""` panicked.** An empty argument was taken for a
  runlevel name and its first byte read to check for a flag, which
  panicked with "index out of range"; it is now a usage error (exit 2).
- **`slinit-openrc-convert` wrote a file that did not load for
  `no_new_privs=yes`.** It emitted `no-new-privs = yes`, which slinit
  rejects as an unknown setting; it now writes `options = no-new-privs`,
  as its man page always said.
- **A quoted `ExecStart=` path was split in the wrong places.** The
  systemd mapping stripped a leading and trailing quote off every value,
  which on an `Exec*=` line took them off the first and last word:
  `ExecStart="/opt/my app/bin/run" --name "hello world"` ran
  `/opt/my` with the arguments `app/bin/run --name hello` and `world`.
  Exec lines now keep their quotes, which slinit's command parser
  groups words by just as systemd does.
- **A systemd unit ordered after a unit that is not installed failed
  to load.** `After=` and `Wants=` become `waits-for:`, and slinit fails
  a load on any dependency it cannot find, where systemd ignores an
  `After=` or `Wants=` naming a unit that is not installed: 92 of 253
  host units failed to load directly (`display-manager.service`:
  `After=ypbind.service`). A unit loaded directly now leaves out, with a
  note, each such reference that names no service, init.d script or
  unit; one that does resolve is still `waits-for:`, pulling the other
  service in as before, and a `Requires=` on a missing unit still fails,
  as under systemd. `slinit-openrc-convert` had the same fault: `use
  net` became `waits-for: net`, a virtual service no file provides.
  `use`, `after` and `want` (previously ignored) now become
  `waits-for:` only when a script of that name sits beside the
  converted one, and are otherwise left out with a note; a `need` that
  would not resolve is warned about.
- **A systemd unit naming a `.device` or `.mount`, or its own socket,
  loaded wrong or not at all.** Only `.target` references were dropped;
  the other unit types had their suffix cut off (`sysroot.mount` became
  a dependency on a `sysroot` service, a different thing) or, for a
  `.slice` or `.scope`, were copied as they were. An escaped device
  name is not a valid service name, so `qemu-guest-agent.service`
  (`After=dev-virtio\x2dports-org.qemu.guest_agent.0.device`) was
  refused outright. And a unit's own socket became a dependency on
  itself (`avahi-daemon`, `dm-event`, `pcscd`: `Requires=` their
  `.socket`). A `.socket` still stands for the service it activates
  (`lvm2-monitor`'s `Requires=dm-event.socket` is `depends-on:
  dm-event`), a reference to the unit itself is dropped with a note, and
  every other unit type is dropped with a note, as `.target` was.
- **Three systemd mappings were wrong.** `Group=` written before
  `User=` produced `run-as = user::group`, a group named `:group`;
  `Restart=on-success` became `restart = yes`, restarting a service
  that failed, although slinit has `restart = on-success`; and of a
  oneshot's several `ExecStart=` lines all but the last were dropped
  without a word. `User=`/`Group=` now combine in either order,
  `on-success` maps to itself, and the dropped `ExecStart=` lines are
  warned about, since slinit runs one command.
- **A systemd unit's `$VAR`, `$MAINPID` and second `EnvironmentFile=`
  were lost without a word.** systemd substitutes `$VAR` in an `Exec`
  line from the unit's environment files when it runs the command;
  slinit expands it when the file is loaded, from its own environment,
  so `qemu-guest-agent.service`'s `${FILTER_RPC_ARGS}` became nothing.
  That is now warned about. `ExecStop=kill -s SIG $MAINPID` (slinit has
  no `$MAINPID`, so the kill had no PID) becomes `term-signal = SIG`
  when SIG stops the daemon — `TERM`, `INT`, `QUIT`, `KILL` or the
  signal `KillSignal=` names; a `HUP` or `USR1` sent that way is a
  reload, and is dropped with a warning, leaving `KillSignal=` to stop
  the service. Any other `ExecStop=` using `$MAINPID` is dropped with a
  warning. A
  second `EnvironmentFile=`, which replaced the first, is warned about
  too: slinit reads one env-file.
- **`slinit-runit-convert` and `slinit-sysvinit-convert` split commands
  in the wrong places.** The runit converter split the exec line
  shell-style to resolve a bare command name or peel `chpst`, then
  joined the words with plain spaces: `exec touch "/tmp/file with
  space"` ran `touch` with three arguments, and a line starting with an
  absolute path was copied as written, which slinit's command parser
  does not read as the shell does (`'a\b'` became `ab`). Words are now
  quoted back for slinit in every case (and a backslash in the exec
  line is read as the shell reads it). The sysvinit converter copied a
  process field as it was, so `/bin/dmesg > /var/log/dmesg.boot` ran
  `dmesg` with the arguments `>` and `/var/log/dmesg.boot`; a field
  with a shell metacharacter now runs as `/bin/sh -c "exec …"`, which
  is what sysvinit and busybox do with it.
- **A stopped console stopped PID 1.** Ctrl-S or Scroll Lock on a VT,
  or XOFF on a serial line, stops a console taking output, and slinit
  wrote its `[ OK ] name` lines with the scheduling lock held: to the
  secondary consoles (`console=tty0 console=ttyS0`, or `--console-dup`)
  directly, and through the catch-all pipe, whose drain blocked on the
  console until the 64 KiB pipe filled. No service started or stopped
  and `slinitctl` hung until the console was released. Measured: the
  first `[ OK ]` line to a stopped secondary console never returned,
  and with a stopped catch-all console PID 1 blocked after 3754 lines.
  A console that takes no output for a second is now given up on: what
  it misses is dropped, and when it takes output again it is told how
  much. A console that takes its output, however slowly (a serial line,
  a container runtime's stdout), gets exactly what it got before, with
  the same back-pressure. At soft reboot and exit, slinit now
  waits at most 5 s for a slow console to write what it is still owed.
- **A stalled `slinit-journald` slowed every state transition.** Each
  event went to the journal socket with a 10 ms deadline, under the
  scheduling lock; once the daemon stopped reading, every transition
  waited out that deadline. Measured: 1000 service starts took 8.4 s
  instead of 8 ms. Once the daemon has taken nothing for 100 ms, sends
  no longer wait until one goes through again (1000 starts: 0.1 s); a
  daemon that only pauses (fsync, rotation) is waited for as before.
  The in-memory event ring keeps every event as before.
- **After `slinit-journald` restarted, it got no more events from PID 1.**
  slinit kept its connection to the daemon's old socket and never
  dropped it, so every later event failed with `ECONNREFUSED` until
  slinit itself restarted (measured: 100 events after the restart, 0
  delivered). A send that finds the socket gone now drops the connection
  and the next event dials the new one.
- **A syslog daemon that stopped reading stopped slinit.** slinit's main
  log went to `/dev/log` with no deadline, under the scheduling lock: in
  container mode with the host's `/dev/log` mounted in, or when slinit
  is not PID 1, a stalled daemon held it at the next message (measured:
  blocked after 278 service starts). Messages now go to syslog from a
  goroutine of their own through a bounded queue. A daemon that keeps
  reading, however slowly, is waited for as before and gets every
  message; once it has taken nothing for a second, messages are dropped
  until it reads again, and it is then told how many. On exit slinit
  waits at most 2 s for the queue to drain, including on the error
  exits that used to skip it.
- **A stalled shared logger froze PID 1 when one of its producers
  restarted.** With the logger stopped (`kill -STOP`) or hung, the
  producer's reader in slinit blocked writing into the full mux pipe —
  slinit holds the pipe's read end, so the write never fails — and a
  restart of the producer waited for that reader while holding the
  service queue lock: the state machine, the control socket and child
  reaping all stopped (measured: the second `start` never returned).
  The old reader is now retired without waiting; the new instance
  forwards nothing until the old one has finished its last write, so
  lines still reach the logger in order.
- **A stalled `output-logger` beside a `logfile` froze PID 1 on the
  next restart.** slinit copies each line to the logger from the
  goroutine that writes the logfile; with the logger stopped, that copy
  blocks once the 64 KiB pipe fills, and an auto-restart closed the old
  rotator under the service queue lock, waiting for that write forever
  (measured: the service stuck in STARTING, queue lock never released).
  A restart now stops the previous instance's logger first — it used to
  be left running — which makes the blocked write fail, so the restart
  goes through. A logger that stops reading still holds up the logfile
  and then the service, as a full pipe would; a slow but healthy logger
  still gets every line.
- **Any local user could hold up every getty start for 10 seconds.**
  The utmp entry for a service with `inittab-id`/`inittab-line` was
  written while slinit held the service queue lock, and glibc waits up
  to 10 s for a lock on utmp that anyone able to read the file can
  take: with a reader holding it, each getty start froze the state
  machine and the control socket for 10 s. The utmp clear at exit
  stalled the service's monitor the same way. Both now run in order on
  a goroutine of their own; a clear is still written after the create
  for the same process. A shutdown waits for the queued writes, for up
  to 5 s, before it writes its own utmp/wtmp records, and a soft reboot
  before its exec, so the clears of the services it stopped are not
  written after the shutdown record or lost.
- **A `log-forward-udp` host name was looked up with the service queue
  locked.** Each start of such a service resolved the name in DNS while
  holding the lock, so a resolver that did not answer froze the state
  machine and the control socket for 10 s per start (measured). A host
  name is now resolved when the service prints its first line, by the
  goroutine that reads its output and not under the lock, so that line
  and the ones after it still reach the remote; a failed lookup is
  logged and disables the forwarding, as before. An IP address is still
  used at once.
- **Each auto-restart of a `log-type = command` service left an
  output-logger behind.** Every start spawned a new output-logger (and
  error-logger) and overwrote the previous one's supervisor, which only
  a stop for good shut down; after an auto-restart the old logger kept
  running, one more per restart. The previous loggers are now retired
  when new ones start: each still gets what its instance wrote last,
  then exits at the end of its input or is stopped a second later.
- **In container mode slinit hid the runtime's `/run` and its own
  output.** A container's slinit is PID 1 of its namespace, and was
  taken for the machine's init: with `CAP_SYS_ADMIN` it mounted a
  fresh tmpfs on `/run`, hiding Docker's and Kubernetes's
  `/run/secrets` and podman's `/run/.containerenv` from every service
  (measured: a service reading `/run/secrets/db_password` found
  nothing), and it pointed its stdout and stderr at `/dev/console`,
  so the runtime's log stream got none of its output. Both are now
  done only by a PID 1 that is not in container mode.
- **`--ready-fd` reported the control socket before it existed, and
  `pass-cs-fd` did not work for a service started at boot.** The boot
  services were started before the control server: an internal boot
  service reached STARTED, and the readiness notification went out,
  while the socket was not there yet (measured: a connect at the
  moment of the notification failed with "no such file or
  directory"), and a boot service with `options = pass-cs-fd` had its
  connection closed unserved, so its `slinitctl --use-passed-cfd`
  failed with "broken pipe". The control server is now listening
  before the boot services start, as in dinit; a shutdown requested
  before the event loop is running is carried out once it is, or at
  once if PID 1 is waiting in a boot-failure menu.
- **With `--ready-fd`, nothing ran at the end of boot.** The readiness
  notifier replaced the end-of-boot handler instead of being chained to
  it, so with `--ready-fd` (`-F`) the hooks in
  `/etc/slinit/hooks.d/system-up`, `ifup -a`, `/etc/rc.local`, the
  watchdog's boot-ready and the muting of the boot console were all
  skipped (measured: a system-up hook did not run). The notification is
  now sent after them.
- **The rescue and boot-collapse menus looped forever on a console
  that only returns EOF.** An EOF is how a Ctrl-D on an empty line
  reaches the menu, so each was taken for "continue": on a hung-up
  console, or `/dev/null` bound on `/dev/console`, the boot was
  retried, failed and the menu presented again at once, without end
  (measured: 3542 menus and 800 KB of log in 2 s), and the 60 s
  auto-reboot never came. One EOF is still a Ctrl-D; another with no
  key read since is ignored and the menu waits out its timeout.
- **slinit.8 said `--run-mode=remount` re-mounts `/run` with safe
  options.** It detaches the existing `/run` and mounts a fresh, empty
  tmpfs in its place, which is what the page now says.
- **`slinit-journalctl --vacuum-size`/`--vacuum-files` deleted the file
  slinit-journald was writing.** Vacuum spared only the file named
  after today's UTC date, but the daemon names its file after the day
  it opened it and rotates it by age or size, not at midnight: from the
  first midnight after it was opened, the active file looked rotated
  (measured: `--vacuum-files=1` removed 2 files, the active one among
  them), and the daemon went on writing into an unlinked file. The
  newest file of each format that still has its plain date name, and
  every file a running slinit-journald holds open, are now spared.

## [4.0.2] — 2026-11-22

**A fix release on the 4.0 long-term-support line.** Two more
slinit-logind faults found by Plasma under SDDM on sl-demo1: a suspend
left the lock screen rejecting the password, and "Switch User" froze the
display. Both are fixes against systemd-logind's behaviour, whose
interface slinit-logind implements. The control protocol stays at
version 7, and nothing documented changes for a system without a
Wayland desktop.

### Fixed

- **A suspend through login1 called itself over and over.** Since 2.5.1
  slinit-logind asked PID 1 to sleep with `slinitctl suspend`, and
  `slinitctl suspend` itself goes through login1 unless given
  `--no-coordination` — so every suspend from a desktop menu, the sleep
  key or the lid came back to slinit-logind, which announced
  PrepareForSleep again, waited five seconds for the delay locks, and
  called `slinitctl` again, for as long as the bus let the calls nest.
  On Plasma the screen locker reset on each round, so the password being
  typed was discarded and unlocking seemed to fail. slinit-logind now
  passes `--no-coordination`, since it has already done the coordinating.
- **"Switch User" from a Wayland session hung.** slinit-logind left a
  controlled session's VT in whatever mode the display manager had put
  it in, and never paused the session's devices. On Plasma under SDDM a
  switch to the new greeter's VT waited for a release that never came,
  and KWin kept DRM master. slinit-logind now holds the VT of a session
  with a controller as systemd-logind does: on a switch away it drops
  DRM master, revokes the input devices, tells the controller with
  PauseDevice and lets the switch through; when the session comes back
  to the front it resumes them and sends ResumeDevice with the
  descriptor. Both signals go to the controller only, not to the whole
  bus. A device taken by a session in the background is handed back
  paused with `inactive` set, instead of taking DRM master from the
  session in front. The VT goes back to text mode with automatic
  switching when control is released.

## [4.0.1] — 2026-11-22

**The first fix release on the 4.0 long-term-support line.** Plasma's
Wayland session did not start on an installed Sunlight system: the
compositor was refused the GPU's card node, and once it had failed, the
session it had taken stayed taken for every restart. Both are gaps
against what systemd-logind does and desktops rely on, so on the LTS
line they count as fixes, not features (STABILITY.md: an interface owned
by another project follows that project). Nothing documented in 4.0.0
changes; the control protocol stays at version 7.

### Fixed

- **A Wayland compositor that died left its session taken.**
  slinit-logind never released a session's control when the compositor
  holding it left the bus, so every compositor started after it in that
  session was refused `DeviceIsTaken` — KWin restarts itself and never
  came up. Control, and the devices handed out under it, are now
  released when the controller's bus connection goes, as systemd-logind
  does.
- **The user at the screen got no access to the seat's devices.**
  systemd-logind and elogind give the user of a seat's active session a
  read/write ACL on the devices udev tags `uaccess` (GPU card node,
  sound, cameras, optical drives, game controllers) and move it when the
  active session changes; slinit-logind did not. X11 hides it, the X
  server being root, but KWin opens the card node itself, so Plasma's
  Wayland session went back to the login screen unless the user was in
  the `video` group — which gives the card to that user even when
  someone else is at the screen. slinit-logind now writes those ACLs
  itself, for the system instance only. Checked on an installed system
  with Plasma 6.7: the Wayland session starts with the user in no device
  group, and the card, sound and cdrom nodes are read/write for that user
  alone.
- **slinit-logind's debug output now records TakeControl, TakeDevice and
  ReleaseDevice**, which it did not log at all.

## [4.0.0] — 2026-11-21

**The first long-term-support release.** 3.x was the development line;
by 3.22 slinit boots Sunlight on real hardware — an Intel NUC as well as
the development VMs — with GNOME, and the last releases were fixes for
what turned up there. 4.0 freezes that surface.

**Nothing breaks.** 4.0.0 is 3.22.1 with the fixes and documentation
below: no directive, option, command or flag is removed or changes
meaning, the control protocol stays at version 7 (minimum compatible
version 1), and every service file, script and `slinitctl` that works
with 3.22 works with 4.0. Moving from 3.22 needs nothing but the
upgrade. The major number marks the start of a support promise, not an
incompatible change.

**What long-term support means here** (STABILITY.md, "Long-term
support"):

- The 4.0 line takes bug and security fixes only — no new directive,
  option, command, flag or subsystem, not even an additive one.
- It is supported until six months after the next LTS line is
  released.
- New features resume in 4.1, starting with more of systemd's
  service-manager surface, under the ordinary rules.
- 3.x and older are no longer supported; SECURITY.md lists what is.

### Fixed

- **`slinit-supports`, `doc/features.md` and the project statistics
  left out `options = stops-last`.** Options, unlike directives, are not
  discovered from the parser; they are listed by hand in the feature
  table, and 3.22.0 added the option to the parser only, so all three
  said slinit had 13 options when it had 14. A test now fails when the
  parser accepts an option the table does not list.

### Documentation

- **The 4.0 long-term-support policy is written down.** STABILITY.md
  gains a "Long-term support" section: 4.0 is 3.22 frozen and breaks
  nothing, the control protocol stays at version 7 throughout 4.x, the
  4.0 line takes bug and security fixes only, and it is supported until
  six months after the next LTS line. SECURITY.md's table follows it:
  4.0.x and the newest 4.x minor are supported, 3.x and older are
  closed. The roadmap, README, CONTRIBUTING, CLAUDE.md and the pull
  request template say the same.
- **slinit(8) describes the shutdown sequence**, including the
  stops-last hold and the journal tail written after the kill sweep.
  slinit-journalctl(8) says how boots are ordered and documents the
  `shutdown-*.journal` files; slinit-timedated(8) says what SetTimezone
  tells the kernel; the operator's guide has "What happened during the
  last shutdown?".
- **Two commands named a service after its binary.** The operator's
  guide said `slinitctl restart slinit-logind` and slinit-journal-
  migrate(8) `slinitctl restart slinit-journald`; slinit-services names
  them `logind` and `journald`, so both failed. doc/tools.md no longer
  says slinit-timedatectl never uses D-Bus.

## [3.22.1] — 2026-11-21

**A patch: `slinit-timedatectl` misreported the clock for any user but
root.** Found on an Intel NUC installed from 3.22.0. A patch, not a
minor: only output that was wrong changes, and no setting or interface
is added. The control protocol stays at version 7.

### Fixed

- **`slinit-timedatectl` said the clock was not synchronized, and the
  NTP service inactive, for any user but root.** "System clock
  synchronized" was whether the NTP daemon ran, not the kernel's
  answer, and whether it ran comes from slinit's control socket, which
  only root can use; so on an Intel NUC with chronyd running and in
  sync, a user saw "no" and "chronyd (inactive)". The first is now the
  kernel's answer (`adjtimex`), as in systemd and in
  `slinit-timedated`'s `NTPSynchronized`; the second is asked of
  `slinit-timedated` over the system bus when the control socket is out
  of reach, as systemd's timedatectl asks timedated, and reads
  "unknown" only if that fails too. `show` prints `NTP=yes` for such a
  user now, where it said `no`.

## [3.22.0] — 2026-11-21

**The rest of a shutdown reaches the journal, and clock changes stop
misleading it.** Found on an installed Sunlight system with GNOME. A
minor, not a patch: `options = stops-last` is a new setting, and a
service file that uses it is refused by older slinit, so a package
adding it to the log daemon has to require 3.22.0. The rest are fixes:
a time zone change no longer moves the clock or leaves the hardware
clock on local time, and `slinit-journalctl` orders boots as they
happened whatever the clock said. The control protocol stays at
version 7.

### Added

- **`options = stops-last`, so the log daemon sees the whole
  shutdown.** At shutdown a stops-last service, and what it depends on,
  keeps running until every other service has stopped, then stops in
  turn. slinit-journald was stopped among the first — nothing depends
  on it — so what the rest logged on their way down never reached the
  disk. A slinit extension; dinit has no equivalent.
- **PID 1 persists the end of the shutdown.** slinit-journald now
  records, after each fsync and on exit, how far it has persisted
  (`/run/slinit-journald.persisted`). After the final SIGTERM sweep,
  slinit writes this boot's later events from its ring buffer into a
  `shutdown-*.journal` file beside journald's, which
  `slinit-journalctl` reads with the rest. Nothing is written without a
  marker for the running boot.

### Fixed

- **Changing the time zone moved the clock and left the hardware clock
  on local time.** `slinit-timedated` tells the kernel the new offset
  with `settimeofday`, and the kernel treats the first such call of a
  boot as the moment to adopt a local-time RTC: it shifts the running
  clock by the offset and from then on writes local time into the RTC.
  So the first time zone change of a boot — GNOME's Date & Time panel
  — set the clock back two hours on a Bucharest system (chronyd then
  stepped it forward), and the next boot started two hours ahead.
  systemd seals that first call at boot; `slinit-timedated` now makes a
  zero-offset call first, which takes the slot without shifting
  anything. Checked on an installed system: a change to Europe/Berlin
  and back moved the clock by an hour before, and not at all after.

- **`slinit-journalctl` put a boot whose clock was wrong out of place.**
  `--list-boots` ordered boots by their smallest wall-clock time, so a
  boot in which the time was set back — by hand, by chronyd, or by a
  time zone change (below) — was listed as the oldest, and `-b -1`
  showed another boot; a boot that started with the clock ahead was
  listed as the current one. Reading the persistent journal also merged
  entries by wall-clock time alone, so entries after a step were shown
  outside their boot. Boots are now ordered as they were written —
  files in name order, each in write order, the live buffer last — and
  within a boot entries keep their monotonic order, so no clock decides
  either. Checked on an installed system's journal: a boot with the
  clock set back moved from `-5` to its place, and one that started two
  hours ahead from `0` to its place.

## [3.21.4] — 2026-11-21

**A patch: a shutdown hang with shared soft dependencies.** On an
installed Sunlight system with GDM, every reboot took close to two
minutes, because slinit waited out its 90-second emergency timeout. A
patch, not a minor: only the hang goes, and a service now stops when the
services that wanted it have stopped, which is what was meant all
along. The control protocol stays at version 7.

### Fixed

- **A shutdown could hang for 90 seconds when two services both waited
  for a third.** With `boot` waiting for `gdm` and `polkitd`, and `gdm`
  itself `waits-for: polkitd` — a GDM install enabled through `boot.d`
  — polkitd was counted as needed three times by two dependents. The
  extra count was never released, so at shutdown polkitd, and logind,
  dbus and early-setup beneath it, never got a stop, and slinit waited
  out its 90-second emergency timeout before rebooting. A service that
  started while a dependent was still starting attached that dependent
  itself, and the dependent's own propagation then required it again.
  The second require is now skipped when the dependency is already held.
  dinit has the same code but runs its propagation queue last-in
  first-out, which closes the window; slinit's queue is first-in
  first-out. On the GDM system, a reboot went from 113 seconds to 19.

## [3.21.3] — 2026-11-21

**A patch: the D-Bus settings daemons had no `PATH`.** Found checking
v3.21.2 on a freshly installed Sunlight system with GNOME, where
"Automatic Date & Time" still could not be switched on. 3.21.2's fix
was right but had been checked with `slinit-timedatectl` from a shell,
which has a `PATH`; the daemon started by D-Bus has none. A patch: only
what did not work changes. The control protocol stays at version 7.

### Fixed

- **`slinit-timedated`, `slinit-localed` and `slinit-hostnamed` ran
  every program by name with no `PATH`.** dbus-daemon's activation
  helper starts them with an emptied environment, and Go has no default
  search path, so each `slinitctl`, `hwclock`, `locale` and `loadkeys`
  failed. timedated reported `NTP` false while chronyd ran, so GNOME
  showed automatic time off, `SetNTP` failed, a manual `SetTime` was
  not refused while chronyd kept the time (chronyd then logged a time
  jump and lost sync), and the hardware clock was never written.
  localed accepted any locale, installed or not, and did not load a new
  console keymap. They now set systemd's default `PATH` when they start
  without one. Checked on the installed system through D-Bus: `NTP`,
  `CanNTP` and `NTPSynchronized` read true, `SetTime` is refused with
  `AutomaticTimeSyncEnabled`, and `SetLocale` refuses a locale that is
  not installed.

## [3.21.2] — 2026-11-21

**A patch with three fixes found on an installed Sunlight system running
GNOME.** GNOME's automatic date and time could not be switched on,
because timedate1 did not see the packaged chronyd that was running; the
three settings daemons logged nowhere; and slinit-logind refused the
inhibitor locks GNOME takes. A patch, not a minor: the only visible
change is that what did not work now does. Nothing could rely on a
running chronyd being reported as absent, and the inhibitor rules are
the ones systemd-logind applies by default, which desktops are written
against. The control protocol stays at
version 7.

### Fixed

- **`slinit-timedated` and `slinit-timedatectl` found no time-sync
  service unless it was in `/etc/slinit.d`.** A packaged one lives in
  `/lib/slinit.d`, as chronyd does on Sunlight, so `CanNTP` read false,
  `timedatectl` said "NTP service: n/a", and GNOME's "Automatic Date &
  Time" could not be switched on — with chronyd running and in sync. They
  now search slinit's four system service directories, in its order; a
  test keeps the list equal to the daemon's. Seen on an installed
  Sunlight system with GNOME, where the panel then allowed setting the
  clock by hand.
- **`slinit-timedated`, `slinit-hostnamed` and `slinit-localed` logged
  nowhere.** Started by D-Bus activation, their stderr is dbus-daemon's,
  usually `/dev/null`, so a changed clock, time zone, host name or locale
  left no trace, and neither did a failed start. They now also log to
  syslog, which slinit serves into the journal:
  `slinit-journalctl -t slinit-timedated`.
- **`slinit-logind` refused every inhibitor lock from a user.** Only root
  could call `Inhibit`, so gnome-session logged "Failed to get delay
  inhibitor: access denied" at each phase and could not lock the screen
  before a suspend, and gsd-power could not take over the power key.
  `Inhibit` now follows polkit's defaults for `login1.inhibit-*`, as the
  power calls have since 3.15.0: delay locks on shutdown and sleep, and
  idle blocks, are anyone's; block locks on shutdown and sleep and the
  `handle-*` key locks need a local session of the caller's own. The
  number of locks held is capped at 8192, as systemd's `InhibitorsMax`,
  since each one costs slinit-logind a descriptor; past it the call fails
  with `LimitsExceeded`.

## [3.21.1] — 2026-11-20

**No product code changed**: documentation, tests and the demo, as in
v3.19.1. The binaries are v3.21.0's. Cut because the documentation was
wrong in ways a reader would act on — it said slinitctl could not
control a dinit daemon, that no D-Bus daemon serves hostname and time
settings, and that `stop` returns before the service has stopped — and
because the unit suite left processes running after it finished.

### Tests

- **The unit suite no longer leaves processes behind.** Two tests did:
  `TestWatchdogTriggersRestartOnFailure` returned with its restarted
  service still running a `sleep 60`, and the bgprocess restart tests
  killed their daemon at cleanup, which the service under test then
  restarted, as it is meant to, after the test had returned. Both now
  stop the service. Found by comparing the running processes before
  and after `go test ./...`; nothing is left now.
- Functional case `60-umask` is now `60-service-env`, which is what it
  tests; `umask` is case 71.
- The demo's `trigger-autofire` keeps its output in a buffer, and
  `tests/performance/demo/softreboot-cycle.sh` prints its status and log
  to the console every generation. It failed its start once after a real
  soft reboot, three causes have been ruled out, and what its own
  `slinitctl` calls said is the evidence still missing; a failing cycle
  now records it.

### Documentation

A pass over every Markdown file, checked against the code rather than
against the previous wording. What was wrong, beyond counts:

- **slinit(8) said the control protocol is backwards-compatible with
  dinit and that `--dinit-compat disable` lets slinitctl talk to a real
  dinit.** Neither was true: the command numbers are dinit's, the packet
  framing is not, and `--dinit-compat` never reached a dinit daemon.
  slinitctl drives one since 3.17.0 by detecting it and speaking dinit's
  own format; slinit(8), slinitctl(8)'s `--dinit-compat` entry (which
  still said it could not) and STABILITY.md (which called the shared
  numbers "wire-compatible") now say so.
- **slinit-hostnamectl(1) and slinit-timedatectl(1) said there is no
  D-Bus daemon for their settings**; slinit-hostnamed and
  slinit-timedated have existed since 3.19.0 and use the same code.
- **The roadmap said pam_slinit.so's session logic was not written**;
  it shipped in slpam 1.10.0 and is on Sunlight's login path.
- **The operator's guide said `stop` returns once accepted** (it waits
  since 3.11.0) and **that `disable` stops the service** (only when
  nothing else holds it up), and called `=` on `depends-on` valid
  everywhere before it was (3.21.0). It now shows `shutdown +N` / `-c`,
  and gives a `dbus-send` form where it assumed `loginctl`, which
  comes from elogind or systemd and is absent on a system with neither.
- **README claimed "roughly 250 systemd directives"**; the `.service`
  reader takes 96 keys, and the README now says that.
- slinit-service(5) now gives the default and the meaning of 0 for
  `restart-limit-count`, and which releases ignored an explicit 0
  timeout or restart delay; SECURITY.md covers the polkit-authorized
  D-Bus daemons and `io-uring-filter`; STABILITY.md lists timedate1,
  hostname1 and locale1 among the interfaces owned by other projects.
- doc/tools.md lacked `slinit-immortal-convert` and `slinit-inetd`; the
  functional suite's table lacked cases 231-248; the fuzz README put
  five targets in packages they left and missed three others;
  CONTRIBUTING.md had no section behind the feature-request template's
  "see CONTRIBUTING.md"; EXAMPLES.md called logger methods that do not
  exist.

## [3.21.0] — 2026-11-20

**A minor, from dinit 1da9c8f..fe7ace7 (issue #600). A `log-type = pipe`
producer's pipe now outlives its stops, as in dinit: slinit closed it
whenever the producer stopped, so a `consumer-of` service such as `cat`
read end-of-file and exited, and the producer's next output was lost. A
producer with a loaded consumer can now be unloaded, a placeholder
keeping the pipe until it is loaded again, and `=` and `:` are
interchangeable on every setting, so a dinit file with `waits-for =
name` loads. Both changes are under Changed, because a setup could rely
on the old behaviour. The control protocol stays at version 7.**

### Changed

- **A `log-type = pipe` producer's pipe stays open across its stops**, as
  in dinit, where it belongs to the service record. slinit closed it
  whenever the producer stopped, so its `consumer-of` service read
  end-of-file and, for a consumer such as `cat`, exited: everything the
  producer wrote on its next start was lost. Found by porting dinit's
  `log-via-pipe` test, whose first half (start/stop twice) failed.
  - **Compat:** a consumer that relied on end-of-file to finish when its
    producer stopped keeps running; stop it explicitly.
- **`=` and `:` are interchangeable on every setting**, as dinit's parser
  and dinit-service(5) have them ("no functional difference"). slinit
  required `:` on the dependency keys and `=` elsewhere, so a dinit
  service file with `waits-for = consumer` (dinit's own test files have
  one) did not load. `+=` is still only accepted where it was.
  - **Compat:** a file that failed to load for this reason now loads;
    `slinit-check` no longer reports it.

### Added

- **A producer with a loaded log consumer can be unloaded**, as in dinit
  (1e50862, b58775b, issue #600): a placeholder takes its output pipe
  and the link to the consumer, so the consumer goes on reading, and
  loading the producer again hands both back. `unload` refused such a
  producer. The placeholder is not listed, and goes when the consumer is
  unloaded; a producer that cannot feed a consumer (not `log-type =
  pipe`) is refused while the placeholder holds its consumer.

### Tests

- dinit's `log-via-pipe` integration test, ported for scripted, process
  and bgprocess producers (start/stop twice, then unload, start, stop
  twice), plus the placeholder's survival of a failed load; each fix
  mutation-checked. The same scenario passes end to end against a
  user-mode slinit with dinit's exact service files.

## [3.20.0] — 2026-11-19

**A minor, from reviewing finit up to 631baab7. Read Security first: a
`reload` kept settings the new file no longer had, so removing `run-as`,
`supplementary-groups`, capabilities or an rlimit kept those privileges
until slinit restarted. A reload now leaves a service exactly as a fresh
load would, and the first load and the reload share one code path,
which also makes six directives that only worked after a reload work
from boot. Changed lists what an existing config may notice: an
explicit `start-timeout = 0` / `stop-timeout = 0` now waits forever, as
documented. `shutdown` takes a time, a message and `-c`, and a scheduled
shutdown refuses new logins in its last five minutes. The control
protocol stays at version 7; dinit compatibility is unchanged.**

### Added

- **`shutdown TIME [MESSAGE...]` and `shutdown -c`.** Under the name
  `shutdown`, slinit-shutdown refused any time but now, and `-c` was an
  unknown option; scheduling, the wall countdown and cancelling existed
  only as `slinitctl shutdown`. The command now hands `+N`, `N` and
  `HH:MM` to the same scheduler, with the message appended to the
  warnings, and `-c` cancels. The time is parsed by one function shared
  with slinitctl. From finit `20c422af`.
- **A scheduled shutdown refuses new logins in its last five minutes**,
  by creating `/run/nologin` for pam_nologin, as systemd-logind,
  sysvinit's shutdown and finit do. It is removed when the shutdown is
  cancelled or moved further away, and before a scheduled soft-reboot
  runs, since `/run` survives one. A `/run/nologin` the administrator
  created is left alone. System manager only.

### Security

- **`reload` kept settings that the new file no longer had.** The loader
  applied most settings only when present, so a reload that removed
  `run-as` left the service running as the old user, and removing
  `supplementary-groups`, `capabilities`, `capability-bounding-set`, an
  rlimit or a user-namespace mapping kept those privileges until slinit
  restarted (removing a seccomp, sandbox or `protect-*` setting kept the
  restriction). 37 fields in all. A reload now leaves a service exactly
  as a fresh load of the same file would; `TestReloadEqualsFreshLoad`
  checks that over every service file in the functional and acceptance
  suites, in three directions. Found while reviewing finit `bf42811a`,
  which fixed the same thing for groups. Variables from `setenv` are
  kept on purpose.

### Changed

- **`start-timeout = 0` and `stop-timeout = 0` now wait forever**, as
  slinit-service(5) always said; an explicit 0 used to leave the 60 s /
  10 s default in place. `restart-delay = 0` likewise restarts at once
  instead of after 0.2 s.
  - **Compat:** a service with an explicit 0 that relied on the default
    timing should state the value it wants.
- **`restart-limit-interval` without `restart-limit-count` keeps the
  default count of 3.** It set the count to 0, which means unlimited
  restarts.
  - **Compat:** for unlimited restarts, say `restart-limit-count = 0`.
- **`timeout-abort-sec`, `timeout-start-failure-mode`, `exit-type`,
  `restart-randomized-delay`, `restart-max-delay` and `notify-access =
  none` take effect when a service is first loaded.** A first load and a
  reload used two copies of the same setters, and the first-load copy
  lacked these, so they applied only after a reload. There is now one
  copy.
  - **Compat:** a service that sets one of them now gets it from boot.

### Fixed

- A reload kept a service's old `provides` alias resolvable and did not
  register a new one.
- Each reload appended the service's rlimits again.
- A reload of a started service with a health check left the old
  checker running and unreachable after the service stopped, and never
  started the new one. The new checker now takes over at once, and a
  removed health check stops.

### Tests

- `TestBGProcessStopDuringPIDFileWait` now requires the daemon that
  writes its pid file after a stop to be killed, not only the state to
  stay stopped (finit `35c313c2` had that bug; slinit does not).

## [3.19.1] — 2026-11-18

**No product code changed**: CI, `tools/stats` and two functional
cases, as in v3.1.2, v3.1.4 and v3.1.5. The binaries are the same as
v3.19.0's. Cut because v3.19.0's test results did not mean what they
appeared to: its fuzz job failed on a stale matrix and never fuzzed
three packages, and a hardening case had failed on every run since
v3.18.0 while the product was right.

### Tests

- **81-hardening failed on every run since v3.18.0, and the filter was
  right.** The probe judged `protect-clock` by `date -s`'s exit status.
  The functional VM's `date` is Alpine's busybox 1.37, which prints
  "can't set date: Operation not permitted", then the date, and exits 0.
  While `protect-clock` killed the process the exit status was never 0,
  so this stayed hidden until v3.18.0 made the filter refuse with EPERM,
  as systemd's does. The probe now requires the EPERM message and reads
  the clock back. The same run showed `Seccomp: 2` and `protect-hostname`
  refusing, which is what pointed at the probe rather than the filter.
- **113-protect-clock could not fail**: all three branches of its check
  printed OK, including an empty stderr (from the old kill) and any
  message at all. It now requires the EPERM message. Both cases were
  verified in the VM to fail with the clock calls taken out of the
  runner's deny list, and all eight hardening cases (81, 111-116, 152)
  pass with them in.
- **The fuzz job's matrix pointed at `cmd/slinit-hostnamectl` and
  `cmd/slinit-timedatectl`**, whose fuzz targets v3.19.0 moved into
  `pkg/hostname` and `pkg/timedate`, so the job failed with "the matrix
  entry is stale". The same comparison found three packages CI had
  never fuzzed: `pkg/journal` (`FuzzParseSyslog`), `pkg/process`
  (`FuzzMatchFDName`) and `cmd/slinit-immortal-convert`
  (`FuzzParseImmortalYAML`). All five are listed now, and each newly
  listed target ran locally without a finding.
- `tools/stats/fuzzmatrix_test.go` checks the matrix against every
  package holding a `Fuzz` target, in both directions, before a push
  (the job itself sees only stale entries, and only once pushed), as
  `slsamatrix_test.go` does for the release matrix.

## [3.19.0] — 2026-11-18

**A minor: the three systemd settings daemons GNOME talks to and nothing
on a slinit system provided. `slinit-timedated`, `slinit-hostnamed` and
`slinit-localed` serve `org.freedesktop.timedate1`, `hostname1` and
`locale1` with systemd's methods, errors and polkit action ids, so GNOME
Settings' Date & Time, About and Region panels, NetworkManager,
bluetoothd and the login screen's keyboard work against them unchanged;
`slinit-localectl` joins the bus-free `hostnamectl`/`timedatectl`. They
are bus-activated: a distribution has to install the D-Bus policy,
activation and polkit files under `data/` for them to start. One existing
tool changes: `slinit-timedatectl set-timezone` now survives a reboot
(see Changed). PID 1, the control protocol (version 7) and dinit
compatibility are untouched.**

### Added

- `slinit-localed` serves `org.freedesktop.locale1`, which GNOME
  Settings' Region panel sets the system language and the login screen's
  keyboard through, and which GNOME Shell's login screen, mutter and
  gnome-settings-daemon read the keyboard layout from. Nothing on a slinit
  system provided it. It is systemd-localed's interface, writing
  `/etc/locale.conf`, `/etc/vconsole.conf` (keymap and XKB keys, other
  lines kept) and `00-keyboard.conf` with systemd's merge and validation
  rules, plus an active `KEYMAP=` in `/etc/rc.conf`, which the boot
  scripts load. Changes are authorized by polkit with systemd's action
  ids, and worked out again once polkit has answered, so a change made
  meanwhile is not overwritten. Keymap/layout conversion and the
  `LANGUAGE` fallback use systemd's `kbd-model-map` and
  `language-fallback-map` when installed; Sunlight has neither, so no
  conversion is found, as systemd behaves when its map has no row.
- `slinit-localectl`, systemd's `localectl` without a bus: `status`,
  `set-locale`, `set-keymap`, `set-x11-keymap` and the `list-*` commands,
  on the same code as `slinit-localed` (`pkg/locale`).
- `slinit-hostnamed` serves `org.freedesktop.hostname1`, which GNOME
  Settings' About panel, NetworkManager, bluetoothd and GTK use to read
  and change the machine's names, chassis and hardware information.
  Nothing on a slinit system provided it. It is systemd-hostnamed's
  interface (all 13 methods and 31 properties), backed by the same code
  as `slinit-hostnamectl` (now in `pkg/hostname`), with the kernel
  hostname following systemd's order (static, then transient, then
  default) and hostnames validated as systemd validates them. Changes, and
  reading the serial number or product UUID, are authorized by polkit
  with systemd's action ids.
- `slinit-timedated` serves `org.freedesktop.timedate1`, the interface
  GNOME Settings' Date & Time panel and gnome-settings-daemon's automatic
  time zone use. Nothing on a slinit system provided it, so the panel
  could not change the time zone, the clock or network time. It is
  systemd-timedated's interface, backed by the same code as
  `slinit-timedatectl` (now in `pkg/timedate`), and every change is
  authorized by polkit with systemd's action ids; when polkitd is not
  running only root is allowed. Setting the time zone also rewrites an
  active `TIMEZONE=` in `/etc/rc.conf`, which the boot scripts would
  otherwise re-apply at the next boot. It is started by D-Bus activation;
  the D-Bus policy, the activation file and the polkit policy are under
  `data/`.

### Changed

- `slinit-timedatectl set-timezone` also rewrites an uncommented
  `TIMEZONE=` in `/etc/rc.conf`. slinit-services' boot script re-points
  `/etc/localtime` from that line on every boot, so a zone set with
  `timedatectl` used to last only until the next reboot. It now shares
  `pkg/timedate` with `slinit-timedated`, which must keep the two in
  step for GNOME's panel. An rc.conf without an active `TIMEZONE=` is
  not touched.
  - **Compat:** a setup that relied on rc.conf winning at boot (setting a
    temporary zone with `timedatectl` and expecting the reboot to undo
    it) now keeps the new zone; set it back explicitly instead.

## [3.18.0] — 2026-11-18

**A minor, from a pass over systemd up to 4bd7f6d336. io_uring requests
are now filtered like the system calls they stand for (Linux 7.0+), with
a new `io-uring-filter` directive; the `restrict-*`/`protect-*` filters
refuse a call with an error, as systemd's do, instead of killing the
process, which under `restrict-namespaces` killed every threaded program;
`restrict-suidsgid` now covers creating SUID files, not only chmod; and
`slinit-logind` lets the user of the active local session power off.
Services no longer inherit slinit's console. The control protocol stays
at version 7; dinit compatibility is unchanged.**

### Added

- `io-uring-filter`, systemd's `IOUringFilter=`: an allow or deny list of
  io_uring operations by name (`read`, `openat`, `socket`, ...), with
  systemd's rules for merging assignments. A refused request fails with
  `EACCES`; an allow list also refuses operations of a newer kernel that
  slinit does not know of. Where the kernel cannot filter io_uring
  (before Linux 7.0), `io_uring_setup` fails with `ENOSYS` instead, so
  programs fall back to plain system calls. An unknown operation name is
  an error, not ignored with a warning as in systemd, since in a deny
  list it would leave that operation allowed. `.service` units with
  `IOUringFilter=` load with it.
- `slinit-logind` lets the user of the active local session power off,
  reboot and sleep the machine, as polkit's default for
  `org.freedesktop.login1` does, so a desktop's power menu and a login
  screen's power button work without root. "Active local" is judged on the
  calling process's own session: it must be the caller's, have a seat, not
  be remote, and be the foreground session of its seat, with the foreground
  VT known; anything that cannot be established is refused. `Halt` stays
  root's (polkit asks for an administrator even in the active session), and
  a block inhibitor still refuses a user. Each such call by a user is
  logged with its uid. The `Can*` queries follow the same rule.
  Distributions shipping a D-Bus policy that admits only root to these
  methods need to let other users send them for this to take effect.

### Changed

- The `restrict-*`, `protect-*` and `lock-personality` hardening filters
  now refuse a call the way systemd's do: it fails with `EPERM`
  (`EAFNOSUPPORT` from `restrict-address-families`, `ENOSYS` for `clone3`
  and `openat2`, so the caller falls back to a call the filter can check)
  and the process carries on. They used to kill it with `SIGSYS`, which
  took down any program that probes and copes. Under
  `restrict-namespaces` that was every threaded program, since glibc's
  `pthread_create` tries `clone3` first: a Python service starting a
  thread was killed, and now runs. A syscall made through a foreign ABI is
  still killed. `restrict-address-families` no longer filters
  `socketpair`, which systemd leaves alone too: it only makes connected
  `AF_UNIX` pairs, so a service allowed only `AF_INET` was killed by its
  own internal plumbing.

### Security

- An io_uring request does the work of a system call without making one,
  so `system-call-filter`, `restrict-address-families` and
  `restrict-suidsgid` could be bypassed through a ring: under
  `restrict-address-families = AF_UNIX` a service created an `AF_INET`
  socket with `IORING_OP_SOCKET`, and under `restrict-suidsgid` a 04755
  file with `IORING_OP_OPENAT`. On Linux 7.0 and later, which can attach
  BPF filters to io_uring operations, slinit-runner now registers them as
  systemd v263 does: an operation standing for a refused system call is
  refused, socket requests are held to the allowed address families, and
  open requests may not create SUID/SGID files. Refused requests fail with
  `EACCES`. The filters are registered before the system call filter, which
  may refuse `io_uring_register()` itself. Older kernels cannot filter
  io_uring, and the path stays open there, as under systemd.
- `restrict-suidsgid` covered only the chmod family, while its man page
  claimed that was systemd's scope; a service could still create a
  set-user-ID file with `open(O_CREAT, 04755)`. It now covers what
  systemd's `RestrictSUIDSGID=` covers: `fchmodat2`, and creating with
  such a mode through `open`, `openat`, `creat`, `mkdir`, `mkdirat`,
  `mknod` and `mknodat` (with `O_TMPFILE` as well as `O_CREAT`), with
  `openat2` refused by `ENOSYS`.
- `restrict-namespaces` let `setns` with an nstype of 0 through, which
  joins whatever namespace the descriptor names. It is refused now, as
  under systemd.
- `restrict-realtime` refused three named realtime policies and allowed
  any other; it now allows only `SCHED_OTHER`, `SCHED_BATCH` and
  `SCHED_IDLE`, as systemd does, so a policy number it does not know is
  refused too. `protect-kernel-tunables` also refuses `_sysctl`, as
  systemd's does.
- Every service inherited an open descriptor on slinit's console. The
  catch-all logger saved the console with a plain `dup(2)`, which is not
  close-on-exec, and Go's `os/exec` closes nothing it was not given, so in
  PID 1 any service, however unprivileged, held a writable `/dev/console`.
  Measured in container mode: a service found fd 3 open on slinit's
  original stdout. The console is now duplicated close-on-exec. The
  autofs control descriptor, the loopback set-up socket and both watchdog
  descriptors are opened close-on-exec as well. Found while porting
  systemd's tree-wide close-on-exec sweep.
- `--log-file` and the catch-all log are no longer created through a
  dangling symlink: if the path is a symlink whose target does not exist,
  opening fails with `ELOOP` instead of creating the target wherever it
  points, as systemd now refuses for `StandardOutput=file:` and the other
  files it creates. A symlink to an existing file is still followed.
  Service log files were already opened with `O_NOFOLLOW`.

### Fixed

- A systemd `.service` unit, loaded directly or converted, lost seven
  hardening settings slinit implements: `RestrictSUIDSGID=`,
  `SystemCallArchitectures=` and `SystemCallErrorNumber=` were dropped
  with a "no slinit equivalent" note, and `ProtectKernelLogs=`,
  `ProtectHostname=` and `SystemCallLog=` with a "not recognised"
  warning, so the service ran without them. They are translated now.
  `system-call-error-number` accepts every errno name, as systemd's
  `SystemCallErrorNumber=` does, instead of five, so a unit asking for
  `EAFNOSUPPORT` loads. `ProtectHostname=private` still warns: slinit's
  `protect-hostname` refuses the calls but has no private UTS namespace.
- `slinit-logind`'s `CanPowerOff`, `CanReboot`, `CanHalt`, `CanSuspend`,
  `CanHibernate`, `CanHybridSleep`, `CanSuspendThenHibernate` and
  `CanSleep` answered "yes" to every caller whenever the machine could do
  the action, while the action itself is root's alone. A desktop therefore
  showed an ordinary user a Power Off button that answered `AccessDenied`.
  They now answer for the caller, as systemd-logind does without polkit:
  "no" to a caller the action would refuse, "yes" only where it would be
  allowed, and still "na" for everyone when the machine cannot do it. The
  actions and their queries share one rule, so they cannot disagree. The
  D-Bus signatures are unchanged.

### Documentation

- `restart-delay-step` was described in the feature list as an
  exponential backoff step; it is linear, as its man page says.
  `doc/features.md` is regenerated from the source, which also restores
  `start-when-idle`'s provenance to the source it had only in the
  generated file.

### Tests

- Eight new transition scenarios exercise requests that arrive while a
  service is STARTING or STOPPING. Checked against seven injected
  state-machine defects, they catch six, three of which no case ported
  from dinit notices.

## [3.17.2] — 2026-11-18

**A patch: an already-exited process no longer logs an error when its stop
signals it, and the README now records that `slinitctl` can control a
`dinit` daemon. No protocol change; the control protocol stays at version 7.**

### Fixed

- Stopping a service whose process had already exited on its own — a pipe
  consumer whose writers just stopped, so its read loop ended, for one —
  logged `failed to signal process: no such process` at ERROR level, because
  the stop signal returned `ESRCH`. An already-gone process is the outcome a
  stop wants, so it is logged at info level now ("already exited before the
  stop signal"), matching the group-kill path that has always treated an
  empty group's `ESRCH` as benign. Every other signal failure is still an
  error. Affects `process` and `bgprocess` services.

### Documentation

- The README now records, in the upstream table and the `slinitctl` section,
  that `slinitctl` can control a live `dinit` daemon over dinit's own control
  protocol — a v3.17.0 capability that until now only `slinitctl(8)` noted.

## [3.17.1] — 2026-11-17

**A patch: a test-only fix so the suite is green on a runner whose `sleep` is
a symlink, as the GitHub ubuntu runner's is. No shipped code changes; the
control protocol stays at version 7.**

### Fixed

- The `slinit-start-stop-daemon` E2E tests matched a spawned daemon by
  `/proc/<pid>/exe`, comparing it to the path `exec.LookPath` returns. The two
  differ when `sleep` in `PATH` is a symlink — the kernel names the target it
  was exec'd from, `LookPath` the link — so on the CI runner the match never
  succeeded and the cases failed deterministically at their timeout. They
  resolve the path with `filepath.EvalSymlinks` now, so the expected path and
  the one `/proc/<pid>/exe` reports agree. Test-only; the runtime is unchanged.

## [3.17.0] — 2026-11-17

**A minor: `slinitctl` can now control a `dinit` daemon, over dinit's own
control protocol. Additive — slinit's own daemon and wire format do not
change, and the control protocol stays at version 7.**

### Added

- `slinitctl` recognises a dinit daemon at connection time and speaks dinit's
  wire format for the commands the two share — dinit numbers its control
  commands as slinit does but frames them differently, so without this they
  could not talk to each other at all. The whole of dinit's command set works
  and interoperates both ways: `list`, `status`, `start`, `stop`, `wake`,
  `release`, `restart`, `unpin`, `unload`, `reload`, `enable`, `disable`
  (including the `waits-for.d` symlink on disk, as `dinitctl` does), `trigger`,
  `untrigger`, `signal`, `catlog`, `add-dep`, `rm-dep`, `setenv-global`,
  `getallenv-global`, `shutdown`, and the service-directory and load-mechanism
  queries. Commands that are slinit's own (`boot-time`, `pause`, `show`,
  profiles, the journal commands, and the rest) report that a dinit daemon
  does not support them, and the per-service environment, which dinit has no
  concept of, is refused in favour of the `-global` forms. New package
  `pkg/dinitwire` is dinit's protocol as a client, tested against a real dinit.

## [3.16.2] — 2026-11-15

**A patch: a test-only flake fix. No shipped code changes — nothing but
`_test.go` is touched — and the control protocol stays at version 7.**

### Fixed

- The `slinit-start-stop-daemon` E2E tests (`TestE2EStartAlreadyRunning`,
  `TestE2EStartBackgroundStop`) slept a fixed 100 ms for a spawned daemon to
  reach its `exec` before reading `/proc/PID/exe`. `Start()`/`spawn()` return
  after the fork but before the exec, so under the full suite's parallel load
  the symlink still named the test binary, the match found "no matching
  process", and a case that should detect an already-running daemon started a
  second one and ran ~120 s. They now poll the symlink until it is the daemon
  binary. Test-only; the runtime is unchanged.

## [3.16.1] — 2026-11-15

**A patch: on a serial console the getty's `login:` banner no longer lands on
the tail of slinit's last `[ OK ]` boot line. Nothing behavioural changes and
the control protocol stays at version 7.**

### Fixed

- On a serial console (`console=ttyS0`, where `/dev/console` and the getty's
  tty are the same device) slinit's final `[ OK ]` status line and agetty's
  `login:` banner shared one row, leaving a stray truncated `[ OK` above the
  prompt. slinit now writes a blank line at end of boot — the boot-side
  companion of the clear-line it already emits before the first `[STOPPD]` at
  shutdown — so the banner starts on its own row. It is a plain newline, not a
  clear-line, so a banner the getty has already printed is never wiped.
- Functional case 207 (`journalctl --namespace`) waited a fixed interval for
  journald's pid-file, which a loaded host does not always meet; it now polls
  until journald is ready and kills the daemon it started, not just its
  pid-file.

## [3.16.0] — 2026-11-13

**A minor aligning `slinit-logind`'s session creation with systemd-logind v258,
for `pam_slinit.so`: `CreateSessionWithPIDFD`, a placeholder session fd, seat and
VT from the tty, and `SessionBusy` for a nested session or an occupied VT.** Check
before upgrading if something calls `CreateSession` from inside a session and
expects the old session back with `existing = true` (it now gets `SessionBusy`,
which `pam_systemd`, `pam_elogind` and `pam_slinit.so` read as nothing to open),
or relies on two non-greeter sessions on one VT. The control protocol does not
change.

### Added

- `slinit-logind` implements `CreateSessionWithPIDFD`, with systemd's
  signature: the session leader is given as a pidfd, so a reused pid cannot
  make another process the leader. `pam_systemd` prefers it, and so will
  `pam_slinit.so`.

### Changed

- The file descriptor `CreateSession` returns is a placeholder eventfd, as in
  systemd since v258. It was the read end of a FIFO that nothing watched, and
  the wrong end for the pre-v258 contract besides. A session ends when its
  leader exits or on `ReleaseSession`, as it already did; no FIFO files are
  created under `/run/slinit-logind/sessions` any more.
- `CreateSession` places a session whose tty is a virtual console (`tty1`) or
  `console` on `seat0` and reads its VT number from the tty, as systemd-logind
  does. PAM modules send the tty and leave seat and VT empty, so a console
  login had no seat: never active, and invisible to a "local active session"
  rule. A seat other than `seat0` with a virtual console, or a VT number that
  contradicts the tty, is refused with `InvalidArgs`.
- `CreateSession` refuses with `org.freedesktop.login1.SessionBusy`, as
  systemd-logind does, when the leader already leads or sits inside a session
  (`su` or `sudo` run from a session), and when a non-greeter session already
  holds the requested VT on `seat0`. It used to return the leader's session
  with `existing = true`, and created a second session on a held VT or inside
  another session, which could then be counted active and local: what a polkit
  `allow_active` rule hands privileges to. A greeter may still share a VT, so a
  display manager can hand its VT over to the user session.

## [3.15.0] — 2026-11-12

**A minor: a `cron-command`'s output reaches the journal, stopping a service
during a cron run no longer freezes PID 1, `slinit-logind` checks who calls, and
services with a cgroup start faster.** Check before upgrading if a cron command
writes to stdout expecting nobody to read it (it now fills the journal), or if a
non-root program calls `Inhibit`, `SetUserLinger` or a power call through a D-Bus
policy that allows it (it now gets `AccessDenied`; the shipped policy already
refused them). The control protocol does not change.

### Changed

- The output of a `cron-command` goes to the journal of its service instead of
  `/dev/null`, one event per line of stdout and stderr, at the level a `<N>` or
  `ERROR:` prefix gives it. Every run ends with one event saying how it ended:
  `SLINIT_CRON_RESULT` is `success`, `exit-code` (with `SLINIT_EXIT_STATUS`),
  `error` or `stopped`. Before, a nightly job left no record, and its failure
  line never reached the journal. One run sends at most 10000 lines; the rest
  is read and counted. A command that wrote to stdout expecting nobody to read
  it now fills the journal: redirect it in the command.

- `slinit-logind` checks who calls. It checked nobody: `PowerOff`, `KillUser`,
  `TerminateSession` and the rest ran for whoever the D-Bus policy let through.
  The rules are systemd-logind's without polkit: root, or the user the call is
  about (the session's owner, the uid being killed); the device calls belong to
  the bus name that took control. Check before upgrading if a non-root program
  calls `Inhibit`, `SetUserLinger` or a power call through a policy that allows
  it: it now gets `AccessDenied`. The shipped policy already refused them, so
  with it nothing changes. slinit-logind(8) lists every call.

### Fixed

- Stopping a service while its `cron-command` ran froze PID 1 until the run
  ended, up to a minute and ten seconds: the wait happened under the lock every
  request needs, so `slinitctl` answered nothing. The service still stays in
  `STOPPING` until the run ends, so a shutdown still lets a nightly job finish,
  but everything else goes on. Starting the task again while a stopped run
  finishes no longer waits either.
- A service with `memory-pressure-watch` (or the cpu or io variants) took about
  6ms longer to start and 10ms longer to stop than without, measured on a 12-CPU
  VM. The start cost was not the watch at all: every service with a cgroup was
  moved into the cgroup it had been cloned into, a no-op the kernel can still
  charge an RCU grace period for. The stop cost is the kernel's teardown of the
  trigger, which `rmdir` of the cgroup waits for; the trigger is now closed when
  the stop begins, so a service that takes longer than that to exit no longer
  pays for it.
- A `slinit` that was not PID 1 but could read `/dev/kmsg` (root with `-u` or
  `-m`, a privileged container) hung on exit after "Control socket stopped",
  until the kernel next logged something.

## [3.14.1] — 2026-11-09

**A patch with four fixes the acceptance suite found on a real system: a dangling
`waits-for.d` entry no longer stops the boot, `read-write-paths` is writable under
`protect-system = strict`, `slinitctl restart` keeps the file-descriptor store, and
`--dinit-compat disable` removes the right link.** Upgrade if you enable services, as
removing an enabled service's file could leave the machine unable to boot. Nothing
that worked changes.

### Fixed

- A dangling entry in a `waits-for.d` directory stopped the service holding it from
  loading, and with `boot` that meant no boot, for having removed one service's
  file. It is now ignored with a warning, as in dinit. A syntax error in the
  entry's file, or a dependency missing further down, is still an error.
- `slinitctl --dinit-compat disable` removed the symlink from `waits-for.d/` beside
  the source's file, not from the directory the source declares, so on a system
  whose `boot` says `waits-for.d: boot.d` the link stayed behind.
- `read-write-paths` and `bind-paths` stayed read-only under `protect-system =
  strict`, as a bind inherits the flags of the mount it comes from. They keep
  `nosuid`, `nodev` and `noexec` if the mount had them.
- `slinitctl restart` cleared the file-descriptor store, which is documented to
  survive a restart. Dependents are treated as before.

## [3.14.0] — 2026-11-09

**A minor aligning `enable`, `disable` and `failure-conditions` with dinit 0.23.0,
compared against a real one.** `enable` and `disable` wait for the outcome and work
through the dependency edge alone. Check before upgrading if a script relies on
`disable` stopping a service something else holds or that was started by hand
(use `slinitctl stop`), on `enable` returning at once (`--no-wait`), on `enable`
starting a service whose source is down, or on the reason `terminated` after a
failed smooth recovery. The control protocol does not change.

### Changed

- `restart = on-failure` now restarts a service stopped by a failing hard
  dependency, if the service names `failure-conditions = dependency-fails`, and
  for any type, `internal` included. It used to report `dependency-failed` and
  stay down. dinit 0.23.0 does this for every service; here the default does not
  change, so a service without that token behaves as before. A dependency that
  has used up its `restart-limit-count` refuses the restart, so one that dies
  as soon as it starts cannot loop. Remove the token to keep the old result.
- A failed smooth recovery stops the service with the reason `failed`, as in
  dinit 0.23.0, where it was `terminated`. `is-failed` and `failure-action` read
  it as a failure whatever exit status the replaced process had left, and
  `restart = on-failure` restarts it. A script matching the reason text sees a
  different word.
- `slinitctl enable` waits for the service to start and fails if it does not;
  `slinitctl disable` waits for it to stop. As `start` and `stop` have since
  3.11.0, and as dinitctl does. Both used to return at once, so `enable foo && ...`
  reported success for a service that then failed. `--no-wait` keeps the old
  timing. A service that never finishes starting, such as a `triggered` one, needs
  `--no-wait` or `--timeout`, as with `start`.
- `enable` and `disable` now work through the edge alone, as in dinit, measured
  against 0.23.0. `enable` no longer counts as an explicit start. It starts nothing
  when the source service is not up, or when the edge is already there, so
  enabling what was stopped on purpose leaves it stopped; `enable` of something
  already enabled still exits 0 here, where dinitctl exits 1. `disable` only removes
  the edge: it no longer ends a start asked for with `slinitctl start`, or takes
  down what depends on the service, leaving those up with a note and exit 0. Use
  `slinitctl stop` for the old result.
- `slinitctl start` of a service already up now takes effect, as in dinit, where
  it only answered "already started". The service then stays up after what brought
  it up is gone, until `slinitctl stop`. `--pin start` of such a service now pins
  it; the pin was silently lost.

## [3.13.0] — 2026-11-08

**A minor about cron tasks: they work on `type = internal`, a calendar run is no
longer killed after a minute, and a restart or reload no longer breaks them.**
Upgrade if you use `cron-*`: a service restarted on an older version stops running
its task until the next boot, and a nightly update can be killed part way
through. Check before upgrading if you rely on the old limit of a minute (wrap the
command in `timeout`), or have `cron-*` on an internal service, which used to be
ignored and will now run. The control protocol does not change.

### Added

- `cron-*` on `type = internal` (since 3.13.0): a periodic job with nothing to
  supervise between runs no longer needs a placeholder such as `sleep infinity`.

### Changed

- A `cron-calendar` run has no time limit. It used to be killed after a minute,
  which could stop a nightly system update part way through. Wrap the command in
  `timeout` for a limit. `cron-interval` keeps its limit of one period.
- A cron run that has to end gets SIGTERM with its process group, then SIGKILL
  after 10 s, where only the direct child got SIGKILL at once. A service stopping
  lets a run finish for up to a minute, under `cron-interval` too, where that
  wait could last a whole period.
- `cron-*` on `type = internal` used to be ignored. A description that had them
  will now run them; remove them to keep the old result.

### Fixed

- After a service was stopped and started again, as `slinitctl restart` does, its
  cron task never ran again until the next boot.
- `slinitctl reload` of a running service with a cron task left the old task
  running with nothing able to stop it, beside the new one. A reload of a file
  without a task now removes it.

## [3.12.2] — 2026-11-08

**A patch with one fix: a crash no longer loses the journal of that boot.**
Upgrade if you run `slinit-journald`. It now does what `-fsync-every` always said,
so it syncs more often than it did under the binary format; nothing else changes.

### Fixed

- `slinit-journald` lost the journal of a crashed boot. In the binary format,
  the default, `-fsync-every` was ignored, so nothing reached the disk until the
  kernel wrote it back on its own: a reset less than about 30 s after boot lost
  that whole boot. It now syncs every N events. In either format the last few
  events of a quiet system also waited for the count, so they now reach the disk
  within a second, and an idle system still writes nothing.

## [3.12.1] — 2026-11-08

**A patch with one fix: `slinitctl` no longer keeps warning about a description
after a reload has applied it.** Upgrade if you reload running services. Nothing
else changes.

### Fixed

- `slinitctl` kept warning that a description "has changed since it was loaded"
  after a reload had applied it, on every later start and restart until the
  next boot, so the warning could not be cleared. A reload that fails keeps the
  warning, as the running service still differs from the file. A reload that
  changed a service's type had the opposite fault: it turned the warning off
  for that service, and lost the record of its directory.

## [3.12.0] — 2026-11-08

**A minor with two changes in behaviour: a hardware watchdog whose driver loads
after slinit starts is now armed, and `shutdown -h` powers off.** Check before
upgrading if a machine with such a driver should not reset itself when PID 1
hangs (`--no-watchdog`), if `slinit-watchdogd` shares the device with slinit, or
if a script means halt by `shutdown -h` (`-H`). The control protocol and the
service format do not change.

### Changed

- **A hardware watchdog whose driver loads after slinit starts is now armed.**
  slinit looked once, ahead of anything that loads modules, so such a machine
  ran without one until a soft reboot, when the module was already there. PID 1
  of a system now keeps looking every 500 ms until 30 s after boot is ready.
  A machine in that position will now reset itself if PID 1 hangs, which is
  what the feeder is for; `--no-watchdog` keeps the old result. A
  `slinit-watchdogd` on the same device may now lose the race for it, as the
  device has one owner: give it its own, or pass `--no-watchdog`. A
  `--watchdog-device` path is still tried once, so a missing one still turns
  the feeder off, and containers still look once.
- `shutdown -h` powers off, as in shutdown(8), where it used to halt. It keeps
  a halt asked for before it, as in `shutdown -H -h`. Use `-H` to halt. Only the
  name `shutdown` changes: `slinit-shutdown -h` and `halt -h` still halt.

## [3.11.3] — 2026-11-08

**A patch with four fixes: the power button works with acpid, shutting down no
longer waits 3 s for nothing, a getty starts after what is queued beside it, and
a calendar task logs its next run.** Upgrade if you run acpid or script
`shutdown ... now`. Nothing that used to work changes. Note that `shutdown -h`
halts, as `-h` always has here, where systemd's powers off; use `-P` on a machine
that should lose power.

### Fixed

- `shutdown -h now` and `shutdown -P now` were refused as an unrecognized
  option, so they did nothing, nor did acpid's handler on the power button,
  which calls the latter. The `shutdown` name of slinit-shutdown now takes
  shutdown(8)'s `-P`, `-H` and a time meaning now (`now`, `+0`, `0`), then an
  optional message, which is ignored. A later time is refused, not taken for
  now.
- `start-when-idle` started its service ahead of one queued behind the same
  dependency, whose status line then landed on the login prompt: it counted a
  service as waiting for its dependencies after they had all started.
- Reboot, poweroff and soft reboot always waited the whole kill grace period
  (3 s) after signalling the remaining processes, with or without anything
  left to wait for. The grace is now a limit: it ends when `/proc` shows no
  process left, kernel threads and zombies aside. A process that ignores
  SIGTERM still gets all of it, then SIGKILL.
- A `cron-calendar` task logged `interval=0s` when it started, which read as a
  task in a tight loop. It now logs its next run.

## [3.11.2] — 2026-11-08

**A patch with one fix: the login name no longer comes out twice at the first
login on the console.** Upgrade if no service of yours is `runs-on-console`,
which is what used to hide this; `slinit-services` gave that up in its
20261108 package. Nothing else changes: the debugger still restores the
console when nothing else has taken it.

### Fixed

- The login name came out twice at the first login on the console, as
  `login: user` and `user` on the next line, when no service on the console
  stopped the boot debugger first. The debugger stops when boot reaches
  STARTED, and boot waits for getty, so agetty was already reading; putting
  back the mode it had saved turned echo on under agetty. It now restores only
  if the terminal is still in the raw mode it set.

## [3.11.1] — 2026-11-08

**A patch with two console fixes.** What a terminal shows is now what 3.10.1
said it would be, and nothing changes where the console is a pipe. Upgrade if
you log in on the console as PID 1 with `sudo su`: v3.10.1's fix for the
staircase never reached a real console, and its entry says otherwise. Both
fixes change only what reaches the screen; the catch-all log file is as it was.

### Fixed

- Shutdown status lines still staircased on the console after `sudo su` and
  `reboot`, on a real PID 1. v3.10.1's fix ended them with "\r\n", but as PID 1
  they pass through the catch-all logger, whose scanner strips the "\r" and
  which wrote them on with a bare "\n"; the fix's tests stopped at the logger.
  The catch-all now ends every line with "\r\n" on a terminal, a child's
  output included, and with "\n" on a pipe. Measured on PID 1 with the console
  `-opost`, captured from a serial file: three bare newlines in the shutdown
  list before, none after.
- The last `[ OK ]` lines of the boot were missing from the console, the
  service whose start completed the boot among them. Muting the console at
  boot-ready overtook what was still in the catch-all's pipe; it now goes
  through the pipe, in order.

## [3.11.0] — 2026-11-08

**A minor, for one change a setup could notice: `slinitctl stop` and
`restart` now wait for the outcome.** It is under *Changed* with a compat
note, which STABILITY.md reserves for a minor, and `--no-wait` keeps the old
behaviour. The rest is one new directive and fixes.

Upgrade if a script relies on `slinitctl restart foo && ...`: until now that
went on with exit 0 even when foo failed to come back up. Before upgrading,
look for a script run by a service that stops or restarts that same service:
it needs `--no-wait`, or it waits for its own end. The login prompt no longer
being printed over by services still starting takes `start-when-idle = yes`
on the getty service.

### Changed

- `slinitctl stop` and `restart` wait for the outcome, as `start` has since
  v2.3.5 and as `dinitctl` does. `stop` said "stopped" with the service still
  STOPPING, and `restart` said "restarted", exit 0, when its start half had
  failed, so `slinitctl restart foo && ...` went on regardless. They now
  return when the service has stopped or come back up, and exit non-zero if
  a stop was cancelled or the restart's start failed. *Compatibility:* both
  can now block for a service's whole `stop-timeout`, and a script run by a
  service that stops or restarts that same service would wait for its own
  end: such a script, and any caller that relied on returning at once, needs
  `--no-wait`, which they accepted and ignored until now and which keeps the
  old behaviour.

### Added

- `start-when-idle = yes`, systemd's `Type=idle`: hold a `type = process`
  service back until no other service is busy starting, for at most five
  seconds, so a login prompt is not printed over by a service still coming
  up. The systemd converter maps `Type=idle` to it, in place of the note
  that slinit had no such wait.

### Fixed

- A stop during `start-delay` waited for the timer, launched the process and
  only then stopped it, though the manual says it never launches. It now
  cancels the timer and the service stops at once.
- Performance suite: 740, 770, 860 and 870 ran a bare `start` on a service
  that stays STARTED, so 29 of 30 iterations timed the "already started"
  reply, and the socket, PSI and cgroup costs they are named for were never
  measured. 770, 860 and 870 also used a `type` or a cgroup path on which
  their directive had no effect. They now time start + stop on a real process
  (`Cycle_Start_Stop_scripted`, `CtlStartStop_*`, renamed since the figures
  are not comparable). 730 and the cycles with a stop go up with this
  release, for the reason above, which is not a regression. The first real
  figure for the PSI watcher is about 11 ms against 2.3 ms without it. The
  calls to `slinitctl load`, a command that does not exist, are gone.

## [3.10.1] — 2026-11-05

**A patch with one fix: console status lines no longer form a staircase
when sudo has the console in raw mode.** What a terminal shows is now
right whatever its settings, and is unchanged where it was right
before. The bytes differ only on a terminal: a line now ends "\r\n"
where it ended "\n", so a serial log captured with ONLCR on carries
"\r\r\n", the same as systemd's status lines. Nothing in a setup can
have relied on the staircase, so it is a patch.

Upgrading from 3.10.0 needs no configuration change.

### Fixed

- **Console status lines could form a staircase.** slinit ended them
  with a bare "\n" and relied on the tty turning it into "\r\n", which
  it does only while OPOST and ONLCR are set. sudo clears OPOST on the
  user's terminal while its command runs (`use_pty`, the default since
  sudo 1.9.14), so after `sudo su` and `reboot` on the console each
  `[STOPPD]` line began where the one above it ended, until sudo itself
  was stopped. Lines written to a terminal now end with "\r\n", as systemd's
  do; a console that is a pipe (a container's log stream) still gets
  "\n".

## [3.10.0] — 2026-11-03

**A minor, for two changes a setup could notice: seccomp groups are now
systemd's, and an allowlist admits `@default`.** Both are under *Changed*
with compat notes, which STABILITY.md reserves for a minor. The rest are
fixes, two of them serious.

Upgrade from 3.9.0 if you use `protect-proc` or `proc-subset`: before
this release they changed the whole system's `/proc`, not the
service's, and `htop`, `free` and `uptime` failed until reboot. Upgrade
too if you use `system-call-filter` with an allowlist: one narrower than
`@system-service` killed slinit-runner before the service ran. And
review any denylist built on `~@privileged`, which now denies less, as
it does under systemd.

These came out of loading every unit systemd ships through slinit's
direct loader. All 147 that are not templates now load.

### Changed

- **`system-call-filter` groups are now systemd's.** slinit kept twelve
  groups of its own, written by hand, and their members had drifted
  from systemd's: `@system-service` allowed 207 syscalls where systemd
  allows 313, so a unit ported from systemd could be killed by a call
  systemd lets through. The groups are now generated from systemd's
  `seccomp-util.c` by `tools/seccompgroups`, and all 30 exist
  (`@resources`, `@module`, `@basic-io`, `@cpu-emulation`, `@default`
  and the rest were refused before). **Compat:** a filter that names a
  group now gets systemd's members. Most groups grow; `@privileged`
  shrinks from 52 to 38, because systemd keeps `ptrace`, `mount`,
  `unshare`, `setns`, `setgid` and `setrlimit` in `@debug`, `@mount`,
  `@setuid` and `@resources` instead — so `~@privileged` alone now denies
  less, and a denylist meant to cover those should name those groups,
  as it would under systemd. No service slinit ships uses a group.
- **An allowlist always admits `@default`** — `execve`, `exit`, the time
  and sleep calls — as systemd's does. **Compat:** an allowlist now
  permits those calls without naming them.

### Fixed

- **`protect-proc` / `proc-subset` changed the whole system's `/proc`.**
  slinit-runner remounted the `/proc` it found in the service's mount
  namespace, but procfs options belong to the superblock, which that
  namespace shares with the host — so after one such service the host's
  `/proc` had `hidepid=invisible,subset=pid` too: `/proc/meminfo`,
  `/proc/stat` and `/proc/uptime` were gone, and `htop`, `free` and
  `uptime` failed until reboot. Seen on a test VM after the perf suite's
  heavy-directive case. The runner now mounts a new procfs instance for
  the service, as systemd does; the host's `/proc` is not touched. On
  newer kernels the remount was refused outright (EINVAL on `subset=`),
  so these settings now also work there. Functional case 153 now checks
  the host's `/proc` after the service runs, which it never did; the SSH
  perf case 800 and acceptance case 46, which hit the bug on every run,
  now report it and repair the target's `/proc` with a fresh instance,
  so a run against an older slinit no longer leaves it broken until
  reboot. A perf case that finds a defect in the target no longer
  aborts the suite: it goes on, and fails at the end.
- **An allowlist without `rt_sigaction` killed slinit-runner before the
  service ran.** The runner installed the service's filter before its
  own remaining setup — the SIGPIPE handler, bucket B's `prctl`, the
  hardening filters' `seccomp()` calls, the credential drop — so the
  filter applied to the runner too, and only a list as wide as
  `@system-service` survived it. The filter is now installed last,
  right before the service's `execve`, as systemd does. A list such as
  `@basic-io @file-system` died with SIGSYS before; it runs now.
- **93 x86_64 syscalls were unknown** — `flock`, the `*xattr` family,
  `io_uring_*`, `utimensat`, `open_by_handle_at`, `quotactl_fd` among
  them — so a filter naming one was refused. The table is generated from
  `golang.org/x/sys/unix` and holds all 380.
- **systemd time spans in `TimeoutStopSec=` / `TimeoutSec=` /
  `RestartSec=`** were copied through: `TimeoutStopSec=6min` made a unit
  fail to load, and `500ms` became `500m`. They are translated as
  systemd's `parse_time` reads them (`1min 30s`, `infinity`).
- **An empty `Delegate=` made a unit fail to load.** In systemd it turns
  delegation on with no controllers, which slinit cannot express; the
  unit now loads undelegated, with a warning, rather than being refused
  or handed every controller.
- **`UMask=` up to `07777`**, which systemd accepts, made a unit fail to
  load; the `0777` bits umask(2) uses are kept.

Every unit systemd ships that is not a template now loads (147 of 147;
before, 7 failed), and so does every non-template unit installed on a
systemd host used for the check (367; before, 18 failed).
`TestSystemdShippedUnitsLoad` checks the systemd tree when it sits
beside slinit. Template units (`foo@.service`) are not yet
supported by the direct loader.

## [3.9.0] — 2026-11-03

**A minor for one new directive, `rlimit-memlock`, with one fix that
came out of mapping it: systemd units with `Limit*=infinity` now load.**
A new directive is new configuration, so this cannot be a patch;
nothing else changes behaviour that worked before. The fix only turns a
unit slinit refused to load into one it loads, which no setup can have
relied on.

Upgrading from 3.8.0 needs no configuration change. Coming from 3.7.1
or older, read 3.8.0's notes first: it changed what `slinitctl
is-failed` reports for a service stopped on request.

### Added

- **`rlimit-memlock`** — `RLIMIT_MEMLOCK` on its own, as `soft[:hard]`
  or `unlimited` like the other limits. The limit was only reachable
  through `mlockall`, which raises it to unlimited and also locks the
  whole process; a service that needs room to lock memory itself — a
  DPDK application mapping its buffers for DMA through VFIO, run as a
  non-root user — had no way to ask for just that. With both set,
  `rlimit-memlock` wins: slinit-runner gets a new `--keep-memlock` flag
  and leaves the limit as configured. A systemd unit's `LimitMEMLOCK=`
  now maps to it.

### Fixed

- **A systemd unit with `Limit*=infinity` could not be loaded.**
  `LimitNOFILE=infinity`, one of the most common lines in a unit, was
  copied through unchanged, and slinit's own word for it is
  `unlimited`; the unit failed to load, and the converter wrote a file
  slinit rejected. `infinity` is now translated, and so are systemd's
  base-1024 size suffixes (`LimitCORE=64M`) on the size limits — CORE,
  DATA, AS and MEMLOCK — as systemd's own `rlimit_parse_size` reads them.

## [3.8.0] — 2026-11-03

**A minor: one new directive, and one change to what `is-failed`
reports.** `failure-conditions` says when a service that had started
counts as failed rather than merely stopped, and is new configuration,
so this cannot be a patch. Without it nothing behaves differently — the
default is exactly the rule each part of slinit already applied.

The one change a setup could notice is `slinitctl is-failed`: it used to
call every service stopped on request FAILED, and no longer does. A
script could have relied on that, which STABILITY.md reserves for a
minor; it is under *Changed* with a compat note.

Upgrading from 3.7.1 needs no configuration change.

### Added

- **`failure-conditions`** — when a service that had started counts as
  failed rather than merely stopped: `process-fails` (the default),
  `process-stops`, `dependency-fails`, `none`. One verdict now drives
  `restart = on-failure`, `failure-action`/`success-action`, a
  dependent's stop reason and `slinitctl is-failed`. Adapted from
  dinit's directive of the same name, which is on its development
  branch and not yet released. Without the directive nothing changes:
  the default keeps each consumer's long-standing rule, and leaves
  `dependency-fails` off where dinit turns it on, because slinit never
  marked a dependent failed when a running dependency died. Stop reasons
  on the wire are unchanged; where the conditions overrule what a status
  shows, the daemon sets a new status flag bit (`0x40`), which older
  clients ignore.

### Changed

- **`slinitctl is-failed` no longer reports a service stopped on request
  as FAILED.** Its rule was "stopped with a non-zero exit status", read
  from the v1 status, whose exit field is -1 for any process that did
  not exit by itself and for a service with no process — so every
  service an operator had stopped read as FAILED. It now reads the stop
  reason from the v5 status, as dinitctl does: a failed start, a
  dependency failure, a timeout, a launch failure, or a process that
  ended after starting other than by exiting with 0. **Compat:** a
  script that took FAILED after `slinitctl stop` as meaningful now sees
  the service's state instead, with exit 1; the cases above, including a
  service whose restart limit ran out, still report FAILED.

## [3.7.1] — 2026-11-02

**A patch with one fix: the virtual-TTY output loss 3.7.0 listed as
known, now explained and fixed.** A service with `vtty = yes` could lose
output from its scrollback and its attached clients when another vtty
service had just stopped: the stopped one's reader took it. Nothing
else changed, and no setup can have relied on output going missing, so
it is a patch.

Upgrading from 3.7.0 changes nothing else. Coming from 3.6.0 or older,
read 3.7.0's notes first — it fixed confinement that slinit-runner
could fail to apply, and changed how predicates and `import-credential`
behave.

### Fixed

- **A closed virtual TTY no longer takes the output of the next one.**
  The vtty reader kept the pty master's fd number and read it with a
  raw syscall. A read already past its stop check when the VirtualTTY
  closed went to whatever the kernel had given that number next — the
  pty of the service started after it — so that service's output went
  to the dead reader and never reached its scrollback or attached
  clients. This is the loss 3.7.0 listed as known: instrumented, a
  closed VirtualTTY's reader was caught returning the next test's
  `hello from pty`. The reader now goes through the `*os.File` in the
  runtime poller, so Close interrupts it and the number is not reused
  under it, and the ioctls that set the pty up use `SyscallConn`
  instead of `Fd()`, which had taken the file out of the poller. A
  test that closes one VirtualTTY and opens the next 300 times fails
  on the old code from the first iteration; under CPU load the vtty
  tests went from about 1 loss in 60 runs to 0 in 240.

## [3.7.0] — 2026-11-02

**If any service uses `options = no-new-privs`, `system-call-filter`, a
`restrict-*` or `protect-*` setting, `lock-personality`, `capabilities`
or `securebits`, upgrade: slinit-runner could start it without them.** All
of those are per-thread kernel state, and the runner never kept its
goroutine on one thread, so now and then the exec ran on another and the
service came up unconfined, with nothing logged — about 1 start in 600
under GC pressure (`GOGC=1`), measured on the real binary. Two more
security fixes: slinit-checkpath, which runs as root, could be steered
onto another file between its check and its change, and slinit-journald
recorded every relayed syslog and kernel message as PID 1's.

It is a minor because two changes under *Changed* could break a setup
that relied on the old behaviour, which STABILITY.md keeps out of
patches: `internal` and `triggered` services now obey `condition-*` and
`assert-*`, which they used to ignore, and `import-credential` searches
every credential store. Each has a *Compat* note; the first is the one
to check before upgrading, with the command given there.

Coming from 3.6.0, read those two notes. From 3.4.x or 3.5.0, read
3.6.0's as well: `lock-personality` began to work there. From 3.2.x,
read 3.3.0's notes first — s6 readiness there requires a newline.

### Added

- **Every command answers `--version`.** 28 of the 46 Go commands did
  not; 26 of them now do, and none of those 26 had a `version` variable
  at all, so the `-X main.version=` the package build passes set
  nothing in them. Each now prints `<name> version <version>` when `--version` is its only
  argument, checked before anything else runs, so no other argument
  changes meaning — `slinit-shutdown -h` is still halt, and
  `slinit-shutdown --version extra` is still an unrecognised option.
  `slinit-einfo` and `slinit-shell-var` are left out on purpose: like
  the OpenRC originals they print their arguments. A test in
  `tools/stats` fails when a new command lacks it.

### Changed

- **`internal` and `triggered` services evaluate `condition-*` and
  `assert-*`.** Only `process`, `scripted` and `bgprocess` did; on the
  other two the predicates were ignored without a word, the same silent
  discard that made `Requisite=` start what it should have required. They
  now behave as on every other type, and as systemd's conditions do on
  a target: a false condition skips the service (marked started, so its
  dependents proceed; a skipped `triggered` service does not wait for
  its trigger), a false assert fails it.
  - *Compat:* a milestone with a predicate that was being ignored now
    obeys it. An `assert-*` that does not hold on `boot` or another
    milestone stops what depends on it, where it used to start anyway.
    To find them before upgrading:
    `grep -l '^type *= *\(internal\|triggered\)' /etc/slinit.d/* | xargs grep -l '^\(condition\|assert\)-'`.

- **`import-credential` searches the same credential stores as
  `condition-credential`.** 3.6.0 taught the condition systemd's store
  list and left the import on `/etc/credstore` alone, so a condition
  could find a credential the import would not bring in. Both now use
  one list: slinit's own `$CREDENTIALS_DIRECTORY`, then `credstore`
  under `/etc`, `/run`, `/usr/local/lib` and `/usr/lib`, the first that
  has a name winning, as systemd's ImportCredential= does. The
  `.encrypted` stores are still not imported, since slinit cannot
  decrypt; the condition only checks they exist.
  - *Compat:* a service may now get a credential from `/run/credstore`
    or `/usr/lib/credstore` that it did not get before. A credential of
    the same name in `/etc/credstore` still wins.

### Fixed

- **slinit-runner no longer starts a service without the confinement it
  applied.** Almost everything the runner sets is per thread, not per
  process — seccomp filters (installed without TSYNC), no-new-privs, the
  bounding and ambient capabilities, securebits, personality,
  setgroups(2) — and execve keeps only the calling thread's. The runner
  never pinned its goroutine to a thread, so when the Go scheduler moved
  it between applying those and `syscall.Exec`, the service started
  without them, fail-open and silent. Measured on the real binary under
  GOGC=1 GOMAXPROCS=16: 3 runs in about 1700 started their command with
  `NoNewPrivs: 0` although `--no-new-privs` was asked for; a
  demonstration that installs a filter on one thread and execs from
  another shows `Seccomp: 0` as well. It also fits a functional flake
  that saw every `protect-*` filter missing at once. The main goroutine
  is now locked to the main thread in `init`, before anything runs; 0
  losses in 4000 runs under the same load. uid and gid were not
  affected: those calls apply to every thread.

- **slinit-checkpath can no longer be turned on another file between its
  check and its change.** It checked the path with Lstat, refusing a
  symlink, and then truncated, chmod-ed, chown-ed or (`-D`) emptied it by
  name, as root. Its own documented use hands the path to a service user
  (`-o app:app /var/run/myapp`), so that user owns the parent and could
  swap the entry for a symlink in between: root would then chmod or
  truncate the link's target, or empty another directory. The same
  window followed creation. The final component is now opened once,
  `O_PATH|O_NOFOLLOW`, and the type check and every change go through
  that descriptor (`/proc/self/fd/N`, and an `os.Root` on it for `-D`).
  Tests swap the path in exactly that window and check the target is
  untouched; on the old code all three come out changed. The last of
  the five findings from the audit of root path operations.
  - It now needs `/proc` mounted, which a pre-start command has.

- **slinit-journald keeps the sender's identity on relayed messages.**
  PID 1 relays kernel messages and, since 3.6.0, syslog(3) messages to
  slinit-journald, each carrying the identity it took from the kernel.
  The daemon stamped the relaying socket's credentials over it, so in
  the on-disk journal every such entry read `_pid=1 _uid=0
  _comm=slinit` — a `sudo:` line from any local user looked like PID
  1's. An event with a relayed transport now keeps its identity when the
  socket says the sender is root or the daemon's own user, who could
  claim any pid in SCM_CREDENTIALS anyway. Any other sender is stamped
  from the kernel as before, and can no longer claim a relayed
  transport: a client writing `"_transport":"syslog"` is recorded as
  `native`. The Sunlight image runs no slinit-journald, so nothing
  persisted there was affected.

- **An imported credential no longer replaces an explicit one of the
  same name.** Imports were appended after `load-credential` and
  `set-credential`, and every entry was written in order: as root the
  import overwrote the explicit value, and without root the second write
  hit the 0400 file and the service failed to start. A name already
  taken is now skipped, as in systemd, and the first store with a name
  wins.

### Tests

- **The perf suite's syslog probe tells the rate limit from a missing
  listener.** On ceres v3.6.0, 210 skipped with "nothing on /dev/log?"
  on a host where `/dev/log` worked: 160 had just pumped 5000 messages
  as root, past the 1000-per-10-seconds limit, and the probe fell in
  the same window. The probe now waits the window out and tries once
  more, and the SKIP names which of three things failed (no `logger`,
  no socket, messages lost anyway).
- **Perf case 800 measures what it is named for.** It timed `slinitctl
  start` of a 43-directive service and called that parse cost, but a
  service file is parsed at load, and after the first iteration the
  service was already started, so 29 of 30 timed a start with nothing to
  do. It now times `reload`, which re-parses the file (on ceres it reads
  the same as 360's 3-line service: the parse is below the
  control-socket floor), and a real `start` + `stop`, 3.0 ms where the
  old figure said 1.15. The benchmark names change with it.

- **The watchdog restart test polls instead of sleeping 2.5 s.** It
  failed about one run in ten in 2026-10; it now passes 100 of 100 idle,
  under 16 busy cores, with `GOMAXPROCS=1` and with `-race`, and the
  restart lands about 326 ms after the start was asked for. A 2.5 s
  window was seven times that, so the old failures were a restart that
  did not happen, not a slow one, and they stopped with the
  timing fixes since. A watchdog that never fires still fails it, after
  15 s.

- **The virtual-TTY tests poll instead of sleeping, and one of them can
  now fail.** Under CPU load their fixed 100-200 ms waits failed about 1
  run in 15; `RingBufferOverflow` only checked that the scrollback held
  at most 16 bytes, which an empty one does, and now checks they are the
  last 16 written.
  - *Known, not fixed:* with the waits gone, `TestVirtualTTY_RingBuffer`
    still loses its data for good about 1 run in 60 under load, and only
    when the vtty tests run together: the reader stops on EIO having
    read nothing. Holding the pty slave open does not cure it. A service
    that writes and exits at once could lose its last output from the
    scrollback the same way.

- **The journal-write cases print `delivered=N/M`.** 090, 110, 160,
  210, 520 and 570 send hundreds or thousands of messages and none
  checked how many arrived, so part of what they timed was the drop
  path unseen; 160's "after a 5000-entry pump" put about 1000 in. Each
  now counts its messages in the journal after the timed loop.

## [3.6.0] — 2026-11-01

**If a service sets `lock-personality = yes`, upgrade: until now it
refused nothing.** The filter it installed was empty, because the
syscall table lacked `personality`; see *Changed*. From 3.6.0 it refuses
changing the personality, as it always claimed to, and a service that
does so under the lock now dies with SIGSYS.

It is a minor for new interfaces — `--syslog-socket`, `--securebits`,
the `FDSTOREREMOVE=` and `FDSTOREWIPE=` notify commands — and because
two changes under *Changed* could break a setup that relied on the old
behaviour, which STABILITY.md puts in a minor even when it is a
correction: `lock-personality` now does what it says, and
`condition-credential` also looks in the credential stores. Each has a
*Compat* note.

The other change to notice on upgrade: on a system with no syslog daemon
PID 1 now serves `/dev/log`, so what sudo, login and dhcpcd log through
syslog(3) reaches `slinit-journalctl -t <name>` instead of being
dropped. A syslog daemon started later takes the socket over, and
`--syslog-socket=` turns it off.

Four items follow systemd v263 — `lock-personality` allowing the
query, `FDSTOREWIPE=`, the credential stores and the manager secure
bits — from the systemd range `7197de996d..87da7901bb`.

Coming from 3.4.x or 3.5.0, nothing else needs attention. From 3.2.x,
read 3.3.0's notes first — s6 readiness there requires a newline.

### Added

- **slinit serves `/dev/log`, so syslog(3) messages reach the journal on
  a system with no syslog daemon.** Without one there was no `/dev/log`
  at all, and syslog(3) discards silently: on a minimal Sunlight install
  (sunlight-base, no socklog) everything sudo, login, su, dhcpcd and
  acpid log through syslog was lost. The journal had a `syslog`
  transport since its first phase, marked "Phase 2+", and nothing ever
  produced it. In system mode PID 1 now binds the socket (new flag
  `--syslog-socket`, default `/dev/log`, empty disables) and emits each
  message with `_transport` syslog, the severity from `<PRI>`, and the
  identifier from `ident[pid]:`, parsed the way systemd-journald does,
  so `slinit-journalctl -t sudo` finds them.
  - The sender's `_pid`, `_uid` and `_gid` come from the kernel
    (`SCM_CREDENTIALS`), `_comm` and `_exe` from `/proc`. The identifier
    is the sender's claim — any local user can write `sudo:` — so the
    trusted fields are what to check. Emit used to stamp PID 1's own
    identity on every event that was not a kernel message; syslog
    events keep the sender's.
  - `/dev/log` is writable by every user and the journal ring in PID 1
    holds 4096 events, so each uid may send 1000 (root) or 200 (others)
    messages per 10 seconds; the next message after a window that
    dropped some is preceded by a note saying how many.
  - The parser runs in PID 1 on untrusted bytes: it is fuzzed
    (`FuzzParseSyslog`), and a panic in it drops the message, not the
    system.
  - A syslog daemon already serving the path keeps it, and one started
    later as a service (socklog, rsyslog, busybox syslogd) takes it
    over, as they all unlink it before binding. slinit's own main log,
    which system mode sends to syslog, is not read back: the reader is
    started after that connection is attempted, and drops its own pid.
  - Functional case `243-syslog-dev-log` checks it as PID 1, and fails
    on 4 of its 5 checks with the reader turned off.

- **A service can remove fds from its fd store: `FDSTOREREMOVE=1` and
  `FDSTOREWIPE=`.** The store only ever grew: slinit understood
  `FDSTORE=1` and none of the removal commands, so a service that
  stashed a connection could not drop it again short of a stop that
  cleared the store. `FDSTOREREMOVE=1` with `FDNAME=` removes the fds of
  that name, as systemd has since v236; `FDSTOREWIPE=<glob>`, new in
  systemd v263 (`c5db3b2276`), removes those whose names match the glob,
  as fnmatch(3) does with no flags. The order of precedence is
  systemd's: a wipe makes the message's other fd-store commands
  ignored, and a removal without a valid `FDNAME=` is ignored. Fds
  attached to a removal are closed. The pattern comes from the service
  and is matched in PID 1, so the matcher is linear: a backtracking `*`
  takes exponential time on `*a*a*a...b`, which the fuzz reference
  showed by tripping the fuzzer's hang limit.

- **`slinit --securebits` sets secure bits for every service**, as
  systemd's `SecureBits=` in system.conf does since v263 (`59d8dd3b95`).
  Each service gets them on top of its own `securebits` and cannot clear
  them; that is how the `exec-restrict-file` pair is meant to be used,
  set and locked once so script interpreters enforce it. They are
  applied by slinit-runner, between fork and exec, so every service runs
  through it, and not set on slinit itself: secure bits belong to one
  thread, a Go PID 1 forks from any of its threads, and the call that
  sets them on all threads is unavailable in a cgo build, which is how
  the distribution package builds slinit. The commands slinit runs
  itself — health checks, hooks, the emergency shell — do not get them.
  - A pair already locked in what slinit inherited is kept, with a
    notice, as systemd does. slinit-runner now adds a service's bits to
    the ones it inherited instead of replacing them (systemd
    `d2818fbcfa`), so a locked inherited bit no longer makes the service
    fail.
  - The bits are applied fail-closed, so a set the kernel refuses would
    stop every service. systemd makes that fatal at startup; PID 1
    cannot exit, so slinit runs the runner once with the bits when it
    starts and logs, once, that every service will fail and why (a
    kernel before 6.14 refuses the `exec-` pair).
  - Functional case `244-manager-securebits` runs a service under
    `--securebits=noroot` and checks it has no effective capabilities,
    beside a control instance that has them; with the flag parsed but
    not applied, it fails.

### Changed

- **`lock-personality = yes` refused nothing.** The runner put
  `personality` in its seccomp deny list, but the syscall table it is
  compiled against had no entry for it, and the compiler skips a name it
  does not know: the filter it installed allowed every call. The
  functional case only checked that some filter was installed. The table
  now has the entry, and a test fails if any name the runner denies is
  not in it; every other name was. The call is now arg-checked, as
  systemd's LockPersonality= is: querying the personality (0xffffffff)
  and setting the current one are allowed — systemd allows the query
  since v263 (`d21d96fe77`) — and any other value kills the process
  with SIGSYS, which a test checks on the real kernel. The personality
  locked is the one at exec, after `personality =` if the service sets
  it.
  - *Compat:* a service with `lock-personality = yes` that changes its
    personality now dies with SIGSYS, where it silently succeeded. That
    is what the setting always claimed to do. If the service needs
    another personality, set it with `personality =`, which is applied
    before the lock and is what the lock then keeps; if it needs to
    change it while running, drop `lock-personality`.

- **`condition-credential` also finds credentials in the credential
  stores.** It looked in slinit's own `$CREDENTIALS_DIRECTORY` only; it
  now also looks in `$ENCRYPTED_CREDENTIALS_DIRECTORY`, then in
  `credstore` and `credstore.encrypted` under `/etc`, `/run`,
  `/usr/local/lib` and `/usr/lib`, as systemd's ConditionCredential=
  does since v263 (`1592d554e5`), so a credential written to a store
  (by `systemd-imds --import`, say) can gate a service as well as
  configure it. Only existence is checked, a symlink counts without
  being followed, and a store the caller cannot read counts as not
  having it.
  - *Compat:* a service with `condition-credential` (or `!`) may now
    start, or be skipped, because of a credential in a store that was
    not meant as a switch. Check `/etc/credstore` and `/run/credstore`
    for names your conditions use.
  - `import-credential` still searches `/etc/credstore` only, so a
    credential found by the condition in another store is not
    imported.

### Fixed

- **`slinitctl signal` accepts every name `slinitctl signal --list`
  shows.** The list and the parser were two tables: the list offered 31
  names, the parser knew 9 (HUP INT QUIT KILL TERM USR1 USR2 STOP CONT),
  so `slinitctl signal WINCH svc` failed with *unknown signal* next to a
  list that offered SIGWINCH. Both now read one table, and a test checks
  every listed name parses to its number. Numbers were always accepted,
  so `signal 28 svc` worked throughout. dinit's `dinitctl` accepts the
  same 9 names, but its list prints exactly those 9; slinit keeps the
  longer list and makes it true. Only input that used to be rejected is
  affected.

### Tests

- **The SSH perf suite no longer reports the time of an error as a
  result.** Its timing helpers threw the exit status of the timed
  command away, so a case aimed at something the target lacked still
  printed a plausible ~1.1 ms: slinitctl's error reply. On ceres
  reinstalled without socklog or crond, ten cases did that unseen, and
  the run stopped only because 470's cleanup happened to be its last
  command. Four had never measured anything:
  - 350 sent `signal WINCH`, rejected by slinitctl itself (above);
  - 190 passed `slinit-check` a path, `/etc/slinit.d/boot`, where it
    takes a service name, as dinit-check does. The operators' guide and
    CLAUDE.md gave the same path form, and now give the name;
  - 610 passed systemd's `--since '1 min ago'`, which slinit-journalctl
    does not accept (its man page lists the forms it does); it uses
    `-1m` now;
  - 800's 50-directive service had 20 lines slinit does not accept —
    names it never had, `10s` where it takes seconds, dependencies on
    absent services — so it never loaded, and `load ... || true` hid it.

  What changed:
  - A timed command that exits non-zero now fails its case, shows the
    command's output, and stops the suite. A command expected to fail
    says so with `|| true`, as 450, 690 and 780 already did.
  - The suite provisions its own target services (`perf-target`,
    `perf-target-dep`, `lib/fixture.sh`) and removes them at the end,
    instead of assuming the host runs socklog and crond. 440 takes its
    8 services from what is loaded, and 440 and 470 wait for each
    background job by pid: a bare `wait` returns 0 whatever they
    returned.
  - 800 uses only directives slinit accepts (43; checked with
    `slinit-check`). Its benchmark is renamed accordingly.
  - Cases that need something optional say SKIP instead of timing its
    absence: the six journal-write cases when `logger` does not reach
    the journal, and 820-840 when the OpenRC shims are not installed.
  - Benchmarks aimed at the new target are renamed `*_perftarget`, so
    they are not compared with the old socklog figures by mistake.

## [3.5.0] — 2026-11-01

**No behaviour changed in this release.** It opens the 3.5 line. Next to
3.4.6 it carries a single test, and nothing a service file, the control
protocol or a script can observe is different.

The version number is a deliberate choice, as 3.4.0's was: by the
project's own precedent a release with tests only is a patch (3.1.5,
3.2.3), and nothing here changes an interface. It is numbered as a minor
to start a new line, and as a minor it gets a GitHub release, so its
binaries are built with SLSA provenance from this tag.

Upgrading from 3.4.6 changes nothing at runtime. Coming from 3.2.x, read
3.3.0's notes first — s6 readiness there requires a newline.

### Tests

- **slinitctl's table of launch stages is checked against the daemon's.**
  `slinitctl status` names the stage at which a service failed to
  launch from a copy of the table in `pkg/process`, kept so the client
  does not import the package for one table. A stage added on the daemon
  side and not copied would show as *unknown*. slinitctl already treats
  an index past its table as unknown, so it could not crash — dinit
  hardened `dinitctl` against exactly that out-of-range read in
  `e518520`, which is how the copy was noticed — but it could go
  quietly wrong. The test walks the daemon's stages until it reaches one
  it does not know, so a new stage is covered without touching the test,
  and fails if either side has a stage the other lacks.

## [3.4.6] — 2026-11-01

**A second slinit started on the same control socket now refuses to run,
instead of re-running the boot and leaving the running instance
unreachable.** If you have ever typed `slinit -m` on a booted system to
see what it does, this is the release that stops it.

### Changed

- **slinit no longer starts beside a running instance on the same
  control socket.** On a machine booted with slinit as PID 1, `slinit -m`
  started a second system manager. It ran every boot service again —
  remounting filesystems, starting a second `udevd` and `dhcpcd`, failing
  `sshd` on a port already taken — and on exit stopped them all. Worse,
  it removed the running PID 1's control socket and bound its own, then
  deleted that too on exit: PID 1 kept running, listening on a socket
  file that no longer existed, and `slinitctl` — `shutdown` included —
  could no longer reach it.

  slinit now connects to the socket before touching it. If anything
  answers, a new instance exits with *control socket … is already active
  (another instance already running?)* before starting a single service,
  and points at `slinitctl`. The same rule holds when the socket is
  opened, and when it is reopened on `SIGUSR1`. A socket file left behind
  by an instance that died does not answer, and is replaced as before.
  This is dinit's behaviour, which slinit's port had dropped.

  *Compat:* the only case that behaves differently is a second instance
  pointed at a socket another instance is serving. That never worked: it
  left the first one unreachable, so nothing could rely on it. Instances
  with different sockets (`--socket-path`) are unaffected. PID 1 itself
  never exits over this — that would panic the kernel — it logs the error
  and carries on without taking the socket over.

### Fixed

- **A running slinit made unreachable this way can be recovered without
  a reboot:** `kill -USR1 1` reopens its control socket, recreating the
  missing file. That already worked; it is now tested.

## [3.4.5] — 2026-10-25

**Nothing you run behaves differently.** One commit, and it fixes a
test: CI failed on it, and a release whose own suite fails
intermittently is not one whose suite can be trusted to catch the next
real regression.

### Fixed

- **`TestRotateOnAge` failed intermittently, and only where fsync costs
  something.** It set a 10 ms maximum file age and expected the first
  event not to rotate. But a journal file's age runs from when it was
  opened, and with `FsyncEvery: 1` that first write includes an fsync.
  Whenever opening, writing and syncing together took longer than 10
  ms, the file really was older than its limit and rotating it was
  correct — the test had assumed that cannot happen. It failed in CI
  under `-race` with "premature rotation: 1".

  It never failed on the development host because `/tmp` there is
  tmpfs, where fsync is free; 300 runs under 16 cores of CPU load did
  not produce it either. With the test's directory on a real disk and a
  background writer doing synchronous writes it failed 12 times in 300,
  with CI's exact message.

  The journal sink now reads file age through a clock that defaults to
  the wall clock, and the test drives that clock by hand, so nothing it
  asserts depends on how fast a disk is. A bigger margin was the
  alternative and was rejected: it would have made the failure rarer,
  not gone. Verified at 0 in 300 under the load that produced 12, and
  the test still fails both ways it should — when age-based rotation is
  disabled, and when it fires on the first write.

## [3.4.4] — 2026-10-25

**No product code changed** — twelve files, all documentation except one
comment in a development tool, as in v3.1.2, v3.1.4 and v3.1.5. But two
of the changed files are manual pages that ship in the package, and one
of them stated something that could not be true.

### Fixed

- **slinit-journalctl(8) claimed "65-of-65 systemd short-alias parity",
  which is impossible: systemd's journalctl has 28 short options.** The
  page added that "a diff of the systemd flag list against slinit's
  yields the empty set", and the same figure appeared in slinit(8),
  README, doc/tools.md and the demo notes. It was most likely the
  long-option count of an earlier systemd, kept after it stopped being
  checkable.

  Measured against the systemd v262 source instead: slinit-journalctl
  accepts **all 28 short options and 70 of the 72 long ones**. The two
  missing are not query options — `--new-id128`, which systemd leaves
  undocumented, and `--introspect-cli`, which describes v262's new
  option framework. The claim now names the systemd version it was
  measured against, everywhere it appears, so that the next time it
  goes stale it does so visibly.

  If you chose slinit-journalctl on the strength of the old wording: no
  option it accepted before has changed. The documentation overstated
  it; the tool did not regress.

- **slinit(8)'s description named six of the nine projects slinit draws
  from**, missing launchd, immortal and sysvinit, which every other
  statement of the positioning lists. README's table of what each
  upstream contributed had no rows for launchd or immortal; it now has
  both, built from directives checked present in the parser.

- **README said "all 12 upstart stanzas" are covered.** Upstart has 35.
  The 12 were the adaptation candidates its triage identified, all of
  which shipped; its event-driven `start on` / `stop on` model was
  rejected by design, because slinit is a dependency graph. The sentence
  now says that.

### Changed

- **doc/roadmap.md describes the present.** Its "Towards 3.0" section
  still read as future tense four releases into 3.4, and scheduled
  `pam_slinit.so` for 3.0.1. It now records 3.0 as shipped, the
  real-hardware proving ground as done — with what it found, the v3.4.3
  soft-reboot defect, which the development VM could not show — and
  `pam_slinit.so` as moved to its own repository, slpam, in C. A new
  "Open now" section lists what is known to be unfinished in slinit.

- **Test and structure counts brought up to date** across README,
  CONTRIBUTING, CLAUDE.md, the pull-request template and the suite
  READMEs: ~2670 unit tests, 43 fuzz targets, 242 functional, 218
  acceptance and 93 performance cases, 36 packages, five QEMU
  performance harnesses.

### Known

- **README's "roughly 250 systemd directives" is unconfirmed.** The unit
  loader handles about 77 systemd keys directly, and doc/features.md
  attributes provenance for 194 of its 382 entries, so neither source
  reproduces 250. It is left as written rather than replaced by another
  unmeasured number.

- **A `tools/stats/stats` binary built before v3.2.2 reports 96 man
  pages.** v3.2.2 fixed the source to count only the Markdown sources
  (48), but the binary is gitignored and nothing rebuilds it, so an old
  build goes on printing the old number. Use `go run ./tools/stats`.

## [3.4.3] — 2026-10-22

**Every soft reboot on a real installation silently lost all operator
intent.** If you use `slinitctl shutdown softreboot` on an installed
system, this release is the one that makes it carry state again.

### Fixed

- **Soft reboot discarded the snapshot it had just written.** The two
  flags slinit passes to its own next generation —
  `--restore-from-snapshot` and `--run-mode=keep` — were appended to the
  end of the argument list. The kernel hands an init its command-line
  words as *positional* arguments, and argument parsing stops at the
  first of those, so neither flag was ever read.

  Four consequences, all from the one cause, and all silent:

  * **Operator intent was lost**: global environment variables, manual
    activations, pins and triggers. Services still came back only
    because they are in the boot graph; anything started by hand was
    gone.
  * **`/run` was re-staged on every generation**, because
    `--run-mode=keep` was equally unread. A fresh tmpfs stacked over the
    previous one each time — observed as six layers on `/run` and
    `/proc` on a running machine, which is also a leak.
  * **`slinitctl boot-time` reported the machine's uptime as the kernel
    figure**, growing with each generation: 696s, then 743s, where the
    real kernel time was 590ms. The `Soft reboot #N` line that exists to
    explain exactly that never appeared either, since the count comes
    from the same snapshot.
  * **Nothing was logged**, because the code that would have said
    "No snapshot at …" was never reached.

  The snapshot was never at fault. The file written on the affected
  machine parses correctly, with the global environment and the soft
  reboot count intact, and a watcher caught it on disk mid-shutdown.

  Flags are now inserted immediately after the program name, ahead of
  any positional argument, and a stale copy inherited from the previous
  generation is removed rather than rewritten where it sits.

  **This was invisible in testing** because the development VM starts
  slinit with no positional arguments — the only environment the
  mechanism was exercised in was the only one where the defect could not
  appear. Two tests asserted the broken arrangement, one of them named
  for it. They now parse the argument list the way slinit itself does
  and check what the next generation actually receives, across three
  argument shapes including an installed system's and a second
  consecutive soft reboot.

## [3.4.2] — 2026-10-21

A correctness fix in the dependency engine, two command-line fixes, and
the test capability that should have caught the first one.

Nothing documented changes behaviour here, so this is a patch: the stop
ordering below was always meant to work the way it now does, and the
two tools were meant to answer `--help`.

### Fixed

- **A dependency could stop while a hard dependent was still
  stopping.** The check for "have my dependents stopped" read the
  dependency link's internal holding flag, which is released when a
  dependent *begins* stopping — so it answered "has it been asked to
  stop" rather than "has it stopped", and a service could go down
  underneath something that still needed it. Reachable with a soft
  dependent alongside a hard one, which is an ordinary shape:
  *s2* requires *s1*, *s3* waits for both, and stopping *s3* took *s1*
  down while *s2* was mid-stop.

  dinit carried the identical defect and fixed it upstream; its author
  noted that no test there failed on it, and none of slinit's did
  either. Confirmed here by driving the transitions by hand and watching
  *s1* be brought down a step early.

- **slinit-svc-value**(8) **could not answer** `--help` **or**
  `--version`. The dispatcher matched them against the program name
  rather than the argument, so the only way to reach either was to
  install the binary under the name `-h`; every real invocation fell
  through and reported a missing service context instead. Both now work
  without one, since asking a tool for help should not require it.

- **slinit-nspawn**(8) **accepted only** `-h`. The long spelling reached
  Go's flag parser as an unknown option, which printed the usage and
  then failed, so `--help` produced correct output with a non-zero exit.
  39 of the other tools already took both.

### Added

- **A test harness that can observe a service mid-transition**, ported
  from dinit's, together with eleven of its dependency and ordering
  cases. slinit's internal test services complete their start and stop
  inside the call that requests it, so no test could see a service while
  it was STARTING or STOPPING — which is the structural reason the stop
  ordering above, and the readiness change in 3.3.0, were both found
  upstream rather than here.

  Worth stating plainly: the eleven ported cases do **not** catch the
  ordering bug. Reinstating it fails exactly one test, the one written
  for it. dinit's history is the same — it held those eleven for years
  and had to add a twelfth. The value here is the capability and the
  regression cover, not detection.

## [3.4.1] — 2026-10-21

Test fixtures only. **No shipped code changed**, and nothing an operator
configures behaves differently from 3.4.0.

It matters anyway, because the fixtures were wrong in a way that says
something about writing service files. 3.3.0 made readiness the newline;
three test services were signalling in forms that never produce one, and
two of them looked correct on the page.

### Fixed

- **Three readiness fixtures never sent a newline**, so the functional
  watchdog case failed after 3.3.0 with the service held in STARTING:
  `tests/functional/cases/67-watchdog.d/watchdog-svc`,
  `tests/acceptance/ssh/cases/30-ready-notification.sh` and
  `tests/acceptance/ssh/cases/97-watchdog.sh`. All three now use `echo`,
  which supplies the newline itself and was already the idiom in the
  fixtures that were right.

  **The reason two of them read as correct is worth knowing if you write
  service files**: `command =` is parsed by slinit before the shell ever
  sees it, and the parser consumes a single backslash. `printf 'r\n'`
  in a service file reaches the shell as `printf 'rn'` and emits the
  letter *n*. Measured, not inferred — the parser turns `printf 'r\n'`
  into `printf 'rn'` and `printf 'r\\n'` into `printf 'r\n'`. This is
  the same class of trap as `$VAR` being pre-expanded at parse time,
  which is why a runtime variable has to be written `$$VAR`.

  So in a service command, write a newline with `echo`. Documented
  alongside the `ready-notification` directive.

- **A guard, in pkg/config, where the trap is.** It walks every file
  regardless of name and rejects both a readiness write that produces no
  newline and a single-backslash `\n` in a command. The name filter is
  what allowed this: the original sweep used `--include=*.sh` and
  `--include=*.go`, and a service definition in a `.d/` directory has no
  extension, so one of the three files was never searched.

## [3.4.0] — 2026-10-21

**No behaviour changed in this release.** It exists so that every
binary slinit ships has SLSA provenance, which 3.3.0 does not: five of
its build jobs failed, and because the provenance workflow builds from
the tag, nothing added afterwards can repair that tag. Only a new one
can, and that is what this is.

The version number is a deliberate choice rather than a semantic
requirement. By the project's own precedent this would be a patch —
3.2.3 carried tests only and was numbered that way — and nothing here
changes an interface. It is numbered as a minor to open a release line
whose provenance is complete end to end, so "3.4.x" means every
artifact is signed and 3.3.0 stays on the record as the release where
five were not.

### Fixed

- **Five commands had no SLSA build config, so the 3.3.0 release could
  not produce provenance for them**: `slinit-fstab-decode`,
  `slinit-immortal-convert`, `slinit-killall5`,
  `slinit-sysvinit-convert` and `slinit-inetd`. The release matrix
  listed 46 binaries while `.slsa-goreleaser/` held 41 configs. Each
  binary builds correctly under the builder's own environment — this
  was missing plumbing, not a build problem.

  This pair has now drifted twice, in opposite directions. The earlier
  drift left binaries out of the matrix and four shipped **unsigned**,
  which is the worse failure: an absent entry builds nothing and
  reports nothing. This one failed loudly but unhelpfully — five jobs
  exited non-zero and none of them mentioned a missing config.

  So the invariant is now asserted in the test suite: every Go command
  under `cmd/` has a matrix entry, every matrix entry has a config, and
  neither side may hold something the other does not. It runs on every
  push, which is where this belongs — the previous drift was found by a
  failed release, and so was this one.

  The configs themselves each claimed "slinit's 41 Go commands need 41
  of these". That number was already wrong, and a reader had no reason
  to doubt it. All of them now describe the two-sided invariant and
  state that the count is not fixed.

## [3.3.0] — 2026-10-21

A minor, and the version number is the point: **a service that signals
readiness through `ready-notification = pipefd:N` or `pipevar:VAR` must
now write a newline.** Bytes may precede it and may be split across
writes, but until a newline arrives the service is not ready. A service
that writes to that descriptor and never sends one, and keeps running,
will now sit in STARTING until its start timeout.

Unlike 3.2.2, 3.2.4 and 3.2.5, this is not a security fix, so there is
no clause permitting a stable-surface break in a patch. The man page
documented "write a single byte to fd *N*", a setup could be relying on
it, and STABILITY.md's rule for that case is a minor release.

### Changed

- **s6-style readiness now requires a newline, and the pipe is read
  until one arrives.** Previously any byte marked the service started,
  so a progress line or a stray diagnostic written to the notification
  descriptor was indistinguishable from a ready signal.

  This follows s6 itself rather than an interpretation of it: s6's own
  reader loops `read(2)` until `memchr(buf, '\n', r)` succeeds and warns
  when the pipe closes first. dinit accepted any byte until it adopted
  the same rule upstream; slinit had the identical gap.

  Reading in a loop is part of the fix and not a refinement of it. A
  service may write its signal in pieces — `rea` then `dy\n` — and a
  single read would see the first chunk, find no newline, and have to
  decide without the rest. Verified across four writer shapes: a
  newline-terminated message works, a split message needs the loop, and
  a bare byte or an unterminated progress line from a live service now
  waits instead of reporting ready.

  **Compat:** send a newline. `echo` and `printf '...\n'` already do;
  a bare `printf r` does not. Keepalive writes for
  **watchdog-timeout** are unaffected — any read still counts, as
  before — and only the readiness signal itself changed.

### Fixed

- **A failed readiness pipe was silent.** The read error was discarded,
  so a pipe that could not be read looked exactly like a service that
  never reported ready. A genuine read error is now logged, and a pipe
  closed with no newline is reported at Info — the process exiting is
  already surfaced as a start failure by the exit path, and a second
  error line for one event is noise rather than information. The
  deadline slinit uses deliberately to unblock that read when stopping
  a service is excluded, or stopping anything would log a fault.

## [3.2.5] — 2026-10-20

Two more security fixes from the same pass over the tools and code
paths that run as root, and **one of them can stop a service that
starts today**. Read the `Compat` note on the service-directory fix
before upgrading: a *runtime-directory*, *state-directory*,
*cache-directory*, *logs-directory* or *configuration-directory* that
an operator deliberately pointed at a symlink now fails the start
instead of being followed.

That is the sharpest compatibility break in the 3.2 series, and it is
still a patch, because STABILITY.md's security clause permits a
stable-surface break in any release when keeping the old behaviour
keeps the hole — here an arbitrary chmod and chown as root. The clause
is the reason, not the convenience.

### Security

- **A service directory that is a symlink was followed, not refused.**
  `os.MkdirAll` short-circuits on an existing path through `os.Stat`,
  which follows a symlink, so a standing symlink-to-directory made it
  return success — and the mode and ownership correction that follows
  re-resolved the path and acted on the link's target, as root.
  Measured rather than inferred: `MkdirAll` on such a link returns no
  error, and a `chmod` on the same path then changes the target.

  **No race is required**, which is what separates this from an
  ordinary check-then-act window. Directory names may have several
  components — absolute paths and `..` are rejected, `myapp/data` is
  not — and the first start hands *myapp* to the service user, so from
  then on that user owns the parent of the leaf and can leave a symlink
  standing there.

  Refused rather than skipped, which is the opposite of what
  **slinit-tmpfiles**(8) does with a symlink, and deliberately: there a
  link has no mode worth setting, whereas here the operator asked for a
  mode and an owner, and quietly not applying them would leave the
  service running against permissions nobody chose.

  **Compat:** a service directory that is a symlink now fails the
  service's start, with an error naming the path. Point the directive
  at the real location, or bind-mount it there.

- **Pid-files and log redirects in slinit-start-stop-daemon**(8) **and
  slinit-supervise-daemon**(8) **followed symlinks.** Six sites across
  the two tools wrote as root without `O_NOFOLLOW`: the pid-file write
  in each, and both `--stdout` and `--stderr` redirects in each. A
  pid-file's directory being writable by the daemon's own user is not a
  misconfiguration — it is how an unprivileged daemon rewrites its own
  pid-file — so the exposure was the ordinary case.

  slinit already had the answer in its own tree, which is why this is a
  gap between tools rather than a question of design: `pkg/process`
  opens pid-files `O_NOFOLLOW` to *read* them, noting that services
  often write them into world-writable locations, and the service log
  paths in `pkg/service` do the same because a followed symlink would
  otherwise be an arbitrary write primitive.

  **Compat:** a pid-file or redirect target that is a symlink is now
  refused. A stale regular pid-file is still replaced, as before.

### Fixed

- The cgroup-tree figure this suite reported is withdrawn. Three runs
  of the status breakdown read -0.005, +0.080 and -0.048 ms and the
  sign never settled, so the cost is below what the measurement
  resolves; the middle value had been published as a measured 0.08 ms
  on the strength of one run's tight error bars, which say nothing
  about agreement between runs. The case now prints its own noise floor
  beside each delta and labels anything smaller `below-resolution`.
  The journal fork+exec half is unchanged and confirmed three times at
  48-49% of a `status`.

## [3.2.4] — 2026-10-19

Two security fixes, both from a pass over the tools that run as root
looking for the class v3.2.2's tmpfiles fixes came from: filesystem
operations on a path a non-root user can influence. They are under
`Security` with `Compat` notes, which STABILITY.md's security clause
permits in any release including a patch — keeping the old behaviour
keeps the hole.

### Security

- **slinit-logind accepted an unvalidated session id and turned it into
  a filesystem path.** The part worth checking first was not the code
  but who can reach it: the shipped
  *org.freedesktop.login1* bus policy is a per-member allowlist, and
  **ReleaseSession**, **TerminateSession** and **KillSession** are on it
  in the `default` context — every local user. That is the normal
  elogind and systemd policy, because they authorise inside the method,
  through polkit or by checking the caller owns the session.
  slinit-logind did neither.

  `filepath.Join` cleans but does not confine, so an id containing `..`
  walked out of */run/slinit-logind/sessions* and the record-read gate
  could be satisfied by a file the caller had planted anywhere
  readable. The compat path is plain concatenation with no suffix, so
  the removal that follows took an arbitrary path: an unlink as root,
  chosen by any local user. The scope recorded in that same file was a
  second, unconstrained path into both a removal and a
  create-or-truncate of *\<scope\>/cgroup.kill*.

  Session ids are now rejected unless they are `[A-Za-z0-9_-]` within
  64 bytes, at every manager entry point that takes one, and a recorded
  scope has to resolve under */sys/fs/cgroup/*. A charset rather than
  the generated `c<N>` shape on purpose: **ListSessions** hands ids back
  to callers and elogind's own state uses bare decimals, so matching the
  format would have broken compatibility without adding protection.

  **Compat:** a session id containing a path separator or `..` now gets
  `NoSuchSession` instead of being acted on. Nothing that creates
  sessions through this daemon produces such an id.

- **slinit-supervise-daemon opened a predictable name in /tmp as
  root.** Under `--verbose`, the supervisor's stderr went to the fixed
  path */tmp/slinit-supervise-daemon.err*, opened `O_CREATE|O_APPEND`
  with no `O_NOFOLLOW`. A local user could create that name first as a
  symlink and have root append to whatever it pointed at — content
  injection into a root-owned file rather than destruction of one,
  which in a *sudoers.d* fragment or a shell rc is worse than it
  sounds. A plain file planted there instead has root write the
  supervisor's stderr somewhere the attacker can read. The sticky bit
  does not help: it stops you deleting someone else's entry, not
  creating one that does not exist yet.

  It is now */run/slinit/supervise-daemon.err*, where the rest of
  slinit keeps root-owned runtime state. The root-owned parent is what
  fixes it; `O_NOFOLLOW` states the intent for the final component.

  **Compat:** `--verbose` writes to */run/slinit/* instead of */tmp/*.
  Anything reading the old path by name finds nothing there.

### Fixed

- **Five defaults the code decides were not documented at all**, and
  **stop-timeout** was the one that mattered: **slinit-service**(5) did
  not say how long a stop waits before SIGKILL. Also added:
  **start-timeout**, **restart-delay**, **restart-limit-interval** and
  **restart-limit-count**. A test in `pkg/service` now pins each
  directive's documented value against the constant behind it, in both
  directions, so the page and the code cannot drift apart again.

- The soft-reboot cycle harness explained its own `43 of 45` baseline
  wrongly, blaming the demo tree's manual and triggered services. It is
  the observer: the injected service is *starting* while its command
  runs and `boot` waits for it, so 45 of 45 is unreachable from inside.
  Both halves of the old claim were wrong — a triggered service is
  counted, and the `manual = yes` one is not even loaded.

- **slinit-service**(5) now records why *libslinit-mlock.so* is the one
  piece of C in slinit and cannot be Go, with the measurements: the
  library loads into the service's own process, a do-nothing Go shared
  library is 1.9 MB against 17 kB and takes a trivial process from
  2.8 MB of address space and one thread to 78 MB and two, and
  **mlockall**(2) would lock all of that into RAM in every service
  using the setting.

## [3.2.3] — 2026-10-18

**Nothing in the shipped binaries behaves differently.** The only change
outside `tests/` is a corrected comment. This release is test coverage
for two things that were previously taken on trust, and the corrections
that measuring them produced — there is no behaviour reason to upgrade
from 3.2.2.

### Added

- **A soft-reboot cycle harness**,
  `tests/performance/demo/softreboot-cycle.sh [CYCLES]`, for the failure
  3.2.2 fixed: a service exiting 1 in the generation after a soft reboot
  because nothing swept the old userspace before the re-exec. That was
  sporadic, so one cycle proved nothing. This runs **one** QEMU boot and
  N soft reboots inside it, with `shutdown softreboot now` — the
  impatient form, which is what leaves processes still dying when the
  re-exec fires — and fails if a generation does not bring back what the
  one before it had. Ten cycles: 43 of 45 services in every generation,
  round trip median 6280 ms.

  Where it lives took eliminating the alternatives. The SSH suites share
  one live VM and a soft reboot now kills sshd; the functional harness
  says in case 21 that a real shutdown "would kill the VM before
  guest-runner writes results", and the sweep kills that runner too; and
  container mode cannot soft reboot at all — by design, not as a defect,
  since `cmd/slinit`'s container branch writes its results and exits
  rather than reaching the re-exec. So the driver is on the host and the
  loop is driven from inside, with the cycle counter on the initramfs
  root, which survives a soft reboot by definition.

- **`900-status-extras-breakdown`**, which measures what case 310 has
  asserted since v2.4.2: that `status` costs about twice `status5`
  because `printRecentJournal` fork+execs a whole `slinit-journalctl`.
  Four readings, each pair differing by one thing, so the journal spawn
  can be compared against the same spawn timed on its own.

  It holds: **1.078 ms of a 2.221 ms status, 49%**, against 1.156 ms for
  the spawn alone — a 7% disagreement. The cgroup-tree walk, the other
  extra, is **0.080 ms**, roughly 3% of a status on a service with a
  live PID; an internal service skips it.

### Fixed

- **Case 900 aborted the perf suite** on its own last lines with
  `Illegal number: 1.14653e+06`. `perf_median_of_file` averages the two
  middle samples when the count is even — it always is — and awk prints
  that in scientific notation, which POSIX shell integer arithmetic
  rejects. Every other bracketed case in the suite does its maths in
  awk; these two subtractions now do too.

- **Two claims the measurement corrected.** `slinitctl`'s comment said
  half the status gap was the `show` round-trip the 3.1.10 fix removed;
  that round-trip was worth about 0.1 ms, and the gap is the journal
  fork. And the first, crashed run of case 900 produced a cgroup figure
  of −0.005 ms, which was reported as "the cgroup tree is free" — it was
  a delta well inside a 14% spread on its own inputs, and the clean run
  reads 0.080 ms. Case 900's header now says to read the spreads before
  the deltas, and names that as the example.

## [3.2.2] — 2026-10-18

A patch. The two tmpfiles fixes change behaviour, and STABILITY.md's
security clause covers that in any release including a patch: keeping
the old behaviour keeps the hole. They are under `Security` with a
`Compat` note. Everything else is additive or documentation.

### Security

- **slinit-tmpfiles followed symlinks out of the tree it was given.**
  `os.Chmod`, `os.Chown` and `os.WriteFile` all follow a symlink, and
  `filepath.Walk` hands back every symlink it finds without descending
  into it. slinit-tmpfiles runs as root at boot, so:

  - a recursive `Z` re-moded and re-owned whatever a link inside the
    named tree pointed at, anywhere on the filesystem;
  - a `z` naming a symlink directly did the same to its target;
  - an `F` opened the target with `O_TRUNC` and wrote the entry's
    argument into it;
  - a `w`, whose whole purpose is writing into a file that already
    exists, did the same.

  Any directory a lesser user could write to, covered by one of those
  entries, was therefore a way to redirect a root chmod, chown or
  truncation onto a path of their choosing.

  `z`/`Z` now skip symlinks: on Linux there is nothing worth setting on
  one — the mode is ignored and the ownership only governs removal from
  a sticky directory — so skipping is the correct reading and not just
  the safe one. `F` and `w` pass `O_NOFOLLOW`, which constrains only the
  final component, so the ordinary targets still work:
  `/sys/class/backlight/*/brightness` reaches a regular file through
  symlinked directories, and those are still followed.

  A plain `f` was already safe, for a reason worth not optimising away:
  `O_EXCL` refuses a symlink, the open fails `EEXIST`, and the
  fallthrough lands in the chown path, which now skips it.

  Measured rather than argued: before the fix the tests report
  `-rw-------` → `-rwxr-xr-x` on a file outside the named tree, and
  `"must survive"` → `"clobbered"` through a link.

  **Compat:** a `Z`, `z`, `F` or `w` entry whose path or tree contains a
  symlink no longer affects that link's target. If a tmpfiles.d snippet
  depended on reaching a file through a link, name the file directly.

### Added

- **`securebits` accepts `exec-restrict-file` and
  `exec-deny-interactive`**, with their `-locked` variants, for systemd
  v262 parity. They come from the kernel's `AT_EXECVE_CHECK` work: the
  first refuses to execute a file the caller could not have executed
  directly, the second refuses interactive interpretation of a script.
  An unsupported bit fails the whole `PR_SET_SECUREBITS` call, so it
  shows up as a start failure rather than as silently absent
  enforcement.

- **`numa-mempolicy` accepts `preferred-many` and
  `weighted-interleave`** (Linux 5.15 and 6.9 respectively). The weights
  for the latter are the kernel's, from its `weighted_interleave` sysfs
  files, so there is nothing further to configure. Both require
  `numa-nodes`, matching the only three modes systemd exempts
  (`default`, `local`, `preferred`).

- **A service whose `reload-signal` it does not handle says so at
  startup.** slinit reads `SigCgt`, `SigBlk` and `SigIgn` from
  `/proc/PID/status` when the service signals readiness and warns if
  the signal is in none of them: a reload would then land the signal's
  default action and *terminate* the service instead of reloading it.
  A signal that is merely ignored gets a different warning, because
  there the reload is a silent no-op rather than a kill.

  The service still starts. systemd v262 made this a startup failure
  for `Type=notify-reload`; slinit warns, because refusing would stop
  services that run fine today from starting at all.

### Fixed

- **`ready-check-interval` was documented as `100ms` and is `1s`.**
  A `defaultReadyCheckInterval` constant holds 100ms and a unit test
  asserts its value, but no path reaches it:
  `SetReadyCheckCommand` always assigns the field, using one second
  when the directive gave no value. The documentation now states 1s,
  in **slinit-service**(5) and in `doc/configuration.md`'s table, along
  with the immediate first check that made the smaller number look
  plausible. The behaviour is unchanged — polling ten times as often
  for every service with a ready-check is not a fix anyone asked for.

- **`tools/stats` counted every man page twice** once the tree had been
  built, because its pattern matched the generated roff as well as the
  Markdown source: 48 on a fresh checkout, 96 after `make -C doc/man`.

- Documentation counts refreshed against the code rather than against
  each other, and the upstream list now names **launchd** and
  **immortal**, whose backlogs closed with code shipped. The claim is
  made in five places and they had drifted apart.

### Internal

- Tests pin the stop reason a dependency's stop leaves on its
  dependents, in both directions: a dependency force-stopped by the
  operator leaves `normal`, and one that cannot start leaves
  `dependency-failed`. The two travel different code paths, so a test
  covering only the first would pass on a slinit that could never
  report the second. Found while reconciling dinit `96da7a8..b679a7f`,
  where the same spot was a real bug upstream and measurably is not
  one here.

## [3.2.1] — 2026-10-17

This is a patch carrying two behaviour changes, released as a patch
deliberately. By the rules in STABILITY.md both belong in a minor: what
happens to a process across a soft reboot changes, and the signal after
a successful stop-command changes. They are in `Changed` below with what
to check. The reasoning is in STABILITY.md's release-decision notes; in
short, neither behaviour was documented, one of them was a race nobody
could depend on, and the other restores what every release through
v3.1.10 did.

### Changed

- **A soft reboot kills the old userspace before re-exec.** It never
  did: the hard-shutdown path has always swept with
  `kill(-1, SIGTERM)` then `SIGKILL`, and the soft-reboot path went
  straight from the hook to `sync` and `execve`. A soft reboot keeps the
  kernel and the mounts, so nothing else was going to.

  Every service had been stopped, but "stopped" means the signal was
  sent, not that the process finished dying, and an impatient shutdown
  does not wait. Anything still alive crossed into the next generation,
  unknown to the new PID 1 and unsupervised, still holding whatever it
  held. In the demo VM that was nginx keeping port 80, so the next
  generation's master exited 1 — sporadically, because it is a race
  against the re-exec.

  **`KillAllProcesses` now refuses unless it is PID 1.** `kill(-1, …)`
  reaches every process the caller may signal; from init that is the
  system, from anything else it is the user's whole session. Adding the
  sweep made five existing tests do the latter before the guard went in.

- **A successful stop-command is followed by SIGTERM again, not
  SIGKILL.** v3.2.0 shipped SIGKILL there and did not say so: its entry
  describes how the signal is *reported*, never that the signal itself
  changed. Every release up to v3.1.10 sent TERM, so this restores the
  long-standing behaviour rather than introducing new behaviour.

  The SIGKILL went in to stop a daemon surviving a soft reboot and
  holding its port against the next generation. That cause is fixed
  properly in this same release — `SoftReboot` never swept the old
  userspace at all — so the hard kill is no longer buying anything.

  It was costly, and on every stop rather than only on soft reboots.
  Reaching that branch means the service's own stop procedure ran and
  *succeeded*: `nginx -s quit` returned, so nginx had begun draining
  connections. SIGKILL on top discarded the drain and made `ExecStop`
  decorative, and a daemon that flushes state on exit lost the flush.

  Force still arrives for a daemon that ignores TERM: the stop-timeout,
  10s by default, escalates to SIGKILL and sweeps the cgroup tree. If
  you were relying on the immediate kill, set `term-signal = KILL` on
  that service to ask for it explicitly.

### Fixed

- **Signals in log lines read as the config spells them.** `%v` on a
  signal gives the strerror description rather than the name, so SIGKILL
  rendered as "killed" and SIGTERM as "terminated" — a stop timeout
  logged `sending killed`, which is both ungrammatical and vague about
  what was sent. Seven operator-facing messages had it.

  The bare form is deliberate rather than a compromise:
  **slinit-service**(5) documents `term-signal` as defaulting to *TERM*,
  so the word in the log is now the word in the service file. A test
  reads every source in the package and fails on an operator-facing
  message that formats a signal with `%v`, or a wait status raw, naming
  the file and line.

  This is the other half of v3.2.0's reporting fix. That release
  corrected the packed exit status and left the signals, because the
  work went in on a branch that `main` only partly took — the released
  v3.2.0 has the first half and not this one.
## [3.2.0] — 2026-10-13

A minor, for one fix, because of what the fix changes about timing
rather than about correctness. Found reconciling dinit upstream
`ef992a4..96da7a8`, where three commits guard the same transition.

### Changed

- **A stop is no longer finished until the stop-command is.** The main
  process exiting is not the same event as the stop having completed: a
  stop-command is commonly written to kill the daemon and then clean up
  after it, so when slinit saw the main process go, that cleanup was
  still in flight — and it reported the service STOPPED anyway.

  Measured before the fix: a stop-command that killed the process and
  then slept five seconds reported STOPPED for the whole five, with its
  cleanup marker still absent, leaving dependents and shutdown free to
  proceed as though the work had been done. It is the other half of the
  orphaned-daemon problem `--fast` caused in v2.3.9.

  **Compat.** `slinitctl stop` on such a service now returns when the
  stop-command finishes rather than when the main process dies, and a
  shutdown takes as long as the slowest stop-command still running —
  bounded by that service's `stop-timeout`, which now actually governs
  it. A script that stopped a service and moved straight on will see
  the delay it was previously skipping. Nothing to change if the wait
  is wanted; if it is not, the stop-command is doing work that belongs
  somewhere else, or `stop-timeout` is the knob for bounding it.

  This is **why the release is a minor rather than a patch**, and the
  reasoning is in STABILITY.md's History. By the letter of the rules it
  is a bug fix — STOPPED meant stopped, `stop-timeout` is documented as
  bounding the stop — but the policy's own test is whether a setup
  could be relying on the old behaviour, and a timing-sensitive caller
  could be.

### Fixed

- **The stop-command's monitor goroutine never took `queueMu`.** It
  wrote `stopPID` and read `pid` while the state machine read them
  under the lock — the same unlocked-shared-state shape as the three
  map races that have killed PID 1 in this project's history.

- **A stop-command's exit status is reported in a form someone can act
  on.** `ERROR: ... stop-command exited with status 256` names the
  packed wait status, not the exit code — 256 is exit code 1, and 5
  would have read 1280. The same line also announced "sending signal"
  whether or not one followed, which this release's own change made the
  usual case rather than the occasional one. It now reads
  `stop-command failed (exit code 1)`, and the signal is logged where
  it is actually sent, with the pid.

- **A wedged stop-command is now bounded by `stop-timeout`.** It was
  not, once the transition started waiting for it, and the reason is
  worth recording because it is structural rather than an oversight:
  the process timer is read only by the main process's monitor, which
  returns together with the process it monitors. So after the main
  process exits nothing reads that channel at all, and guarding the
  timer cancellation — which is how dinit fixes this — achieves nothing
  here. The stop-command's own monitor carries its own timeout instead,
  since it is the goroutine still running.

### Known

- Two upstream commits from this reconciliation are **not yet
  examined**: one on restart-limit checks and one removing a queue
  flush from smooth recovery. A coarse probe showed slinit bounded
  rather than spinning on repeated dependency crashes, so there is no
  known loop, but the limit semantics are not pinned by a test.

## [3.1.10] — 2026-10-13

A patch, and a small one: output is unchanged, there is simply less work
behind it.

### Fixed

- **`slinitctl status` no longer asks `show` about a skip that cannot
  exist.** The skip lookup added in v3.1.7 fired for any service that is
  STARTED with no process, described at the time as "the only shape a
  skip can take". It is also the shape of **every `internal` service**,
  so each `status` of a milestone spent a round-trip asking a question
  whose answer was already known — and the answer was known because only
  `process`, `scripted` and `bgprocess` evaluate predicates at all, so
  an `internal` or `triggered` service can never have been skipped.

  The lookup is now gated on the service type, which the status reply
  already carries, so the extra round-trip happens only where a skip is
  possible.

  Found in a performance run against a live system rather than by
  reading: `status` on the v7 path reported 2.34ms against 1.15ms for
  the v5 path on the same service, and the benchmark's subject was
  `boot`. Roughly half the gap was this.

  The rule is pinned by a test across all five service types, because
  the interesting failure is the other direction: if `internal` or
  `triggered` ever start evaluating predicates, the gate would silently
  hide a real skip. The test fails instead of the report going quiet.

### Known

- **The perf suite's `slinitctl` cases carry a ~0.9ms floor** that is
  process spawn, not daemon work. `ctl-version`, the cheapest verb
  there is, measures 1.06ms; the one case that does not spawn
  `slinitctl` at all — on-demand socket activation — measures 0.17ms.
  About a third of the suite sits within 0.3ms of that floor, so those
  cases cannot detect a daemon-side regression smaller than the spawn
  cost. The v7-versus-v5 gap above was visible precisely because it was
  larger than it.
- Two perf cases still cannot support a conclusion either way.
  `rss-scaling` reports negative deltas from a single sample while
  admitting ±2MB of noise, and `journal-scan-vs-size` reports +0%
  because its premise is unobservable: the event ring is already full at
  4096 entries, so pumping more through it changes nothing.

## [3.1.9] — 2026-10-12

### Fixed

- **`slinit-inetd`'s man page was not installed.** `doc/man/Makefile`
  enumerates its pages rather than globbing the directory, so the page
  added with the binary in v3.1.6 rendered but never shipped — every
  other `cmd/` binary had one in the package and this one did not.
  Caught by diffing the man sources against what landed in the
  distribution rootfs while building the v3.1.8 ISO, which is the only
  place the omission is visible: the source tree, the test suites and
  `make -C doc/man` were all happy.

## [3.1.8] — 2026-10-12

A concurrency audit of the state that lives inside PID 1, prompted by a
pattern rather than a bug report: **three of slinit's four recorded
kernel panics are the same mistake.** Shared state on a daemon
singleton, mutated from one goroutine per control connection, with no
lock — `DirLoader.loading` (v2.2.7), the per-service `extraEnv` map
(v3.0.x), `AddDep` (v3.0.x). Each was a Go runtime `fatal error:
concurrent map read and map write`, which is unrecoverable, and slinit
is PID 1, so the kernel panicked. All three were found *after* they
killed a machine.

A patch: one bug fix on a path that could panic PID 1, plus tests and
CI. Nothing that already works changes behaviour.

### Fixed

- **`sharedLogMuxes` had no lock at all.** The map is written from the
  loader (on a service load) and read from the start path, which are
  different goroutines — one per control connection for the first, the
  state machine for the second. Called concurrently it fails in 7ms with
  the fatal error above, and the race detector reports two distinct data
  races.

  Whether an outer lock happened to serialise every pair of callers was
  not the thing to rely on: all three panics above were accidentally
  safe until a new caller appeared. The map is touched once per load and
  once per start, so a mutex costs nothing against a failure mode that
  costs the machine.

  Creating a mux is now atomic too. Two concurrent first-callers could
  each build one and have one silently dropped, leaving its producers
  writing into a sink nothing reads. `Close` runs outside the lock,
  since draining a mux should not block every service start that wants a
  different logger.

### Added

- **CI runs the unit suite on every push, with the race detector.** It
  did not run it at all: the functional, perf and fuzz tiers ran, while
  `go test` lived only in the release-event workflow. A push could break
  all 2600-odd tests — including every concurrency guard — and CI would
  stay green.

  `-race` is on because it is nearly free, measured at 133s against 114s
  without on the whole tree. There is no version of that trade worth
  taking the other way when the failure it catches costs a machine. The
  explicit test timeout is because a lock-ordering mistake deadlocks
  rather than failing, and a hung test that burns the runner budget
  tells you less than a stack dump.

- **Concurrency tests for the shared state on `ServiceSet` that had
  none**: the global environment (five fields kept in step, mutated by
  `setenv`/`unsetenv`/`reset-env` and read by `getallenv-global` and
  every service start), the name registry and alias map, and the
  propagation and transition queues.

  Each guard was checked by reintroducing the bug rather than by reading
  the code, which mattered: the existing `env_race_test.go` covers the
  *per-service* environment and passes with the global environment's
  mutex removed entirely, because it never touches that state.

### Known

- **A shell storm against the running daemon cannot catch this class of
  bug**, which is worth knowing before writing one. Functional case 241
  drives eight concurrent clients through the real control protocol over
  every mutating verb, and it passed every assertion with the global
  environment's mutex deliberately stripped out. One `slinitctl`
  invocation is a fork, an exec, a connect and a round-trip, so a shell
  loop produces a few hundred operations that almost never overlap
  inside the daemon — process spawn dominates and contention is
  microscopic. The case stays as a daemon-survival smoke test with that
  negative result recorded in its header; contention has to be
  manufactured in Go, where it happens.
- **`consoleQueue` is vestigial.** `AppendConsoleQueue` and
  `PullConsoleQueue` have no callers anywhere, so nothing ever adds to
  the queue and the one live function on it always walks an empty slice.
  Left in place, since removing dead code is its own change, but
  recorded so the next audit does not spend time on it.
- The audit's sweep for shared state over-reports: most structs with a
  map or slice field and no mutex are request and response values, not
  long-lived state. `ServiceSet` is now covered; the useful narrowing
  for next time is long-lived daemon singletons mutated from more than
  one goroutine.

## [3.1.7] — 2026-10-12

Two of v3.1.6's three `Known` entries, closed. The third is not a defect
and now says so.

A patch: one additive report line and a registry annotation. Nothing
that already works changes behaviour.

### Added

- **A skipped service now says so.** A start skipped by an unmet
  `condition-*` still reports `State: STARTED` — that is systemd's
  `ConditionXXX` semantics and is deliberate, since an unmet condition
  means "nothing to do" rather than "failed" — but nothing named the
  skip: not the state, not `show`, not the journal, so the only way to
  tell a skipped service from a trivially successful one was whether its
  command had run. `slinitctl status` gains a `Skipped: yes (reason)`
  line and `show` gains `StartSkipped` / `StartSkipReason`.

  The reason is the predicate's own words, so the line names *which*
  condition skipped it rather than only that one did. The flag had been
  tracked internally the whole time and simply never surfaced. `status`
  reads it from `show` rather than widening the status wire, and only
  when the service is STARTED with no process — the only shape a skip
  can take — so an ordinary `status` pays no extra round-trip.

- **`SourceLaunchd` in the feature registry**, so the launchd-derived
  directives and the new opcode carry provenance in `doc/features.md`
  instead of its auto-placeholder.

  v3.1.6 described this as seven items needing a backfill. That was
  wrong, and checking it is what produced the `Known` entry below.
  **Five** of the ports are registry-visible and are annotated.
  **`restart` stays attributed to dinit**: the directive is dinit's and
  only its new *on-success* value comes from launchd, so re-sourcing the
  whole directive would be a worse answer than leaving it.

### Known

- **The feature registry has no notion of predicates.** None of the 40
  `condition-*` / `assert-*` predicates appear in `doc/features.md`,
  because `discover.go` reads the settings table and the opcode list and
  never `PredicateKindByName`. So `condition-network-online` cannot be
  annotated at all — `TestReconcileNoOrphansAgainstReal` rejects the
  entry as an orphan, which is that guard working. Giving predicates a
  `KindPredicate` and a discovery pass is its own change, and it is
  about all 40 of them rather than about any one port.
- **`start-on-mount` = *yes* firing during boot stays**, and is not a
  defect: it is exactly what launchd's boolean means, and changing it
  would make *yes* mean something upstream does not. Use the path form.

### Note

Regenerating `doc/features.md` needs `--group-by=source`, as the
committed file's own header says. The default grouping produces a
different, shorter document.

## [3.1.6] — 2026-10-12

**The launchd backlog, closed.** launchd-842.1.4 — Apple's last
open-source drop — was triaged against all 78 of its plist keys in
v3.1.5's cycle; seven items came out of it worth building and two worth
refusing with a reason. All nine are settled here, in eleven commits.

**A patch, not a minor**, and the reasoning is worth stating because
eight of the eleven commits add a directive. Every one of them is
additive in the sense STABILITY.md requires: the new directives did not
exist, so no service file can have been using them, and the new load
errors they bring are reachable only through them. Nothing that already
works changes behaviour. The one thing that would have forced a minor —
a new always-running watcher in PID 1, which every installation would
have paid for whether or not it used the feature — was fixed rather than
shipped, and is described under `Fixed`.

### Added

- **`socket-accept` = *yes*** runs one instance of a service per
  accepted connection, with the connected socket on stdin, stdout and
  stderr. This is inetd's `nowait`, launchd's `InetdCompatibility` with
  *Wait* false, and systemd's `Accept=yes`. The accept loop lives in a
  new helper, **`slinit-inetd`**(8), not in slinit — which is also where
  launchd puts it (`launchproxy`(8)), and matters more here because
  slinit may be PID 1: a per-connection process lifecycle inside the
  code that supervises the system is the shape that once turned a
  concurrent-map race into a kernel panic. A service with the directive
  refuses to start when the helper is absent, since being handed the
  listener instead is a different protocol, not a degraded one.
  `--max-concurrent` defaults to 64 because an unbounded fork per
  inbound connection costs the whole machine, not one service.
- **`start-on-mount`** starts a service when a filesystem is mounted
  (launchd `StartOnMount`). `yes` keeps launchd's boolean meaning — every
  mount, which is noisy — and an absolute path is the useful form. It
  cannot be a `start-on-path-*` variant: mounting creates no directory
  entry, so inotify produces no event for it at all.
- **`socket-multicast-group`** joins a multicast group on a datagram
  listener after bind (launchd `MulticastGroup`), for a service that must
  receive mDNS or SSDP without doing the join itself. A literal address
  must match the listener's family and a non-`udp:` listener is a load
  error, where launchd leaves both "undefined" — a socket that failed to
  join is indistinguishable from a working one.
- **`condition-network-online`** is launchd's `KeepAlive{NetworkState}`
  definition verbatim: a non-loopback interface, up, with an IPv4 or IPv6
  address. It is not reachability, and it is evaluated at each start
  rather than continuously, so it means "do not start without a network"
  rather than "stop when the network drops".
- **`standard-input-file`** puts a file on fd 0 (launchd
  `StandardInPath`).
- **`restart` = *on-success*** restarts only after a clean exit, the
  inverse of `on-failure`.
- **`slinitctl rusage self|children|<service>`** reports resource usage
  (launchd `launchctl getrusage`), as `Key=Value` lines like `show`. The
  per-service scope has no launchd equivalent and reads `/proc`, because
  `getrusage` can only report a process's own usage or that of children
  already reaped. **Seven of struct rusage's sixteen fields are
  unmaintained on Linux and are omitted rather than printed as zeros** —
  a zero that was never measured cannot be told from a real one. New
  control-protocol command 68 / reply 120; `CPVersion` stays 7.
- **`stderr-logfile-max-size`, `-max-files` and `-rotate-time`** give
  stderr its own rotation policy instead of inheriting stdout's. Setting
  them without `stderr-logfile` is a load error rather than three
  directives that are stored and never read.
- **`--pidfile`** on the daemon, written atomically and removed on a
  clean exit.
- **`StartOnMount` in `slinitctl show`**, alongside the existing
  `StartOnPath`.

### Fixed

- **The mount watcher no longer polls when nothing uses it.** As first
  written it re-read `/proc/self/mountinfo` every second for the life of
  the system regardless of configuration — 249us per read, so 0.025% of
  a core, small but not zero and not something to hand people silently.
  It now blocks until a service registers, which also stops the
  wildcard form firing for the filesystems the boot sequence mounts.
- **The mount watcher closed its file while the poll loop was using the
  descriptor.** Found by the race detector. Closing an fd another thread
  is polling is wrong rather than untidy: the number can be reused by
  the next open, and the poll then watches an unrelated file.
- **`slinit-immortal-convert` defects found by running it on immortal's
  own `example/*.yml`.** One produced output that could not start at
  all — a bare `cmd:` relies on `PATH`, which slinit does not search —
  while `slinit-check` had been warning about it the whole time. Its
  warnings now print by default.
- **Four binaries were shipping without SLSA provenance.** The release
  workflow's matrix is maintained by hand and had drifted to 41 entries
  against 46 Go commands; `slinit-fstab-decode`,
  `slinit-immortal-convert`, `slinit-killall5` and
  `slinit-sysvinit-convert` were missing. The count in the comment is
  now the check against `ls -d cmd/*/ | wc -l`.

### Known

- **A service skipped by an unmet `condition-*` is not visible as
  skipped.** It reports `State: STARTED` — systemd's `ConditionXXX`
  semantics, where an unmet condition means "nothing to do" rather than
  "failed" — and no journal line names the skip either, so the only way
  to tell a skipped service from a trivially successful one is whether
  its command ran. Found while testing `condition-network-online`; not
  changed here, because making it visible is a reporting change rather
  than part of a predicate port.
- **`pkg/features/provenance.go` has no launchd source**, so all seven
  items above fall through to its auto-placeholder. Adding one means
  backfilling the set, which belongs in its own change.
- **`start-on-mount` = *yes* fires during boot**, for each filesystem
  the boot sequence mounts after the watcher starts watching. That is
  what launchd's boolean means; use the path form.

## [3.1.5] — 2026-10-11

**No product code changed** — nine files, all under `tests/`, as in
v3.1.2 and v3.1.4. Eight commits, almost all of them about one thing:
performance figures that could not mean what they appeared to mean, and
what it took to make them mean it.

### Fixed

- **Every before/after and A-vs-B figure in the perf suite now brackets
  both of its arms.** They were measured sequentially, so anything that
  drifted between them landed entirely in the result. Three cases
  produced impossible numbers from this — `790` reported 0.71x (adding
  100 services making `list` faster), `750`'s status arm 0.85x, and
  `160` swung from -36% to +51% on a quantity that cannot change at
  all. The worst `790` run read before=1.839 ms against after=1.298: the
  baseline was the outlier, taken just as `750` finished unloading 35
  services ahead of it.

  Each arm is now measured on both sides of the other, interleaved, and
  the two readings are printed with their disagreement — so a figure
  states its own error bar instead of leaving a reader to infer one.
  `750`'s status ratio went from 1.05x/0.99x/1.20x/1.05x/0.85x to
  1.01x/0.99x/1.02x/0.98x with the baseline pair agreeing to 1-3%, which
  makes it a real result for the first time: status cost does not grow
  with dependency depth.

- **The estimator is each arm's minimum, and only for latency.** Latency
  has a hard floor, so contamination is one-sided — an interrupted
  sample is slow, never fast — and a mean splits the difference with the
  contaminant, which is how a true delta of zero printed as -18%.

  Taking the minimum on *one* arm proved worse than on neither: a
  minimum of two readings is outlier-free while a single reading is not,
  so `750`'s ratio rose to 1.25x where the symmetric form reads ~1.0x.
  An asymmetric estimator manufactures the effect the case exists to
  rule out.

  And the rule does **not** generalise to levels. `140`/`141` measure
  RSS, which has no floor — the GC releases pages — so a low sample is
  as ordinary as a high one and a minimum would read every sweep as a
  saving. Both cases keep an exact single read, after a median of five
  reads 200ms apart was tried and reported a spread of 0%: PID 1's
  VmRSS is exactly constant at rest, fifteen reads over thirty seconds.

- **`750` had been timing an error reply for its whole life.** It built
  a 100-deep dependency chain; `MaxDepDepth` is 32, so the tip never
  loaded, `slinitctl start` answered "service could not be loaded", the
  case discarded that output and timed `slinitctl status` against the
  same error. An error is cheaper than a real status, which is why the
  100-deep figure beat `560`'s 10-deep one every run. It is now
  `750-deep-chain-depth`, builds depth 4 and 31, and checks the tip's
  start instead of discarding it.

  Its second measurement is new, because `status` cannot show an
  O(depth) dependency walk: it renders one service's own fields and its
  journal tail and traverses nothing, checked against the running
  daemon. The walk is measured where it happens — the cold start of the
  chain, 3.3x-4.1x for 7.8x the depth.

- **`080`'s unexplained 3x swing was ring occupancy.** Labelling the top
  of the curve with the count actually served, discovered rather than
  hardcoded, closed a question that had stood for a day: a run on a
  loaded desktop printed `N1987_ring_capped` at 7.4 ms against ~18-19 ms
  for 4096 entries. The figure tracks how full PID 1's ring is, and the
  ring is only full on a box that has been up long enough to fill it.

  The previous note asserted occupancy was *not* the cause "since the
  ring was full in each case, measured". It was full when it was
  measured — at moments other than the runs being explained. Checking a
  quantity at a different moment from the measurement it is meant to
  explain proves nothing about it.

- **Two perf cases had been skipping since v2.2.7 on a bug that release
  fixed.** `580` and `600` gated themselves behind
  `SLINIT_ALLOW_DISRUPTIVE=1` citing a PID-1 panic that `cfe16ab` fixed,
  so the only integration-level guard for a kernel panic stopped running
  the moment it became able to pass. Verified on the target first, then
  ungated.

- **`115-protect-hostname` carried an assertion that could not fail.**
  Both branches of its `case` printed OK, so when CI caught the seccomp
  filter genuinely missing — mode 0, and a hostname the guarded service
  had changed — the case printed "OK: seccomp installed" on the evidence
  that it was absent. Empty stderr cannot distinguish the outcomes
  either way: the deny action is SIGSYS, so a blocked `hostname` is
  killed and prints nothing, and a working filter yields "Bad system
  call", never a permission error.

  The probe now reports its own Seccomp/NoNewPrivs and whether
  sethostname succeeded from inside the service, as `81-hardening`
  already did; the external /proc read stays as INFO so a disagreement
  between the two is visible.

- **`202-journalctl-identifier-filter` depended on boot-era journal**,
  and **`89-slinit-fstabinfo`'s acceptance copy** asserted behaviour
  OpenRC does not have. Both detailed in v3.1.2's entry; the second
  halves landed here.

### Known

- **Why the seccomp filter was missing in that CI run is still
  unidentified.** Every seccomp install path in slinit-runner returns
  its error, so a failed install stops the service rather than running
  it unprotected, and `protect-hostname` is inside `hardeningActive()`,
  so a missing runner fails closed too. Neither explains a *started*
  service with mode 0. The instrumentation means the next occurrence
  arrives with its cause attached; it does not prevent one.

- **`140` cannot resolve an RSS leak below about 2 MB.** Its delta has
  been measured from -72 to +2184 kB, and neither sampling noise nor an
  unsettled daemon explains the range — PID 1's RSS is exactly flat at
  rest, and the widest readings came from a daemon with zero thread and
  peak deltas. What is left is where the Go GC leaves the heap after
  2500 requests. The leak question belongs to `141`'s curve shape
  instead, and `peak_delta`/`thread_delta` plus PID 1's uptime are
  printed so an unsettled reading is identifiable.

- **`160`'s premise remains untestable on this path.** Its measurement
  is now stable (+1%, -5%, +4% across runs, which is the correct answer)
  but the ring it reads is capped, so the total size it claims to vary
  cannot change. A real size-scaling test needs the on-disk journal
  `slinit-journald` writes, where the file does grow.

## [3.1.4] — 2026-10-10

**No product code changed.** Two commits, both under `tests/`. As with
v3.1.2, the reason to cut it is what the tests were hiding.

### Fixed

- **Three performance cases reported more work costing less**, which is
  the only reason anyone looked at them. Each was broken differently:

  * **`750`** built a **100-deep** dependency chain. `MaxDepDepth` is
    32, so the tip never loaded: `slinitctl start` answered "service
    could not be loaded", the case discarded that output, and then timed
    `slinitctl status` against the same error reply. An error is cheaper
    than a real status, which is why the 100-deep figure beat `560`'s
    10-deep one on every run — 1.824 ms against 2.192, then 1.378
    against 2.296. For its whole life the case measured a failure path.

    It is now `750-deep-chain-depth`, since the old name claimed a depth
    that cannot exist. It builds depth 4 and depth 31 in one run and
    reports ratios, so both arms are measured under one set of
    conditions rather than across two cases at two times, and it checks
    the tip's start instead of discarding it.

    The second measurement is new, because `status` cannot show an
    O(depth) dependency walk: it renders one service's own fields and
    its journal tail and traverses nothing — checked against the running
    daemon. So status is measured as the claim it can support, that its
    cost does not grow with depth (**1.05x for 7.8x the depth**), and
    the walk is measured where it happens, the cold start of the chain
    (**3.41x for 7.8x**, sub-linear).

  * **`790`** timed one `slinitctl list` on each side of provisioning
    100 services. A single sample of a ~1.2 ms command cannot carry a
    ratio: it reported 1.06x on one run and 0.87x on the next, and
    0.87x says adding 100 services made `list` faster. Medians of
    warmed-up runs give **1.00x**, which is believable and is itself a
    result.

  * **`160`** is the one the first diagnosis got wrong. Its -17% was
    attributed to a cold "before" against a warm "after"; the delta
    survived warm-up and tripled samples almost unchanged, at -14%. The
    real reason is that the case cannot observe what it varies:
    `slinit-journalctl` reads PID 1's ring, that ring is capped at 4096
    entries and already full on any box that has been up a while, so
    emitting 5000 more **replaces** contents rather than growing
    anything. Entry length is identical either side, measured.

    The measurement is now stable enough to mean something — both
    medians are of nine warmed reads — but **the premise is not fixed**,
    and the case says so. A real size-scaling test has to read the
    on-disk journal `slinit-journald` writes, where the file does grow,
    rather than a ring that cannot.

- **`560`'s comment claimed `status` "walks the full chain".** It does
  not. Corrected, and it now points at `750` for the depth comparison.

- **`202`'s comment claimed a scripted service "settles back to
  STOPPED"** after its command completes. It stays STARTED — checked
  against the running daemon. The case never depended on it, so nothing
  behaves differently, but a wrong comment in a test is how the next
  reader learns the wrong thing: the musl claim in `build-vm.sh` sat
  there for months and cost a release to unwind.

- One median implementation in the perf prelude, used by
  `perf_run_iters` and by the new `perf_median_ns`. Three copies of that
  awk had accumulated, and a median that disagrees with itself between
  cases is worse than none.

### Known

**"Faster with more load" is physically impossible, so it is a free
oracle — and nothing watches for it.** It is what exposed a case that
had been timing an error reply through years of green runs. Two habits
follow: scan performance output for ratios below 1.0 and negative deltas
before anything else, and never discard a setup command's exit status,
which is precisely what hid the unloadable chain.

## [3.1.3] — 2026-10-10

One commit: `follow-pid`, the last of the immortal adaptations. Purely
additive — no existing behaviour changes.

### Added

- **`follow-pid`**=*path* on **type = bgprocess**: supervise a process
  slinit did **not** start, named by a pid file somebody else writes.
  `command` becomes optional, and the start attaches instead of
  launching.

  The supervision is the one bgprocess already had, not a new watcher.
  slinit has never been the parent of a forking daemon either, so the
  poll that serves it already notices a zombie — `kill(pid, 0)` cannot
  tell one from a running process — and compares `/proc` start time so a
  recycled pid is not taken for the original. immortal's reference
  implementation polls `/proc/<pid>` and nothing else; what was borrowed
  is the shape, not the code.

  Four decisions that could each reasonably have gone the other way:

  * **A missing or stale pid file waits** for **start-timeout** rather
    than failing. Both are indistinguishable from a file about to be
    written, which is the normal case when slinit is asked to follow
    something started later in the boot, and the only honest way to tell
    "about to appear" from "never" is to wait. A launched bgprocess still
    fails fast on the same result, because there the daemon was just
    forked and a dead pid means it died.
  * **The stop signals the adopted process's group only if that process
    leads it.** For a daemon slinit launched, the group is one slinit set
    up, and signalling it is how a forking daemon's workers stop with
    their master instead of being orphaned. slinit did not create an
    adopted process's group, and if the process is not its leader the
    group belongs to whoever started it — plausibly an interactive shell
    whose job a service stop must not kill. **signal-process-only** = yes
    still forces the narrow behaviour either way.
  * **`command` and `pid-file` are rejected**, not quietly ignored.
    immortal's launch-then-follow — run the command, and on its exit read
    the pid file again — is deliberately not implemented: the capability
    asked for was supervising a process slinit did not start, and that is
    one semantic rather than two.
  * **The exec-time directives do not apply** to an adopted process,
    whose credentials and file descriptors were fixed by whoever started
    it: the credential, cgroup, resource-limit and hardening settings,
    and the log settings that need slinit to own its stdio. They are
    accepted without effect. That is documented rather than enumerated in
    the loader, because the list lives in `pkg/process` and a copy of it
    would drift the first time one is added.

  When the adopted process exits, the configured **restart** policy
  applies; with nothing to launch, a restart means reading the pid file
  again and waiting for a live pid to appear in it.

- `slinit-check` no longer warns "no command specified" for a follow-pid
  service. It exempted **internal** and **triggered**; following is the
  third case with nothing to exec.

### Fixed

- **`BGProcessService.PID()` was a data race.** It read `daemonPID`
  without holding `queueMu` while `monitorDaemon`'s termination path
  wrote it under the lock. `ProcessService` has carried an atomic mirror
  for exactly this since the status-struct audit; bgprocess had the same
  shape and not the fix. `go test -race` reports it as soon as anything
  polls `PID()` across a daemon exit, which is what the new restart test
  does — it was found by writing the test, not by reading the code.
  Mirrored now, published at all five assignment sites of
  `daemonPID`/`launcherPID`.

## [3.1.2] — 2026-10-10

**No product code changed in this release.** Five commits, all under
`tests/`, and the reason to cut it is what they found rather than what
they altered: `mlockall =` had never worked in the functional VM, and
the case covering it had reported PASS for its whole life.

### Fixed

- **`mlockall =` now works in the functional VM, and its case measures
  the service.** Four separate things had to be true for this to stay
  hidden, and only one of them was the bug:

  1. `cpio -o` ran unprivileged and recorded the **build user** as the
     owner of every file in the rootfs. slinit-runner refuses to preload
     a library a normal user could replace into a service that may run
     as root, so it refused with `not owned by root`, returned exit 2,
     and the service went STOPPED about three seconds after start. That
     was the bug. `cpio -o -R 0:0` records root instead — cpio cannot
     chown as a normal user, but the owner written into the archive is
     only metadata.
  2. The case measured **slinit-runner**, not the service. The PID slinit
     reports is the forked child, which is the runner until it execs,
     and the runner calls `mlockall(2)` on itself. Being a Go program,
     that locks its whole runtime arena: `VmLck=1227496 kB` against
     `VmSize=1227528 kB`, 32 kB apart, on a VM with 217 MB of RAM. The
     case sampled at t~0, saw 1.2 GB, and asserted the service's memory
     was locked. Both cases now wait for `comm` to stop being
     `slinit-runner`. The functional case reads **1628 kB** now, and the
     acceptance case on real hardware reads 2624 kB.
  3. The library had been built for the host's libc rather than the
     rootfs's — fixed in v3.1.1, which is why that release could not see
     past it.
  4. The PID wait was five tries at 0.2s, so under CI's TCG emulation it
     gave up before the service appeared and printed an empty value as
     though the feature were broken — also v3.1.1.

  **Nothing was ever wrong on a real target.** Probed against the
  installed package on the proving-ground VM: `comm=sh`, VmLck 2624 kB of
  VmSize 2660 kB, the library mapped five times, `LD_PRELOAD` pointing at
  it and `SLINIT_MLOCKALL_PID` equal to the service's own pid. The xbps
  package installs root-owned, so the check that killed the test VM never
  applied there.

- **This resolves v3.1.1's `Known` section.** That entry said the lock
  did not come from the preload and that what did was unestablished. It
  came from the runner locking its own address space, read off the wrong
  process. The section was right that the documented mechanism was not
  producing the number.

- **Two performance cases had been skipping on a bug fixed nine releases
  earlier.** `580-parallel-lifecycle-4` and
  `600-status-under-massive-lifecycle` gated themselves behind
  `SLINIT_ALLOW_DISRUPTIVE=1`, citing a PID-1 panic on v2.2.6 that
  `cfe16ab` fixed in v2.2.7. So the only integration-level guard for a
  kernel panic stopped running at the moment it became able to pass.
  `ssh/README.md` already said "Fixed in v2.2.7" in the same section that
  described them as gated — nobody had to discover anything; the gate
  just never got retired. Verified on the target first (580 at median
  4.5 ms, 600 at status p99 5.1 ms, `/proc/1/stat` starttime unchanged
  either side), then ungated.

- **`202-journalctl-identifier-filter` depended on boot-era journal.** It
  probed getty-tty1's boot STARTED event, and PID 1's journal is a
  4096-event ring. After a performance run the ring held none of boot:
  the oldest surviving entry was a throwaway service timestamped 95
  minutes after it. The case then fails on every run until the box
  reboots, which reads as flakiness and is not. It now emits its own
  event. Its `-T` assertion was worse than fragile — it excluded
  `kernel` and looked for a boot-time XFRM line, so after the ring turned
  over it passed while testing nothing.

- **`89-slinit-fstabinfo` asserted behaviour OpenRC does not have**, in
  the acceptance copy this time. `--passno /home` prints /home's passno
  and then every entry's, because `fstabinfo.c`'s plain form does not set
  `filtered` and the later `else if (!filtered)` appends the whole table.
  The functional copy was corrected in v3.1.1 without noticing the twin.

### Known

**The runner's self-`mlockall` is a capability probe that never releases.**
It exists so a service that cannot be locked fails fast with a reason,
which is worth keeping, but `execve` discards the lock, so until then it
leaves around 1.2 GB of a Go runtime arena in `locked_vm` on every
`mlockall =` start. It is also what let two test cases disagree about the
same working feature, in opposite directions, depending on when they
sampled. Calling `munlockall(2)` straight after the probe keeps the
check and drops both problems; it is not in this release because it is a
change to the runner and this one is tests only.

## [3.1.1] — 2026-10-10

Two commits on `mlockall`, and the correction of what CI was actually
reporting about it — which turned out to be none of the things the
investigation started with.

**Why a patch, and where it is arguable.** The runner now refuses to
start a service whose `mlockall` preload it cannot honour, and
refusing-to-start is the kind of change the hardening fail-open fix was
called a minor for. The difference claimed here is that only a service
whose memory was *never actually being locked* can be affected: the
preload it needed could not load, so it was running unlocked and silent.
Nothing that worked stops working. It is under `Changed` with a Compat
note all the same, and STABILITY.md's History records the reasoning so
the next reader can disagree with it.

### Changed

- **A service whose `mlockall` cannot be honoured no longer starts.**
  slinit-runner preloads `libslinit-mlock.so` to call `mlockall(2)`
  inside the service, because locks do not survive `execve(2)`. Its
  checks already refused everything that makes `LD_PRELOAD` a no-op — a
  static target, the wrong ELF class or machine, setuid, file
  capabilities — and left out the libc each side names, which is the one
  that bites when the library is packaged on one distribution and the
  service runs on another.

  **Compat.** On a system where the library and the service disagree
  about libc, a service with `mlockall =` used to start and run
  unlocked; it now fails to start with a message naming both libcs. The
  fix is to build the library for the libc the services use. If the
  service genuinely does not need locked memory, drop the directive —
  that is the honest spelling of what was happening before.

  This sits deliberately against the runner's own split, which classes
  `mlockall` with the performance knobs that are "reported loudly and
  skipped, since refusing to boot over a lost performance knob would be
  the larger harm". That split is about a *missing runner*. Here the
  runner is present and can see that the lock will not happen, and the
  library itself already treats a failed `mlockall` as fatal — a
  real-time service quietly running unlocked is the failure the setting
  exists to prevent.

### Fixed

- **The preload library was built for the wrong libc in the functional
  VM.** Two comments — in `build-vm.sh` and in `slinit-mlock.c` —
  claimed that "musl's loader maps glibc's `libc.so.6` onto itself". It
  does not: musl answers `DT_NEEDED` for `libc.so` and
  `libc.musl-<arch>.so.1`, and base Alpine ships no `libc.so.6` at all.
  A host-built library therefore carried an unsatisfiable dependency,
  `ld.so` skipped the preload with a warning, and the service ran
  unlocked.

  The image build now compiles it for the rootfs's libc — `musl-gcc`,
  `x86_64-linux-musl-gcc` or `zig cc -target x86_64-linux-musl` — and
  installs nothing when it has none, rather than installing something
  that cannot load. CI gained `musl-tools` so it builds the real thing
  instead of skipping the case.

  A freestanding build would avoid the question and is not possible:
  `setenv`/`unsetenv` mutate libc's own `environ`.

- **`125-mlockall` reported a broken feature when it had run out of
  patience.** It looked for the service's PID five times at 0.2s — a
  one-second budget, enough under KVM and not under the TCG emulation CI
  runs — and then read `/proc//limits`, printing `RLIMIT_MEMLOCK not
  raised — line=''`. An empty value and a zero mean different things.
  The wait is now off the clock, and a missing PID fails with its own
  message instead of borrowing the words of the assertions below it.

### Known

**The lock does not come from the preload.** Measured in the functional
VM against a control service that omits the directive: without
`mlockall`, `VmLck` is 0 and the limit is the default 8 MB; with it,
`VmLck` is 1.2 GB and the limit is unlimited. So the setting takes
effect. But the library is not mapped in the service and `LD_PRELOAD`
is not in its environment, with either the musl or the glibc build, and
1.2 GB is more memory than that VM has. Something other than the
documented mechanism is locking the pages, and what has not been
established. The changes above are still right — a preload that cannot
load should not be installed or silently tolerated — but none of them
explains this, and it is recorded here rather than left to be
rediscovered.

*Resolved in v3.1.2: the lock was the runner's own `mlockall` on its Go
address space, read off the wrong process — the case was measuring
slinit-runner before it execed. The paragraph above was right that the
preload was not producing the number.*

## [3.1.0] — 2026-10-10

Thirty-eight commits, mostly one sweep: taking each tool and directive
that documented more than it delivered, and making the code match. The
list under `Fixed` is long because that sweep found a lot, and because
most of what it found was silent — a directive that parsed and did
nothing reads exactly like a directive that works.

**Why a minor and not a patch.** Nearly every entry here is a bug fix
by [STABILITY.md](STABILITY.md)'s first rule: the behaviour now matches
what slinit already documented. But several of them change what an
existing, working configuration does — a misspelt capability used to
load, `standard-input-text` used to append, a failing health check used
to be ignored — and that is the test the policy actually applies. They
are collected under `Changed` with what to check. `socket-activation =
on-demand` going from a no-op to a working path is a subsystem arriving,
which the policy also puts in a minor.

**The one exception worth reading first** is under `Security`: a service
whose `run-as` user did not resolve ran as **root**. If you run slinit
as PID 1, that is the entry to check your service files against.

### Changed

Each of these corrects slinit to its documentation, and each can change
what a configuration that works today does. Nothing here is a new
feature; the `Fixed` section below has the detail.

- **A misspelt name in `capabilities`, `capability-bounding-set` or
  `securebits` is now rejected at load.** It used to be accepted and
  dropped, so the service started with less confinement than its file
  asked for.
  **Compat:** a service file with a typo loaded before and will now
  fail to load. Run `slinit-check` over `/etc/slinit.d` before
  rebooting into this version — that is exactly what it is for.

- **`standard-input-text =` replaces rather than appends.** Repeating
  the directive used to concatenate, which no other `=` directive does
  and which the manual did not say.
  **Compat:** a service that repeated the directive to build up a
  multi-line stdin now gets only the last line. Use `+=` to append.

- **A failing health check now stops or restarts the service**, the way
  a watchdog expiry does. It used to be logged and otherwise ignored.
  **Compat:** a service with a `health-check-command` that has been
  failing quietly will now be acted on. Check what your health checks
  actually return before rebooting into this.

- **`slinitctl` exits 2 on a usage error**, which STABILITY.md has
  always promised; it exited 1.
  **Compat:** a script that treats 1 as "usage error" and 2 as
  something else needs a look. A script that only tests for non-zero
  does not.

- **`socket-activation = on-demand` works.** It parsed and did nothing,
  so a service declaring it was started eagerly like any other.
  **Compat:** such a service now waits for its first connection
  instead of starting at boot. If something depended on it being up
  early, say so with `depends-on` rather than relying on the eager
  start.

- **`mlockall`, `securebits` and `tty-vhangup` take effect.** All three
  parsed and did nothing.
  **Compat:** a service asking for `mlockall` now actually locks its
  memory, which consumes it. `RLIMIT_MEMLOCK` is raised to unlimited
  for that service, so a value set by the operator no longer caps it.

### Added

- A user instance also searches **`$XDG_RUNTIME_DIR/slinit.d`** (when
  `XDG_RUNTIME_DIR` is set), after its config directories — the
  user-mode counterpart of `/run/slinit.d`, and where
  `slinitctl --user run` now puts transient services.

### Security

- **A `run-as` user that did not exist made the service run as root.**
  The loader printed a warning, dropped the setting, and the service
  started with slinit's own credentials — root under PID 1. A typo in
  the user name, or a package that forgot to create its user, gave the
  daemon full privileges. An unresolved value is now kept and looked up
  again when the service starts, so a user `slinit-sysusers` creates
  earlier in the same boot still works; if it still does not resolve,
  the start fails. A group that does not resolve is treated the same way
  (it used to fall back silently to the user's primary group).

### Fixed

- **`watchdog-timeout` did not cover a process launched by on-demand
  socket activation.** The watchdog was armed only on the STARTING →
  STARTED readiness transition, which such a launch never makes. It is
  now armed for it too, and a miss kills only the process — the service
  keeps listening, as after any exit.

- **Race in readiness waiting.** The goroutines waiting on a
  `ready-notification` pipe or a `ready-check-command` read the pipe,
  channel and done-channel fields of the service without the lock, while
  a stop or the readiness handler reset them. Found with `-race`; they
  now get their own copies when started.

- **A bgprocess daemon that had exited was still seen as running until
  reaped.** Stop detection polls with `kill(pid, 0)`, which succeeds on a
  zombie, and a daemon is reparented away from slinit, so whether it is
  reaped promptly depends on another process — under a user instance or
  in a container, often not. Each poll that found the zombie added a
  second to the stop. A zombie now counts as terminated. This was also
  the cause of the intermittent `TestBGProcessServiceWithDependency`
  failure.

- **Companion tools:**
  - `slinit-supervise-daemon` ignored SIGTERM/SIGINT after forwarding a
    SIGHUP, until the daemon exited (it blocked on the daemon instead of
    returning to its signal loop), and that exit then skipped the respawn
    rate limiter. And a SIGHUP that arrived while it waited out a respawn
    delay made it exit like SIGTERM; with no daemon to forward to, it is
    now ignored.
  - `slinit-fstabinfo` now selects entries exactly as OpenRC's
    fstabinfo does: each `--fstype` and `--passno OP N` scans the whole
    fstab and adds its matches to one list (a union, in option order,
    duplicates kept); positional mountpoints narrow that list, or stand
    in for it when it is empty; a plain `--passno MOUNTPOINT` is a name,
    not a filter; mount exit codes add up. It used to intersect the
    filters, and with `--fstype` matching nothing it ran `--passno` over
    the whole fstab.
  - `slinit-tmpfiles` `f` / `F` wrote nothing: the argument is now written
    (by `f` only when it creates the file), with the C-style escapes of
    tmpfiles.d(5); `-` still means no argument. `w` takes the same
    escapes.
  - `slinit-sysusers` passed a `UID:GID` ID field to `useradd` whole; it is
    split, and the GID part (number or group name) goes to `--gid`.
  - Both tools let `/run` override `/etc` for the same file name. The
    precedence is now systemd's: `/etc` > `/run` > `/usr/lib`. `--dirs`
    keeps its meaning (later directory wins).
  - `slinit-mount` implements `after:`: a unit that names slinit
    services is set up only once all of them are STARTED, followed over
    the control socket (`-p` / `--socket-path`, default the instance
    slinit-mount runs under). It waits indefinitely, retrying if the
    socket is unreachable; a service stopping later leaves the mount in
    place; reload treats an `after:` change like any other; and the
    daemon no longer exits when every unit is still waiting. It used to
    parse `after:` and ignore it.

- **`standard-input-text =` appended instead of replacing**, and with no
  separator: two `=` lines `a` and `b` gave the service `ab` on stdin.
  `=` now replaces, as for every setting and as `standard-input-data`
  already did; `+=` still appends on a new line.

- **slinit-check warned about every bundle without a `type`** — "no
  command specified for process service". Its secondary checks re-parse
  the file and saw the parser's default type, while the loader (and so
  the daemon) makes such a bundle `internal`. They now judge the type
  the loader settled on.

- **vtty sockets of a user instance, and `attach` as root.** slinit
  always created vtty sockets in `/run/slinit`, which a user instance
  usually cannot write, while `slinitctl attach` looked in `~/.slinit`
  whenever `--system` was not given — so a user instance's vtty did not
  work, and root attaching to a system service had to pass `--system`.
  Both sides now use one rule: `/run/slinit` for the system instance,
  `$XDG_RUNTIME_DIR/slinit` (or `~/.slinit`) for a user one, and attach
  picks the instance the way the control socket does (`-s`/`-u`,
  otherwise root means system).

- **`slinitctl --user run` wrote its service where a user instance never
  looks.** `run` always wrote to `/run/slinit.d`, which only a system
  instance searches (and which an unprivileged user usually cannot write
  to anyway). It now asks the daemon which directories it searches and
  writes to the runtime one among them — `/run/slinit.d` or
  `$XDG_RUNTIME_DIR/slinit.d` — and refuses, listing them, when there is
  none, instead of leaving a file the daemon never reads.

- **slinitctl now checks each command's argument count before
  connecting**, so a missing argument (`slinitctl start`, `setenv x`,
  `add-dep a b`, …) exits 2 even when no daemon is running, instead of
  failing first with the connection error. Argument values are still
  checked once connected.

- **slinitctl exited 1 on usage errors, where STABILITY.md promises 2.**
  Every error went through one exit path, so a script could not tell
  "called wrongly" from "the command failed". Usage errors — an unknown
  command, a bad global option value, a missing or malformed argument,
  no command at all — now exit 2, as the contract and slinitctl(8)
  always said; failures keep 1. An unknown command is also caught
  before connecting, so it is reported as such even with no daemon
  running, instead of as a connection error.

- **A misspelt name in `capabilities`, `capability-bounding-set` or
  `securebits` dropped the whole setting without a word.** The parser
  stored the text and the loader discarded anything it could not parse,
  so one typo left the service without its ambient caps, its bounding
  set or its securebits while the file said otherwise. The names are now
  checked when the file is parsed: the service fails to load with an
  error naming the setting, and `slinit-check` reports it.

  In the same three settings `+=` replaced the previous value instead of
  appending to it, and `securebits` now accepts commas as
  `capabilities` always has (`keep-caps,no-setuid-fixup`, the form the
  old documentation showed, used to be dropped).

  A service file carrying such a typo used to start, quietly
  unconfined; it now fails to load.
- **A failed health check did not stop or restart the service.** At the
  failure threshold the checker called `Stop(false)`, which only drops
  an explicit activation: a service a started dependent still required
  kept running unhealthy, and one that did stop had its desired state
  set to STOPPED, so `restart = yes` never brought it back. It now goes
  the watchdog's way — the process is stopped as failed, hard dependents
  with it, and the restart policy decides. The call also ran without
  the scheduling lock; it now takes it, from its own goroutine so it
  cannot deadlock against the checker's shutdown.

  And checking now resumes after a restart: `HealthChecker.Stop` left
  its stop channel set, so every later `Start` returned at once and a
  restarted service was never checked again.
- **`tty-vhangup` hung up nothing.** It called vhangup(2), which acts on
  the caller's controlling terminal — slinit's own, or none for PID 1 —
  and never on `tty-path`, so a previous session kept the terminal. It
  now uses `ioctl(TIOCVHANGUP)` on the opened tty, as systemd's
  `TTYVHangup=` does, and reopens the tty for the service, since the
  hangup kills slinit's own fd as well.
- **`mlockall` did not lock the service's memory.** The runner called
  mlockall(2) on itself, and memory locks end at execve(2); the service
  only ever got the raised `RLIMIT_MEMLOCK`. No syscall locks another
  process's memory, so the lock is now taken inside the service: the
  runner preloads the new `libslinit-mlock.so` (`lib/slinit-mlock/`, C,
  no dependencies beyond libc), whose constructor calls mlockall(2)
  before `main`. The lock follows the service's main process through
  further execs (`sh -c '... exec daemon'`), and forked children are
  left alone.

  ld.so ignores a preload it cannot use with only a warning, so the
  runner refuses the start in every such case rather than letting the
  service run unlocked: library missing, replaceable by non-root, or
  hidden by the sandbox; target statically linked (Go binaries built
  with `CGO_ENABLED=0`, for one), of another architecture, setuid/setgid,
  or with file capabilities.

  **Packaging:** install the library with
  `make -C lib/slinit-mlock install` (default `/usr/lib/slinit/`). A
  service with `mlockall =` now fails to start where it is absent; it
  used to start, unlocked.
- **`socket-activation = on-demand` did nothing.** It parsed, and a
  watcher existed, but nothing called the watcher, so an on-demand service
  launched its process at start exactly like `immediate`. The watcher
  could not have worked either: it `Accept()`ed the first connection and
  closed it, dropping the very client that triggered the launch, and it
  watched only the first socket and only stream sockets.

  It now works the way systemd socket units do. Starting the service
  opens its sockets and marks it STARTED with no process; the first
  connection or datagram on any socket launches the process, which
  inherits the sockets and accepts that client itself — slinit polls for
  readability and never accepts. When the process exits the service
  stays STARTED and listens again; only a stop closes the sockets.
  `pre-start-command`, `start-delay` and `post-start-command` run at the
  launch. A service that relied on `on-demand` launching at start (the
  old, accidental behaviour) should say `immediate`.
- **`securebits` was never applied to slinit services.** The parent-side
  path was a stub that always failed (`PR_SET_SECUREBITS` acts on the
  calling task, so setting it in the parent would change slinit's own
  bits) and only logged a post-fork warning. The setting now wraps the
  service in `slinit-runner`, which sets the bits in its own task just
  before exec; like the other confinement settings, a missing runner
  refuses the start instead of running the service without them.

  The runner itself could not apply them together with `run-as`: it set
  the bits after the UID drop, when `CAP_SETPCAP` is no longer
  effective, and failed with EPERM. It now raises
  `CAP_SETPCAP` back from the permitted set (kept by `PR_SET_KEEPCAPS`)
  for that one call; execve recomputes the effective set, so the
  service does not inherit it.
- **`post-start-command` never ran when `start-delay` was set.** The hook
  was launched after the start path's early return for the delayed fork,
  so the delay timer started the process but nothing ever started the
  hook. It now runs after a successful fork on both paths.
- **`slinitctl --offline enable|disable`** wrote the link to
  `<dir>/<src>/waits-for.d/<service>`, which needs the source service to
  be a directory. It is a file, so the ordinary install-time call failed
  with "not a directory", and even where it worked the link was not where
  the daemon's `enable` puts it or where the loader looks. The offline
  path now reads the service files the way the loader does and uses the
  same rules as the daemon: the source defaults to the target's
  `@meta enable-via`, then `boot`; the link goes into the source's first
  `waits-for.d` directory, resolved against the source file's directory;
  template instances (`getty@tty1`) resolve to their base file. A source
  that declares no `waits-for.d` is refused: the daemon's fallback
  directory is one the loader never reads, so a link there would do
  nothing offline.

## [3.0.7] — 2026-10-06

Two additions, closing all but two items of the immortal triage.

**Why a patch, with nothing to qualify this time.** Both are additive: a
new optional directive and a new HTTP route. Nothing that already works
behaves differently, which is what [STABILITY.md](STABILITY.md) asks of
a patch — unlike 3.0.5 and 3.0.6, which carried behaviour changes
deliberately and are listed in its History for it. This release adds
nothing to that list.

### Added

- **`start-delay`** waits before each start attempt's fork/exec, for a
  service that must not launch the instant its dependencies are up — a
  device settling, a mount appearing. `restart-delay` governs the gap
  before a *re*-start; nothing governed the start itself.

  The nearest existing spelling was `pre-start-command = /bin/sleep N`,
  which 3.0.6's `hook-timeout` made workable for any N. It is still the
  wrong shape, and the reason is the measurement that came out of adding
  `hook-timeout`: the synchronous hooks run inside the scheduling lock,
  so sleeping in one stalls every other service's transitions for the
  whole wait — an unrelated `slinitctl start` was measured waiting 4.01
  seconds behind one. `start-delay` is a timer and slinit holds nothing
  while it runs; a test asserts an unrelated service starts in under a
  second while another sits in a three-second delay.

  The service waits in *STARTING*, which is deliberate rather than
  incidental. The active-service count is already taken by then, and
  every stop door is guarded by `state != STOPPED`, so a stop arriving
  mid-delay still finds the service actionable. Parking in STOPPED is
  what left a pending restart-delay holding the active count
  unreleasable in 3.0.3; this has neither failure mode. A stop cancels
  the timer, and the callback re-checks the state before launching
  rather than assuming nothing moved.

- **`/status`** on the metrics endpoint serves the same state as JSON,
  for a script or a container with no `slinitctl` in it:

      curl --unix-socket /run/slinit/metrics.sock \
           http://localhost/status | jq

  The endpoint had only `/metrics` in the Prometheus text format, and
  `slinitctl` has no JSON mode, so reading slinit's state from a script
  meant parsing the exposition format or parsing output written to be
  read by people.

  The document carries the version, whether the boot target is up, the
  per-state tally, and one entry per service: name, state, type, pid,
  restart count, whether the last start failed, and how long it has been
  up. `uptime_seconds` is **absent rather than zero** for a service that
  is not running, so a reader cannot mistake "not started" for "started
  just now", and services are sorted by name so a diff between two polls
  is a diff in the state rather than in map order. Same contract as
  `/metrics`: a view of the service set at request time, nothing
  sampled, stored or computed that `slinitctl` does not already report.
  The field names are a stable surface.

  The index page at `/` now links both routes and the 404 body names
  both, which is the only thing about an existing route that changed.

### Verified

`start-delay` holds the launch back and then performs it, does not stall
an unrelated service, is cancelled by a stop with no process appearing
afterwards, and does nothing when unset. `/status` was exercised over a
real unix socket with curl and jq, not only through its builder: valid
JSON, the right content type, `/metrics` unchanged.

One trap is recorded in slinit(8) because it cost real minutes here:
`curl --unix-socket S http:/status` makes curl read the first path
segment as a hostname and request `/`, which returns the index page.
That looks exactly like broken routing in the server. Use a URL with a
host.

### Known

Unchanged from 3.0.6 and worth repeating while it is open: `internal`
and `triggered` services do not evaluate start predicates at all, so
`condition-*` and `assert-*` on an internal milestone are silently
ignored. Fixing it would let internal services fail to start where they
always have, so it waits for a release that can say so properly.

## [3.0.6] — 2026-10-06

One fix, and it is the last item from the immortal triage: `Requisite=`
had been mapped to `Requires=`, which inverts the directive. Looking for
slinit's equivalent of immortal's `require:` is what exposed it.

**Why a patch.** A unit that names `Requisite=` and used to start may now
refuse to, which is the directive finally doing what it says — but
existing setups could be relying on the old behaviour, and
[STABILITY.md](STABILITY.md)'s rule puts that in a minor. Released here
deliberately, for the same reason 3.0.5 was: it is under `Changed` with
a Compat note, and STABILITY.md's History lists it. The two new
predicates are additive and need no such note.

### Changed

- **`Requisite=` no longer means `Requires=`.** They shared one case arm
  in the unit translator and both became `depends-on`. The two are not
  the same directive:

      Requires=B    start B alongside this unit; fail if B fails
      Requisite=B   B must ALREADY be active; do not start it;
                    fail immediately if it is not

  So a unit written to refuse to start without a precondition instead
  **pulled the precondition up and succeeded** — the opposite of what it
  asked for. It was silent too, unlike `Before=`, `Conflicts=` and
  `OnFailure=`, which all emit a warning when they cannot be mapped.

  `Requisite=` now becomes `assert-service-started`, and the conversion
  emits a NOTE about ordering (see below).

  **Compat.** A unit with `Requisite=B` that started because slinit was
  starting B for it will now fail to start unless B is already running.
  That is the semantic the unit asked for. If what you actually wanted
  was "start B too", the directive for that is `Requires=`, and
  translating the unit again after changing it will produce
  `depends-on`.

### Added

- **`condition-service-started`** and **`assert-service-started`** take a
  service name and require it to already be *STARTED*. The `assert-`
  form fails the start, the `condition-` form skips it, matching what
  the condition/assert split means for every other predicate; a leading
  `!` requires the opposite.

  This is the first predicate that asks about slinit's own state rather
  than the machine's, and it exists because nothing else could express
  the idea. No dependency type does: `depends-on`, `depends-ms` and
  `prepared-by` start the target, `before` and `after` only order
  against it, `waits-for` waits without requiring success. A
  precondition that refuses to start rather than pulling the other
  service up had no spelling at all.

  It deliberately does not order, exactly as systemd's `Requisite=`
  does not: pair it with `after:` when the two services could be
  starting at the same moment, or the answer depends on which one got
  there first. `slinit-systemd-convert` says so when it translates a
  unit, because that decision is the operator's.

### Verified

The translation test fails against 3.0.5 on all three counts — the
dependency became a `depends-on`, no precondition was emitted, and no
ordering note was given. Six more tests cover the predicate itself:
the assert form fails while the other service is down **and leaves it
down**, which is the whole distinction from `Requires=`; the condition
form skips instead; negation; and the two failure reasons ("not loaded"
versus the actual state) stay distinct, because an operator reading a
skipped service wants to know which it was.

### Known

- **`internal` and `triggered` services do not evaluate predicates at
  all.** Only `process`, `scripted` and `bgprocess` consult them, so
  `condition-*` and `assert-*` on an internal milestone are silently
  ignored — including the two added above. This is longstanding, not new
  here, and it is the same silent-discard shape as the bug this release
  fixes; it was found while writing these tests, whose first version
  passed for the wrong reason because of it.

  It is not fixed in this release on purpose: making those types honour
  predicates would let internal services fail to start where they have
  always started, for every such service in every configuration, and
  that deserves its own release note rather than riding along in a
  patch. slinit-service(5) now states which service types evaluate
  predicates.

## [3.0.5] — 2026-10-06

Four changes to the log pipeline and the hooks, all of them reached by
triaging **immortal** (a *nix supervisor) against slinit. Nothing in that
project turned out to be a capability slinit lacked — but looking for
each equivalent found places where slinit had the knob and not the
contract.

**Why a patch, and where it bends the rules.** Three of the four are a
bug fix or purely additive. The fourth is not: honouring `logfile` and
`output-logger` together changes what a service that named both does,
and under [STABILITY.md](STABILITY.md)'s own rule that belongs in a
minor. It is released here deliberately, it is in `Changed` below with
what to check, and STABILITY.md's History section lists it alongside the
other patches that carried a behaviour change.

### Fixed

- **A dying `output-logger` took its service down with it.** The logger
  command was started once and forgotten: the parent closed the pipe's
  read end right after the fork and reaped the child only so it would
  not zombie. When the logger exited — crashed, was killed, or simply
  returned — the pipe had no reader left and the **service** died of
  SIGPIPE on its next write. Measured against a logger that exits after
  one second:

      restart = no    killed by signal broken pipe, STOPPED, stays dead
      restart = yes   4 broken-pipe kills and 4 restarts in 8 seconds

  A log consumer taking down the thing it logs for is the wrong failure
  direction, and with `restart = no` it turned a logger crash into
  permanent loss of the service.

  Each logger now runs under a supervisor that restarts it. slinit keeps
  the pipe's read end for as long as the service lives and hands that
  same descriptor to every logger it starts. Holding it rather than
  relaying through the daemon buys two things: the service can never see
  EPIPE, because a reader always exists, and a restarted logger inherits
  what is still in the pipe, so the lines written while it was down are
  delivered rather than dropped. After five consecutive failed restarts
  the supervisor drains the pipe itself and says so, loudly — a service
  whose logger is gone for good keeps running instead of blocking on a
  pipe nobody reads.

- **A data race on `PID()`.** It read the pid field bare, with a comment
  arguing that an int read is atomic on supported architectures. True of
  the hardware, still a race, and `go test -race ./...` is what CI runs.
  It had never fired because no test had a goroutine calling `PID()`
  while a start was writing it; the log rotator does, through its
  `GetPID` callback, and the new multiwriter test put the two together.

### Changed

- **`logfile` and `output-logger` now both take effect, in either
  order.** They were not merely exclusive: each claimed `log-type` only
  while it was still unset, so **whichever appeared first in the service
  file won**, and the other was parsed, stored, and then never used,
  with nothing said about it. The same two lines in the other order
  produced the opposite destination.

  Both are honoured now. `output-logger` beside a `logfile` routes the
  service through the log-rotator pipeline, exactly as `log-forward-udp`
  already does, and the rotator copies each accepted line into the
  logger's stdin alongside the file write. An explicit `log-type` is
  still obeyed: `log-type = command` next to a stale `logfile` line
  means the command.

  **Compat.** A service that named both and relied on only one taking
  effect now gets both — a logger process that did not run before, or a
  file that was not written before. Check services that set both: if the
  intent was one destination, say which with `log-type`. Services naming
  one directive are unaffected.

  A side effect worth knowing: in this configuration slinit, not the
  service, writes to the logger, so the SIGPIPE above cannot reach the
  service at all.

### Added

- **`hook-timeout`** bounds a `type = process` service's synchronous
  hooks — `pre-start-command`, `post-start-command`, `finish-command`,
  `pre-stop-hook`, `control-command-*` — which all shared one hardcoded
  five seconds with no way to change it. A hook that legitimately waits
  on something, a mount appearing or a socket starting to accept, was
  killed at five seconds, and because a non-zero exit from
  `pre-start-command` fails the start, the service went with it.

  The default is unchanged. What slinit-service(5) spends its words on
  is that the budget is system-wide: these hooks run inside the
  scheduling lock, so the timeout is also how long one service's hook
  holds up other services' starts and stops. Measured, with a
  pre-start-command that sleeps: an unrelated `slinitctl start` waited
  4.01 seconds, the remainder of the 5-second default. Read-only
  queries such as `slinitctl list` stay responsive. Set the time the
  hook genuinely needs, not a comfortable margin.

  Also, a hook killed at the deadline used to say `signal: killed`,
  which names the mechanism and hides the cause. It now reads
  `timed out after 2s (hook-timeout): signal: killed`.

- **`stderr-logfile`** sends a `type = process` service's stderr to its
  own file instead of merging it into `logfile`. Rotation and filtering
  follow the `logfile-*` settings — one directive rather than a second
  set of fifteen knobs to keep in step. The UDP forwarder, the
  `output-logger` sink and the alert file stay on stdout, so a service
  with both files does not get its remote syslog or its alert lines
  duplicated, and both streams keep the bare service name in the
  journal so `slinit-journalctl -u` still finds every line.

### Verified

Beyond the unit tests and `go test -race ./...` over the whole tree,
each log change was measured against the daemon it is about. The
supervised logger: `restart = no` keeps the service STARTED where it
used to die, and `restart = yes` goes from four broken-pipe kills in
eight seconds to none. `hook-timeout`: a 7-second pre-start-command
under `hook-timeout = 20` reaches STARTED, where at the default it was
killed and failed the start.

Two of the four new log tests fail against 3.0.4 — the logger receives
nothing, and the order-independence case picks the wrong destination.
The two new directives have no behaviour to regress, so no mutation
check is claimed for them.

`81-hardening` also stops being unattributable. It failed once in CI
with `clock=writable` and `host=writable` while `cgroup=protected`, on a
commit whose only difference from a passing one was CHANGELOG.md and
README.md — so a flake, not a regression, and not reproduced in 25 local
runs. The cause is still open. The probe now records
`/proc/self/status`'s `Seccomp:` and `NoNewPrivs:` and the
`/sys/fs/cgroup` mount entry, and the case asserts the filter is present
before asserting what it blocks, so the next occurrence names which half
failed instead of leaving two unrelated causes behind one symptom.

## [3.0.4] — 2026-10-05

One fix, reached from the other end than usual: a functional test that
failed in CI and could not be blamed on the thing it was testing. The
env-generator case reported its variables missing; the generator had run
perfectly and printed them.

**Why a patch.** A bug fix. Commands the daemon runs stop being reported
as failures when they succeeded; nothing that worked before behaves
differently.

### Fixed

- **PID 1's reaper was taking children `os/exec` was waiting on.**
  slinit as PID 1 reaps on SIGCHLD with `Wait4(-1, WNOHANG)` in a loop,
  which collects whatever zombie is available — including a child that
  `os/exec` is in the middle of waiting on. `cmd.Wait()` then returns
  `waitid: no child processes` and the caller is handed a failure for a
  command that ran fine.

  `StartProcess` has been guarded against exactly this since the
  lost-exit-status fix in 2.7.0, by registering the child with the exit
  router so the reaper hands the real status back. Every *other* command
  the daemon runs went through plain `cmd.Run()`, `cmd.Output()` or
  `cmd.Wait()` with no such guard — about twenty-five call sites:

      env-generator          ready-check-command     health-check
      cron commands          logrotate processor     exec-conditions
      boot/shutdown hooks    rc.local                ifup
      control actions        openrc depend scan      image dissection

  The env-generator was the worst-affected shape, because on its error
  path it discards stdout **it already has**: `os/exec` drains the output
  copy goroutines even when the wait itself failed. So a stolen child did
  not merely lose an exit status — it lost the generated variables, and
  the service started without them. That is the whole of functional case
  163's failure.

  Four places had already met this race and papered over it by absorbing
  ECHILD — cron, finish-command, hooks and ifup — each one trading a
  spurious error line for a lost exit code. cron's comment said so
  outright about `on-error=stop`. They keep the absorption as a
  fallback, with comments that no longer claim the status is unknowable.

  `RunAdhoc`, `OutputAdhoc`, `CombinedOutputAdhoc` and `WaitAdhoc` in
  `pkg/process` now stand in for the `os/exec` calls and take the routed
  status when `cmd.Wait()` has none to give. `ExitCodeOf` reads a code
  out of either error shape — a routed status cannot be an
  `*exec.ExitError`, since that type can only be built from an
  `os.ProcessState` — and reports "no status" rather than inventing a
  zero for an error that never carried one.

### Verified

Under a tight reaper loop, plain `cmd.Output()` lost 397 of 400
children; `OutputAdhoc` lost none, and a real exit 7 still reports 7.
Functional case 163-env-generator went 20 for 20 in QEMU, against two
failures in thirteen runs before.

The first test in `pkg/process/adhoc_test.go` asserts the hazard itself
rather than the fix, and **skips** if a future Go release makes
`os/exec` immune — at which point these helpers can be removed instead
of maintained on faith.

One honest limit: no live failure of case 163 was ever captured with the
new diagnostics in place, because the case passed forty consecutive runs
once hardened. The attribution rests on the mechanism reproduced in
isolation and on the error string, which cannot come from anywhere else,
not on a captured instance.

### Changed

- **163-env-generator stops taking its own restart on trust.** It
  checked neither `slinitctl restart`'s exit status nor whether the
  service's PID had changed, so any reason the restart did not happen
  surfaced as a missing variable — the most misleading shape a failure
  there can take, since the environment read is then simply the boot
  process's. It now names that case, and on failure dumps the generator
  file, what the generator prints, and what slinit logged about it.

## [3.0.3] — 2026-10-05

One fix, reported the way the best ones are: "reboot takes a very long
time after I run the performance suite." It took ninety seconds — the
whole emergency-shutdown timeout — on every reboot after a single
`slinitctl restart` of a `type=process` service, and the log could not
name a culprit because by then there was no service left to name.

**Why a patch.** A bug fix. Nothing that worked stops working: a restart
still restarts, a stop still stops, and the only behaviour that changes
is that shutdown stops waiting for a service that had already stopped.

### Fixed

- **A service parked on a restart-delay timer stayed counted as active
  forever.** `Stopped()` hands a wanted restart to a restart-delay timer
  (`restart-delay`, 200ms by default) instead of calling `initiateStart`
  itself. The service then sits in `STOPPED` while still counted among
  the active services — which is correct, because the restart belongs to
  the same activation. But `STOPPED` is also what the rest of the state
  machine keys off, so that parked state was invisible twice over:

  - `doStart`'s `wasActive` test saw `STOPPED` and took the active count
    a **second** time, so a start arriving inside the delay window
    counted the same service twice;
  - `Stop`, `Release` and `doStop` are each guarded by
    `state != STOPPED`, found nothing to do, and left the timer armed
    and the count up. The timer then declined the restart — `desired`
    was `STOPPED` by then — without releasing the count either.

  Either way `CountActiveServices` never returned to zero again. The
  event loop waits for that count to reach zero before it stops, so
  every later shutdown sat out the full emergency timeout, and the
  "all services stopped without shutdown" boot-failure check could
  never fire again for the life of the boot.

  One `slinitctl restart` left the count one too high; three left it
  two too high. Performance case `730-cycle-restart-only` does thirty.

  The parked state is now explicit (`ServiceRecord.restartPending`) and
  consulted everywhere `STOPPED` is read: `doStart` takes the pending
  restart over rather than recounting it, and `Stop`, `Release`,
  `PrepareForUnload` and the timer's own callback call it off through
  `abandonPendingRestart`, which settles the service inactive exactly
  as `Stopped()` would have. The new `CancelPendingRestart` hook is the
  counterpart to `ScheduleRestartWithBackoff`; `ServiceRecord`'s default
  has no timer to disarm.

### Diagnosis

The log signature is worth recognising, because it reads like a
contradiction:

    ERROR: Services did not stop within 1m30s, forcing shutdown
    ERROR: Emergency shutdown timeout reached, forcing exit

The first line appends `; still blocking: <names>` whenever any record
is in a state other than `STOPPED`, and it is absent here. The second
is printed only when the active count is non-zero. Together they say
the count disagrees with the records — a counter residue, not a slow
service. The minutes of complete log silence before them say the same
thing: the ten-second shutdown reporter prints nothing when the blocker
list is empty.

### Verified

The oracle is shutdown wall time, not the counter, which nothing
exposes — there is no metric and no `slinitctl` verb for it. Case 730's
exact shape was replayed against a user-mode daemon with the emergency
timeout lowered to 8s:

    restarts     before     after
    1             8.14s     0.12s
    3             8.12s     0.11s
    5             8.10s     0.09s
    30            8.06s     0.13s

and a restart still restarts. Three unit tests cover the three doors
(stop, abandoning timer, re-count), each confirmed to fail against the
previous release rather than merely to pass against this one.

That the counter has no test asserting it returns to zero after a
lifecycle is why ~2400 unit tests, 230 functional cases and 219
acceptance cases all passed for the entire life of this bug. The three
new tests are the first to assert it.

## [3.0.2] — 2026-10-05

One fix, found where it was always going to be found: by running the
acceptance suite against a real target. slinit 3.0.0 as PID 1 on the ceres
VM passed **218 of 219** cases, and the one failure was a calendar
expression the manual documents and the parser refused.

**Why a patch.** A directive that was rejected now works. Nothing that
parsed before parses differently, and nothing that fired before fires at a
different time — asserted by comparing the fixed expression against the
spelling that always worked.

### Fixed

- **A stepped time field was mistaken for a timezone.** `cron-calendar`
  accepts a trailing zone name, and it identified one by asking whether
  the last field contained a slash. A slash is also the step separator, so
  every expression whose last field carried a step was read as a zone and
  refused:

      *:*:*/5            accepted     (the whole expression is the time)
      *-*-* *:*:*/5      rejected     unknown timezone "*:*:*/5"
      *-*-* *:0/5        rejected
      Mon..Fri *:0/10    rejected

  A step therefore worked only while the time field stood alone. Both
  features arrived in 2.4.8 — the timezone suffix, and "every field takes
  the same forms" including `*:0/15` — and the first quietly took the
  second away from every expression that also names a date or a weekday.

  A zone name has letters and neither `:` nor `*`; a stepped time field
  has the opposite. Requiring that keeps `Europe/Bucharest` a zone and
  still rejects `Not/AZone`.

  slinit-service(5) needed no change: it already documented both forms.
  The code was wrong, not the manual — and the manual's examples all put
  the step somewhere other than last, which is part of why this lasted
  four minor releases.

  A service using the affected spelling did not load at all, so the
  symptom was an empty state from `slinitctl status` rather than a
  mis-scheduled task, and the sub-task firing zero times was downstream of
  that.

### Verified

Beyond the unit tests, the whole chain was re-run under a user-mode slinit
with the exact service file from the failing case: it loads, reaches
STARTED, and the sub-task fires five times in thirteen seconds at
0, 5, 10, 15 — which is what the expression asks for and what the suite
counts. The functional and acceptance tiers had this bug surrounded
without catching it: functional case 161 uses the bare `*:*:0/30` that
worked, and only the acceptance tier runs the date-head spelling, only
against a real target.

## [3.0.1] — 2026-10-05

Two security fixes, both found the same way: by reading a published list
of systemd CVEs as **classes to test slinit against** rather than as an
argument about systemd. Three classes were worth checking; one came back
clean twice over and two did not.

**Why a patch.** Both are bug fixes. One changes what `--verify` reports
about a tampered file, which STABILITY.md allows in any release under its
security exception — keeping the old verdict keeps the vulnerability, the
same reasoning v2.3.6's forgeable-`_COMM` fix was cut on. A legitimate
journal verifies exactly as before; that is asserted at four different
entry counts so the new check cannot cry wolf.

**If you installed 3.0.0, note what it does not have.** 3.0.0's tag
predates both of these, so an image built from it carries neither fix.

### Fixed

- **A service could exhaust PID 1's file descriptors through the notify
  socket.** A `sd_notify` datagram can carry `SCM_RIGHTS` descriptors
  whatever its body says. slinit handled the `FDSTORE=1` case and fell
  through for everything else — so a plain `STATUS=` line with
  descriptors attached dropped every one of them unclosed. Their only
  release was the GC finalizer, and PID 1 allocates little, so a service
  looping `sd_notify` with descriptors attached accumulates them faster
  than they are reclaimed. A PID 1 at `RLIMIT_NOFILE` accepts no control
  connections, opens no log files and forks nothing.

  Narrow: the notify socket exists only for a service whose own
  description sets `file-descriptor-store-max`, so an administrator opted
  in, and the finalizer does eventually close what was dropped. Still not
  something PID 1 should do. The store's own rejection paths were already
  correct — `FDStore.Add` closes the file when the store is disabled or
  full — so this was the one gap.

- **Entries could be hidden from a sealed journal while `--verify`
  reported it clean.** This is the shape of systemd's CVE-2023-31439, and
  slinit had it because it ships the same sealing design.

  There are two ways to enumerate a journal, and they had different trust
  bases. `Reader.Iter` walks objects linearly; `EntryOffsets` and
  `SeekRealtime` — and therefore `--since`, `--until` and every seek —
  walk the `ENTRY_ARRAY` chain. The HMAC deliberately covers only
  immutable bytes, because arrays and hash tables are rewritten as the
  journal grows, so the array was unsealed. Measured on a sealed 10-entry
  file: zeroing one array slot dropped the array path to 6 entries while
  verification printed `OK (2 tags verified)` and exited 0.

  Fixed by reconciliation rather than a format change: every entry inside
  a byte range that a tag verified must be reachable through the array
  chain. That is sound because the writer links an entry into the array
  before any tag can seal it — checked in the source, since a wrong
  assumption there would fail healthy journals. Hidden entries are
  reported as their own finding with a count, not as "tamper at offset
  N", because no sealed byte changed and a tag offset would send an
  operator looking at the wrong place.

  The matching truncation shape cannot be fixed, only reported: the tail
  after the last tag is sealed by nothing, which is the normal state of a
  journal whose daemon was killed before writing its closing tag. A clean
  verify now prints how many such bytes exist instead of letting "OK"
  imply they were checked.

### Checked and clean

Recorded so nobody re-derives them. **CVE-2023-26604** (pager privilege
escalation through `less` without `LESSSECURE`) is structurally absent —
slinit never spawns a pager; `--no-pager` is accepted as a no-op so
scripts ported from systemd keep working. **CVE-2016-7795** (a
zero-length datagram freezing PID 1) does not apply: a zero-length read
parses as an empty message and the loop continues, and it is not mistaken
for EOF, which on a datagram socket would silently stop all further
notifications.

## [3.0.0] — 2026-10-04

**Nothing breaks.** A major release usually means something was removed or
changed under you; this one means the opposite, and says so first because
the version number implies otherwise. A service file that loads on 2.x
loads here. The control protocol stays at v7 with min-compat 1, so any 2.x
`slinitctl` works against a 3.0 daemon and the reverse. Nothing is
deprecated — STABILITY.md said so before this release and
`TestNothingIsDeprecatedYet` keeps it true. The number marks the point at
which slinit is offered for production use, not a migration.

What the last stretch of 2.x was actually spent on, and what therefore
stands behind that claim: six things that each reported success they had
not earned. A lost exit code read as a clean exit, a killed daemon that
never came back, confinement silently skipped when its helper was absent,
a dependency graph mutated without a lock from every control connection, a
service whose command did not exist reporting that it stopped *normally*,
and a test harness that reported **every** case as PASS. The last one was
found with a two-line probe after it had been true for three green CI runs.
None of them was found by reading; each was measured, and the CHANGELOG
entries for v2.7.0 through v2.7.2 say how.

### Added

- **`slinitctl add-dep` and `rm-dep` accept both argument orders.**
  slinitctl has always taken `<from> <dep-type> <to>`; **dinitctl** takes
  `<type> <from> <to>`, and slinitctl(8) documented dinit's order while
  the implementation used its own — so the manual and the command
  disagreed for as long as both existed, and whichever one you followed,
  the other was wrong.

  Both work now. The dependency-type names are a closed set
  (`depends-on`/`regular`, `waits-for`/`soft`, `depends-ms`/`milestone`,
  `prepared-by`, `before`, `after`), so whichever position holds one of
  them is the type. The single ambiguous input — a service actually named
  after a dependency type — resolves to the middle position, which is the
  order this command has always implemented.

  This was the last candidate for a breaking change in 3.0, and it turned
  out not to need one.

### Fixed

- **The logrotate "flake" was a real bug, and a one-line one.** For three
  weeks an unrelated test would occasionally fail in `t.TempDir()` cleanup
  with "bad file descriptor" — never in an assertion, and never when the
  logrotate tests were run on their own.

  A discarded `os.NewFile(w.Fd(), "pipe-write")` in a logbuffer test gave
  one descriptor two owners. Closing the pipe released the number, the
  kernel handed it to another test's log file, and whenever the GC
  collected the orphan its finalizer closed that file out from under its
  new owner. It was never reproduced on demand; it was found by asking
  what a double close returns — EBADF, which nobody checks — and then
  looking for it: `strace -e trace=close -e status=failed` showed exactly
  one per run, every run, with `runtime.runFinalizers` on the stack.

  `pkg/features/fdownership_test.go` now fails the build on the two ways
  to give one descriptor two owners, so the pattern cannot come back
  quietly.

- **Two functional cases carried timing assumptions of their own.** Case
  223 sampled a log file three seconds after a service started and called
  an empty sample a failure of the property it was testing; the other four
  assertions in the same CI run had passed. Five fixed `sleep`s across
  cases 88 and 226 — a transient pidfile sampled at 0.4s, a respawn
  counter needing two iterations inside three seconds, a teardown given
  half a second, a pidfile read two seconds after a reload, and a graceful
  nginx stop given a flat three — are now bounded waits that return as
  soon as their condition holds.

### Changed

- **The README is a front page again**, not the place everything went:
  1695 lines to 345. The reference material moved to where it belongs —
  `doc/configuration.md` (service examples, directive tables, the daemon's
  flags), `doc/tools.md` (the 43 companion binaries), `doc/roadmap.md` —
  byte-identical, so nothing was lost. What stayed is what someone needs
  in front of them: four service shapes, a `slinitctl` cheat sheet, the
  architecture notes and the PID 1 signal table.

- **Two tools had two divergent man pages each.** `hostnamectl.1` and
  `timedatectl.1` have shipped with the binaries since August; pages added
  under the binaries' own names in v2.7.0 duplicated them, and the
  Makefile installed all four, so `man hostnamectl` and
  `man slinit-hostnamectl` gave different documents. There is now one page
  per tool, named after the binary like the other 44, with the compat name
  installed as a symlink through the mechanism already used for
  `man reboot`. 46 pages, one per binary.

- `doc/features.md` is generated and had been stale for two releases —
  `delegate` was missing. Regenerated, and `slice` and `delegate` are
  curated as systemd's rather than sitting in the unclassified backlog.

- Documentation counts corrected against measurement across all 75 files,
  and every relative link in them resolves.

### Release engineering

- **From this release, tags are annotated and signed** — `git tag -v
  v3.0.0` verifies one. The 2.x tags are lightweight and stay that way;
  the archive of the seven that were once annotated is unchanged.

## [2.7.2] — 2026-10-04

One commit: an audit of the code that *fills* the status structures. Their
accessors were already careful — `Exited`, `Signaled` and `ExitCode` all
consult `HasStatus` — and the places that wrote them were not, so four
readers took an empty field for fact. The worst of them: **a service whose
command does not exist reported that it stopped *normally*.**

**Why a patch.** Nothing stops working. What changes is what slinit
*reports* about a failure it was already failing, and in each case the old
value was wrong. The one change worth expecting rather than discovering is
under **Changed** below — a stored file-descriptor set that used to
survive a failed exec no longer does, because the stop reason that kept it
alive was the incorrect one being fixed.

### Fixed

- **A command that could not be executed was recorded as a normal stop.**
  `StartProcess` returns an error naming the stage it failed at and the
  errno, and every caller logged it and dropped it. The service was left
  with an empty `ExitStatus` and a stop reason still at its zero value —
  which is `ReasonNormal`. Measured before the fix: `reason=normal`,
  `hasStatus=false`, `execFailed=false`, `stage=0`, `errno=0`, for the
  single most common way a start fails. After: `exec-failed`, stage
  *do-exec*, errno 2 (ENOENT) for a missing file and 13 (EACCES) for one
  that is not executable. `ReasonExecFailed` was already defined as
  "failed to start (couldn't launch process)" and was only ever set for a
  failure detected *after* the fork.

  The recorded status deliberately leaves `HasStatus` false. There is no
  wait status, and a zero `syscall.WaitStatus` reads as "exited with code
  0" — the same flattening that cost v2.7.0 a release when `cmd.Wait()`'s
  `ECHILD` was treated that way.

- **A `scripted` service never reported an exit status at all.** It had no
  field for one, so `GetExitStatus` fell through to the record's default,
  which returns an empty struct. dinit's `scripted_service` derives from
  `base_process_service` and has a real one. The absence showed:
  **slinitctl status** printed no exit code and `si_code: 0` for a
  scripted service whose command had just failed with a code the daemon
  logged on the line above. It now records whichever script ran last —
  dinit's single-slot behaviour — cleared at the top of every start, which
  is the invariant the restart policy depends on.

- **An exec failure in the first setup stage was rendered as an ordinary
  exit.** Which of the two status layouts is on the wire — *si_code* /
  *si_status*, or a stage and an errno — could not be read off the
  payload, so the client inferred it from the stage being nonzero.
  `StageArrangeFDs` is 0. An `EBADF` while arranging file descriptors
  printed as `si_code: 9` with nothing on screen saying exec never
  happened. A new status flag says it outright (bit 5 — dinit uses only
  bits 0–4, so nothing collides), set by exactly the condition the encoder
  switches on. The client also accepts a stop reason of *exec-failed* as
  the same signal, because that is how dinit's own `fill_status_buffer`
  decides it, so an older slinit daemon — or a dinit — still reads
  correctly.

- **`slinitctl status` hid every clean exit.** The guard was
  `ExitStatus > 0`, but **-1** is the "no status" sentinel and **0** is a
  real exit code. A oneshot that finished successfully showed no *Exit*
  line at all.

- **The test covering `chain-to` could not fail.** `22-chain-to` gave the
  boot milestone a `waits-for` on the chain *target* and then asserted
  that the target had started — which it would have whether chaining
  worked or not. Its source was also a `scripted` service, which can never
  satisfy the condition, so the case asserted a chain its own
  configuration could not produce. Rewritten around the three clauses with
  no target in the boot graph: a process exiting 0 must chain, one exiting
  3 must not, and a scripted service chains only with the **always-chain**
  option. Verified by mutation — with chaining disabled the case fails on
  both positive sub-cases and the negative one stays quiet.

### Changed

- **`file-descriptor-store-preserve = on-success` no longer keeps the
  store across a failed exec.** The rule is "retain only across a clean
  exit", and it was implemented as "retain when the stop reason is
  normal". Since a failed exec *was* leaving the reason at "normal", such
  a service kept its stored descriptors; now the reason says *exec-failed*
  and the store is closed, which is what the directive always said it
  would do. Only reachable with that directive set and a service whose
  command cannot be executed. Nothing to do if you were not relying on it;
  if you were, **file-descriptor-store-preserve = yes** keeps the old
  effect.

- **`chain-to`'s documentation stated the wrong rule.** It said "when this
  service stops normally", which is not the condition and is how the
  broken test above came to be written. The real rule, matching dinit's:
  the service terminated *on its own*, **and** exited 0, **and** is not
  about to restart — or the **always-chain** option, which drops all
  three. A scripted service can never meet the first clause, because its
  start command completing makes it STARTED rather than stopped, so those
  need **always-chain** — an `options =` flag, not a setting of its own.
  The flag's own one-line description ("apply chain-to even on failure")
  was wrong in the same way and now says what it does.

### Audited, unchanged

Three decisions read the exit status and were checked rather than assumed:
`chooseStoppedAction`, the file-descriptor store's **on-success** rule and
the `chain-to` condition all gate on the *terminated* stop reason, which a
scripted service never reaches — so giving it a status does not alter
them.

`normal-exit` and `restart-force-exit-status` now evaluate against a real
status for scripted services, where the predicates could previously never
match. Measured, this changes no restart outcome: a scripted service whose
start command fails never reaches the restart policy at all (one start
attempt with and without `normal-exit`), and the force-restart path
requires the service to still be wanted up, so an operator stop does not
bounce back (stopped, one start attempt).

## [2.7.1] — 2026-10-03

Five commits, and the first one changes how the previous release's test
results should be read: **the functional suite had been reporting every
case as PASS.** A case written to fail reported PASS. That was found with
a two-line probe rather than by reasoning, and it had been true for the
three green CI runs the v2.7.0 cut was taken on.

Everything else here came out of the hole that opened up once the suite
could fail again: a data race on the dependency graph reachable from any
control connection, the path-activation stall characterised at last, and a
watchdog so that a wedged PID 1 can no longer sit silent for twelve
minutes.

**Why a patch.** Nothing that already worked behaves differently. The
graph locking fixes a race and changes no contract — `reload` now
serialises against the state machine, which is the property dinit has by
being single-threaded, and the only paths whose behaviour changes are the
ones that were already wrong. The watchdog is additive: a new diagnostic
file and one log line at boot. `slinit-supervise-daemon --start` returns
the same exit code as before on the same failures, only sooner and with
the reason. The harness changes ship nothing.

**The suite has been re-run in full** under a harness that can fail:
**229 cases, 215 pass, 14 skip, 0 fail.** The 14 skips are visible for the
first time — they used to report PASS. The hardening cases quoted in
v2.7.0's entry are among the passes. Three cases failed on the first
attempt and all three were an artefact of two suites sharing one VM image
on one machine; re-run alone, they pass. Case 230 below landed after that
run and passes.

### Fixed

- **The functional harness reported every case as PASS.** Streaming a
  case's output to the console turned the invocation into a pipeline, and
  `$?` after a pipeline is the status of its *last* command — `tee`, which
  always succeeds. A case asserting `assert_eq "one" "two"` was reported
  PASS. The status now travels through a file, and an absent file counts as
  a failure rather than a pass.

  This was the second time. A commit in April fixed the same bug in its
  `|| true` form, with the same summary in its message: "causing all
  functional tests to report PASS even when assertions failed". Both were
  found by accident, months later, because every case under `cases/` is
  written to pass — so a harness that stops reporting failures just makes
  the suite greener. `tests/functional/selftest.sh` now boots three cases
  whose verdicts are known in advance (one must pass, one must fail, one
  must skip) and checks what the harness said about each; CI runs it before
  the cases, on shard 0.

- **A skipping case was counted as a passing one, and eight cases threw
  away their own verdict.** There was no skip mechanism at all: the idiom
  was to print `SKIP:` and return 0. `164-slice-hierarchy` skipped that way
  from the day it was written, which is how `slice` came to be dropped by
  the loader for the whole life of the directive with a green line in the
  suite. `skip_case` now exits 77 — the status the container suite already
  used — and the runner counts it as skipped with the reason shown; 23 skip
  points across 20 cases were converted. Separately, eight cases printed
  `FAIL`, called `test_summary` (which returns 1) and then `return 0`,
  overriding it: the one path where the case had found a real problem was
  the path that reported success.

- **The dependency graph was mutated without a lock from every control
  connection.** The graph is two slices per record — `dependsOn` on the
  source, `dependents` on the target — and everything else in the service
  package touches them with the scheduling lock held. The control server
  does not hold it, and it gives every connection its own goroutine. Two
  concurrent `slinitctl add-dep`, or one of them against a propagation pass
  walking the graph after a process exit, was a data race: a lost edge, or
  a walk indexing a slice that was reallocated under it. Slices rather than
  a map, so not the immediate runtime fatal that killed PID 1 in the
  `setenv` race — quieter, and no more acceptable in PID 1.

  Nine sites, not the two the audit started from: add-dep, rm-dep, enable,
  disable, both query-deps handlers *(reads race too)*, reload and
  reload-all, load, unload, and four in PID 1's own startup — the
  service-directory watcher, the boot retry loop, the soft-reboot snapshot
  pre-load and the boot-failure recovery path.

  The lock cannot go in `AddDep`/`RmDep` or in the loader: `chain-to` loads
  a service from inside the state machine, which already holds the lock, so
  a lock taken there would deadlock against itself. The unlocked entry
  points are what changed. Two behaviour differences fall out, both towards
  dinit: the add-dep rollback on a depth-limit failure now removes the
  record it added rather than the first edge matching the pair, and it
  drains the queues afterwards as dinit does.

- **The path-activation stall.** Two cases hung with "no result received",
  twice in CI plus one twelve-minute wedge locally, and never reproduced on
  demand. `start-on-directory-not-empty` on an already-non-empty directory
  fires synchronously from `arm()`, which runs inside the loader's
  service-loaded hook — and the loader fires a *dependency's* hook before
  the parent's load finishes. So the started service's propagation walked
  the graph while the load was still appending edges to it. Case 181
  configures exactly that.

  Measured, not inferred: with the load unlocked, the race detector puts
  the two stacks on the same slice — the loader's `append` against the
  "notify dependents" walk reached from the fired start. The root cause is
  therefore the locking above. Its direct consequence is a *skipped*
  dependent, which then waits forever — which is what 181's console showed
  before it went quiet.

  What this does not explain is why the control socket stopped answering; a
  lost notification leaves a service STARTING, it does not block the
  socket. That half is not attributed, and the watchdog below is the answer
  to it rather than a fix for it.

- **`slinit-supervise-daemon --start` waited out its full 30-second
  timeout even when the supervisor had already exited**, then reported a
  missing pidfile — the symptom, when the cause was sitting in the
  discarded wait result. It now reports the supervisor's exit status
  immediately (0.05s against 30s, measured) and, on a real timeout, says
  the supervisor is still running and gives its pid. Same exit code in both
  cases.

### Added

- **A wedged scheduling lock now reports itself.** Every state transition
  holds that lock, so a transition that cannot finish stops every service
  from starting or stopping and blocks the control connections that need
  it: a system that is up, idle and answers nothing. A probe takes the lock
  for reading every five seconds, and when one owner has held it for more
  than thirty seconds slinit writes every goroutine's stack to
  */run/slinit-stall.stack* and names the file on stderr.

  The file is written first on purpose: the state machine logs *while
  holding this lock*, so if what is stuck is the console write then the
  stderr notice is lost too and the file is all that survives to be read
  after a reboot. Recovery is logged as well — a long legitimate hold
  leaves both the complaint and the line saying the lock came free, because
  a log read later cannot otherwise tell a resolved episode from a dead
  machine. PID 1 and `--container` only; one line at boot says it is armed
  and with what threshold.

  A failed try-lock is *not* a stall, and the first version of this got
  that wrong: the state machine takes the lock for every transition, so a
  probe can lose every race during a busy boot with nothing wrong at all.
  A stall is the lock not *changing hands*, so acquisitions are counted and
  a failed probe only counts while that count stays put. Its own test
  caught the false positive, and the functional suite carries the
  end-to-end guard against it.

- **Functional case 230-path-activation-arm-storm**: three triggers that
  fire at arm time, interleaved with ordinary services under one milestone,
  so the overlap above gets three chances per boot instead of one. It also
  fails if a stall dump exists afterwards.

### Changed

- The functional suite's numbers mean something different now, and better:
  skips are counted as skips. A run that reported "229 passed" reports
  "215 passed, 14 skipped" for the same machine. Read all three numbers —
  roughly one case in ten skips for want of cgroup v2, `chrt`, a machine-id,
  a TPM or NUMA in the VM, and the suite's README lists which.

- `tests/functional/lib/` is part of the VM image staleness check. Those
  files are installed *into* the initramfs, so editing them and re-running
  silently used the old copies — which is how the harness fix above
  appeared to do nothing on its first re-run.

- Counts refreshed from `tools/stats` wherever they appear: 2196 → 2387
  unit tests, 81 → 84 Go directories, 330 → 361 `_test.go` files, and 225
  (CI's comment said 228) → 230 functional cases.

## [2.7.0] — 2026-10-03

Three bugs that each made slinit report success it had not earned: a lost
exit code read as a clean exit, a killed daemon that never came back, and
confinement silently skipped. All three were found by CI failures that had
been dismissed as flaky tests.

**Why a minor.** The hardening change alone requires it: a machine without
**slinit-runner** that today starts hardened services *unconfined* will have
those services fail to start after upgrading. That is deliberate, and it is
exactly what STABILITY.md reserves a minor for.

Two of the fixes also change what operators see, and both are worth
expecting rather than discovering:

* A `type = scripted` service whose command fails is now reliably reported
  as failed, so **dependents that used to start will stop starting.** If a
  machine has been working because a failing dependency was not blocking
  anything, that will surface here — as the failure it always was.
* A `bgprocess` daemon killed from outside now **restarts** under
  `restart = on-failure`, where it used to stay down, and a crashed daemon
  takes the **failure** action rather than the success one.

Verified: `go test ./...` green, `-race` green on the packages touched
across repeated runs, and the hardening set exercised end to end in a real
VM — 116-lock-personality, 149-no-new-privs, 178-restrict-cluster,
78-sandbox and 192-lsm-fail-closed all pass.

### Fixed

- **A child's exit code could be lost, and the loss read as success.**
  Registration with the exit router happens just after `cmd.Start()` —
  there is no pid before the fork — so a child that exits immediately can be
  reaped by PID 1's `Wait4(-1)` mid-setup. The status was then discarded,
  `cmd.Wait()` returned `ECHILD`, and that was flattened into "exited
  cleanly with 0". A scripted service running `/bin/false` was therefore
  sometimes reported **STARTED**, and `slinitctl start` on a service whose
  dependency had failed exited 0.

  Measured at roughly 6 losses in 3000 starts with a hot reaper — rare
  enough to look like a flaky test, frequent enough to matter on a machine
  that starts services all day. The router now holds a status nobody has
  claimed yet, and a late registration collects it. Two supporting changes
  were kept but are not what fixes it: registering before the post-fork
  attributes are applied, and `cmd.Wait()` no longer reporting a status it
  does not have.

- **A killed `bgprocess` daemon never restarted under
  `restart = on-failure`.** The daemon is not slinit's child — it is read
  from a pidfile and watched with `kill(pid, 0)` — so its death is observed,
  never reaped, and there is no wait status for it. The policy was shown the
  **launcher's** instead: the start command that forked the daemon and
  exited 0 to report success, often minutes earlier. `on-failure` asked
  whether the exit was signalled (no, it exited) and whether it was non-zero
  (no, it was 0), so neither branch fired.

  `ExitStatus` gained a marker for a process that terminated without a
  status being obtainable, which is treated as a failure. This also corrects
  the success/failure action choice, which had the same stale status under
  it: a crashed daemon could fire the **success** action.

- **Confinement is no longer skipped in silence when `slinit-runner` is
  missing.** Several directives are applied by the runner rather than by
  slinit, because they act on the calling process. With no runner found,
  every one of them was dropped with no error and no log line — a service
  running with none of the seccomp filter, LSM label, capability bound or
  sandbox its configuration asked for, looking perfectly healthy.
  `no-new-privs` was the one exception and already refused to start.

  Confinement now **fails closed**: seccomp, `protect-*`/`restrict-*`,
  sandbox, AppArmor/SELinux/SMACK labels, bounding caps and `no-new-privs`
  make the start fail, naming what is missing and where to put the runner. A
  service whose configuration says it is confined and is not is a hole
  nobody sees; a service that does not start is an error somebody fixes.

  Everything else the runner applies — `mlockall`, `numa-mempolicy`,
  `memory-thp`, `debug`, coredump and timer-slack options — is reported on
  the console and skipped, and the service starts. Refusing to boot over a
  lost performance knob would be the larger harm. Documented in
  slinit-service(5) under **WHEN slinit-runner IS MISSING**.

### Added

- Man pages for **slinit-hostnamectl**(8) and **slinit-timedatectl**(8), the
  last two binaries without one. Written from the code rather than from
  systemd's pages, which caught a wrong claim about what `hostname` writes
  when no scope flag is given.

### Changed

- The functional harness no longer loses a hanging case. Its helpers counted
  loop iterations while the `slinitctl` calls inside them were unbounded, so
  a single unanswered call hung a case forever; and the guest runner
  collected a case's output into a variable, writing it only once the script
  returned, so a hang delivered nothing at all. Deadlines now come off the
  clock, every call is bounded, and output streams to the console as it
  happens — which is captured, and survives a hang. An unanswered control
  socket is now reported as such rather than looking like a service that
  never started.

  One intermittent failure in the path-activation cases remains open: the
  control socket stalls moments after a path trigger fires. These changes do
  not fix it; they make the next occurrence say so.

## [2.6.1] — 2026-10-02

A review of sysvinit — the one legacy init slinit had never been measured
against — found four gaps worth closing, and all four are here. Plus the
discovery that CI's diagnostic artifact had been empty since the day it
was added.

**Why a patch.** Nothing that already worked behaves differently.
`SIGPWR` was previously discarded by the Go runtime, so a UPS daemon's
signal reached nothing; now it is claimed, and on a machine with no
`/etc/slinit/power-hook` the only visible difference is one log line. The
three new commands are standalone binaries that change nothing about
slinit itself — they exist so that scripts written against sysvinit do not
have to be rewritten. That is the line STABILITY.md draws, and it is the
same reasoning v2.5.1 and v2.5.2 were cut on: judged on whether relied-on
behaviour changed, not on volume.

Verified: `go test ./...` green, `-race` green on the packages touched.
`slinit-fstab-decode` was checked **against the real sysvinit binary**
installed on the maintainer's box — fourteen arguments compared byte for
byte with `od`, plus all four exit codes — rather than against a reading
of its source. `slinit-killall5`'s selection rule is mutation-verified.
SIGPWR is exercised by a new functional case that sends the real signal
to PID 1 three times, because whether PID 1 *receives* it cannot be
observed from anywhere else.

### Added

- **`SIGPWR` and `/run/powerstatus`** — the sysvinit UPS contract. A UPS
  daemon (nut, apcupsd) reports mains failure by signalling PID 1 and
  leaving one character behind: `F` failing, `O` restored, `L` battery
  low. slinit reads it, removes it — the status is an event, not a state,
  so one left in place would replay a handled failure — and runs
  `/etc/slinit/power-hook` with `failing`, `ok` or `low`.

  **It takes no action of its own, not even on a flat battery.** What a
  machine should do when its UPS drains is policy: finish the transaction
  in flight, flush a cache, power off, or ignore it because another host
  owns the decision. An init system that picks one silently is wrong on
  some machine in the most expensive way available. `slinitctl poweroff`
  inside the hook is one line. Documented under POWER EVENTS in
  `slinit(8)`, including sysvinit's own note that it considers the
  mechanism discouraged — slinit accepts it because it is what UPS daemons
  actually send.

- **`slinit-sysvinit-convert`** — `/etc/inittab` to slinit service files,
  completing the converter set beside the OpenRC, runit and systemd ones.
  **Both dialects**, each read from its own source: sysvinit's fifteen
  actions, and busybox's eight from the action table in its `init/init.c`.
  Five action names are shared and mean the same thing in both; the one
  genuinely ambiguous field is the first column, which is a utmp id for
  sysvinit and the tty to run on for busybox, and that is all `--dialect`
  decides.

  Roughly half of inittab is **settings, not services**, and they are
  reported with slinit's equivalent rather than faked into service files
  that would look right and do nothing: `initdefault` names a runlevel
  target, `ctrlaltdel` is already handled natively, the `powerfail` family
  maps onto the power hook above, busybox's `shutdown` onto the shutdown
  hook and its `restart` onto `slinitctl soft-reboot`. An action neither
  dialect defines is refused by name and line number rather than guessed
  at. Every file it emits is checked against the real config parser by its
  own tests.

- **`slinit-killall5`** — drop-in sysvinit `killall5`, so a distribution
  can point `/sbin/killall5` at it and leave init.d shutdown paths alone.
  `slinit-nuke` was the nearest thing and never a substitute: no signal
  argument, no omit list, and a policy of its own. Spares PID 1, itself,
  **everything in its own session** — without which the sweep kills the
  shell running the shutdown script — kernel threads, zombies and the
  `-o` list. Freezes the world with `SIGSTOP` while reading `/proc` only
  when there is no `-o` list, as upstream does.

- **`slinit-fstab-decode`** — drop-in sysvinit `fstab-decode`: unescape
  `\040`-style mount-table fields and become the command. The escape
  table is five fixed entries and deliberately not a general octal
  parser, because decoding more would corrupt a path that legitimately
  contains a backslash followed by digits.

### Fixed

- **CI's console-log artifact has been empty since it was added.** It
  uploaded `tests/functional/_output/*.log` and
  `tests/functional/log.txt`; `_output` holds the kernel and the
  initramfs and nothing else, and `log.txt` does not exist — the real
  per-case logs live under `_build/test-<case>/`. With
  `if-no-files-found: ignore` on top, every failing run uploaded nothing
  in silence, which is why three earlier failures were each written off
  as needing an artifact that never had anything in it. Paths corrected,
  and `warn` instead of `ignore` so the next drift is said out loud.

- **The functional harness's `TIMEOUT` did not mean seconds.** The wait
  loop counted iterations while the read inside it was allowed most of
  the budget on its own, so the real worst case was 60+59+58+… —
  measured at **950 seconds for a nominal 60**. A guest that boots, opens
  its port and never writes hits exactly that. Now measured against the
  clock. In CI that was up to a quarter-hour of runner time per wedged
  case, per shard.

- **A fuzz run that records no input is no longer treated as a finding.**
  `FuzzDecodeSetEnv` failed CI with `context deadline exceeded` after
  1.34M clean executions and nothing written — Go's coordinator timing out
  while stopping its workers, not a bug. A real finding always writes the
  offending input and says so, and that line now decides.

### Changed

- The functional job's per-case budget is 180s, up from 60. The 1.47×
  emulation penalty measured when CI was set up does not generalise: it
  came from cases that wait on sleeps, and a case that polls with
  `slinitctl` pays Go process startup per poll under TCG and costs about
  five times as much.

- `SLINIT_NO_KVM=1` forces the functional harness into software
  emulation, which is how CI runs it. Reach for it when a case passes
  locally and fails on the runner — it is what finally reproduced one.

## [2.6.0] — 2026-10-02

Workload isolation had the knobs but not the model: a service could be put
in a cgroup, given a slice and capped per controller, but a payload that
manages cgroups itself had no way to be handed its own subtree.

**Why a minor rather than 2.5.3.** The new directive is additive and would
have fitted a patch. What does not is the `Slice=` fix: a systemd unit that
asked for a slice was silently getting none, and now gets the one it asked
for — so a service that had been running ungrouped moves into that slice
and starts inheriting whatever limits are already set on it. That is a
behaviour change to something that was working, which STABILITY.md reserves
for a minor. Operators with units that set `Slice=` should expect those
services to appear under the slice after upgrading, which is what the unit
always requested.

Verified: `go test ./...` green, `-race` green on pkg/process, pkg/config
and pkg/service, twelve new tests. The two kernel rules the design rests on
were established by probing a real kernel, and one of them contradicted the
expectation — see below. The ownership change needs root, so it is covered
by that probe rather than by a test, and the commit says so rather than
implying the tests cover it.

### Added

- **`delegate = yes | no | <controllers>`** hands a service its own cgroup
  subtree, so a payload that manages cgroups — a container runtime, a
  worker pool that caps its own workers, a nested service manager — can
  create and configure children inside it without being root over the whole
  hierarchy. A controller list is why this is not merely a boolean:
  `delegate = memory pids` states what the payload may do, where `yes`
  grants whatever the parent happens to offer and silently changes meaning
  when the parent changes.

  slinit enables the named controllers in the **parent's**
  `cgroup.subtree_control`, because a controller is only usable in a cgroup
  once the parent has passed it down — until then the child's
  `cgroup.controllers` is empty and writing to its own `subtree_control`
  fails with `ENOENT`. It deliberately does **not** write the delegated
  cgroup's own `subtree_control`: the kernel refuses that while the cgroup
  holds processes, and the service's main process is in it. Moving the
  payload's processes into a child first is cgroup v2's "no inner
  processes" rule and is the payload's half of the contract — documented in
  slinit-service(5) rather than left to be discovered.

  When the service runs unprivileged, the cgroup directory and the three
  interface files a delegatee needs are chowned to that user and nothing
  else is, so the payload can manage its subtree without being able to
  widen the limits slinit set on it.

- **`slice=` is documented.** It has worked for a long time and
  slinit-service(5) referred to it — "cgroup or slice must be set" — while
  never describing it. It has an entry now, as does the nesting
  convention.

### Fixed

- **A systemd unit's `Slice=` no longer disappears.** It mapped to a note
  reading "slinit cgroup grouping differs; review manually" and the value
  was dropped, so the unit ran ungrouped. Both halves of that note were
  wrong: slinit's `slice=` is systemd-style by construction, and the only
  real difference is that systemd encodes nesting in the name with dashes
  where slinit takes the path. `Slice=user-1000.slice` now becomes
  `slice = user.slice/user-1000.slice`, in the direct unit loader and in
  `slinit-systemd-convert` alike. `Delegate=` maps too.

- **A delegated cgroup no longer leaks a directory tree per restart.**
  Reclaiming a cgroup is a plain `rmdir`, which is correct while slinit is
  the only thing populating it — it cannot destroy anything still in use.
  But a delegated subtree is populated by the payload, and a payload that
  exits without tidying up leaves children that make the parent's `rmdir`
  fail from then on. Delegated cgroups are now reclaimed deepest-first.
  Each removal is still an `rmdir`, so anything that still holds processes
  is left exactly as it was.

## [2.5.2] — 2026-10-02

A deadline audit of every socket-serving path in the tree, which found that
one inattentive console viewer could freeze the service it was watching.
Plus a nightly soak, Podman as a real test target instead of a claim, and
two CI failures narrowed down rather than guessed at.

**Why a patch.** Every bound added here only takes effect in a state that
was already broken. The vtty write deadline can only fire when the write
would otherwise block — which is exactly the case that used to stall the
PTY — so a client that keeps reading sees no change at all. The
logouthookd fix replaces "hang until SIGKILL" with "exit", and both leave
utmp untouched, so the observable outcome is the same minus the stop-timeout
delay. Nothing that already worked behaves differently, which is the line
STABILITY.md draws for a patch.

Verified: `go test ./...` green, `-race` green on pkg/service, pkg/control,
pkg/metrics and cmd/slinit-logouthookd. Both deadline fixes are proven by
mutation — reverting each one fails its test, and for the vtty case the
failure stack shows the service's own write blocked, which is the claim
being made.

### Fixed

- **A stalled console viewer no longer freezes the service it is watching.**
  The loop draining a service's PTY wrote to every attached client with no
  deadline, so one client that stopped reading — stopped process, dead
  socket, full buffer — blocked that write indefinitely. The master then
  stopped being drained and the service blocked on its own console output.
  The scrollback write had the same shape and runs on the accept loop, so a
  single silent client also prevented every later client from connecting.
  Both writes now carry a 5s budget and a timeout drops the client through
  the existing error path.
- **Torn console output and a corrupted scrollback ring under load.** The
  PTY reader queued four results through two alternating buffers, so a
  consumer one iteration behind had its bytes overwritten underneath it —
  and a data race the detector flags inside the ring write. Two buffers can
  only be correct with a queue of one. Buffers are now owned: taken from a
  free list and returned when the consumer has finished, keeping the
  no-allocation-per-read intent. When every buffer is out the reader blocks,
  which is ordinary back-pressure and is bounded by the write deadline.
- **`slinit-logouthookd` now exits on SIGTERM while sessions are open.** It
  closed the listener and then waited on every client goroutine, each parked
  in a read that only returns when its session ends — and that read is the
  logout detector. So the daemon could not exit until the last user logged
  out: PID 1's stop timeout elapsed and it was SIGKILLed, on every shutdown
  with anybody logged in. Shutdown now closes the open connections, which
  is what unblocks those reads. A session the daemon ends itself is
  deliberately **not** marked `DEAD_PROCESS` — the user is still logged in,
  and a confidently wrong utmp record is worse than a stale one.
- **The pprof endpoint no longer lets a client hold a connection inside PID
  1 forever.** `http.Serve` with a nil server means no timeouts at all, so a
  client that connected and never finished its request line kept a goroutine
  and a socket indefinitely. `ReadHeaderTimeout` and `IdleTimeout` now bound
  it. `WriteTimeout` is deliberately left unset: a CPU profile writes
  nothing for its full duration, so a write budget would break the feature
  it was supposed to protect. Root-only socket behind a build tag, so low
  severity, but the same shape as the rest.

### Added

- **Nightly container soak.** Nothing ran on a schedule, so nothing was
  looking for the failures that only appear on the thousandth try — which is
  where container mode's bugs have lived. `soak.sh` gained
  `SOAK_BUDGET_SEC`, which ends the loop on wall time whatever `CYCLES`
  says, because a scheduled run cannot guess the speed of the machine that
  picks it up: guess low and the window is wasted, guess high and the job is
  killed mid-cycle with no summary. A GitHub-hosted job is killed at six
  hours, so this fills three hours a night rather than the twenty-four a
  self-hosted runner would allow.
- **`SLINIT_NO_KVM=1`** forces the functional harness into software
  emulation even where acceleration works, which is how CI runs it. Three
  cases so far asserted something that only held at hardware speed and each
  was found on the runner rather than locally.

### Changed

- **The container suite runs under Podman, not just in principle.** 22 of 23
  cases pass under rootless Podman 6.0 unchanged, and the soak loops
  cleanly; the nightly runs both runtimes. Rootless is the more searching of
  the two, because the container's root is a mapped uid with no real
  `CAP_SYS_ADMIN`. The one case that does not run is `17-memory-limit`, and
  the limit is the runtime's: applying `--memory` needs the `memory`
  controller delegated to the user slice, and a host that delegates only
  `pids` fails the container before slinit is executed. It now probes the
  capability and skips with that reason.
- **The container suite can report a skip.** It could not: a case returning
  zero counted as a pass, which is how a case quietly stops covering
  anything. Skips are counted apart and their reasons reprinted after the
  tally.

## [2.5.1] — 2026-10-01

Suspend stops being a one-line write to sysfs, the lid does something, and
the test suites run in CI for the first time — which immediately found a
real bug and three tests that were only ever right on fast hardware.

**Why a patch.** One behaviour someone could be relying on changes:
`slinitctl suspend` now goes through slinit-logind by default. The old
path is still there behind `--no-coordination`, which is why this is not a
minor. The login1 changes are not behaviour changes in the same sense —
that interface is defined by systemd, slinit's own manual says "where the
two differ, the difference is the bug", and an `Inhibit()` that handed out
a descriptor it never honoured was the bug.

Verified: full unit suite and `go vet` clean, 13 new unit tests across the
inhibitor registry, the sleep handshake and the button config. The
functional and fuzz suites now run on every pull request, which is how
three of the fixes below were found. The evdev path has **not** been
exercised against a real input device — see the note under its entry.

### Added

- **Suspend is coordinated.** Every sleep — `Suspend`, `Hibernate`,
  `HybridSleep`, `SuspendThenHibernate` and the `Sleep` dispatcher — now
  runs one sequence: refuse if a *block* inhibitor covers `sleep`, naming
  the holder and its pid; announce `PrepareForSleep(true)`; wait out
  *delay* inhibitors up to `InhibitDelayMaxSec`; ask PID 1 to perform it;
  announce `PrepareForSleep(false)` whether it succeeded or not.

  That signal is the point. A machine that sleeps without emitting it
  wakes with an unlocked desktop, because every screen locker —
  gnome-screensaver, xfce4-screensaver, the swaylock wrappers — locks in
  response to it and nothing else. The property was hardcoded `false` and
  the comment beside it said so.

  `HybridSleep` and `SuspendThenHibernate` are honest aliases for a single
  kernel state. A real hybrid sleep writes an image and *then* suspends,
  and suspend-then-hibernate needs an RTC alarm to come back and finish;
  doing something else under those names is how a laptop loses work.

- **Inhibitor locks are real.** `Inhibit(what, who, why, mode)` registers
  a lock keyed to the descriptor the client holds, and it lasts until that
  descriptor is closed — there is no release method, which is the point: a
  client that crashes cannot leave a machine permanently unsuspendable.
  `block` refuses, `delay` buys time. `ListInhibitors` returns them and
  `BlockInhibited` / `DelayInhibited` are computed from them instead of
  returning `""`.

  Previously the method created a pipe, closed the write end before
  returning, and handed back a descriptor already at EOF — enough for code
  that checks the call succeeded and nothing more.

- **A sleep hook**, `/etc/slinit/sleep-hook`, run either side of the
  kernel write as `hook pre|post suspend|hibernate freeze|standby|mem|disk`.
  The first two arguments are systemd's vocabulary so a script copied from
  */usr/lib/systemd/system-sleep/* reads what it expects; the third is the
  raw kernel token for anything that needs to tell s2idle from S3. A
  failing hook is logged and ignored, as in systemd — aborting would leave
  a lid-shut laptop awake and cooking in a bag.

- **The lid and the power keys do something.** An evdev watcher, driven
  from `/dev/input/event*` rather than `/proc/acpi`: the procfs node
  answers "is the lid shut now", which the `LidClosed` property still
  uses, and cannot answer "the lid just shut".

  Configured from `/etc/slinit/logind.conf`, systemd's `logind.conf`
  format, falling back to `/etc/elogind/logind.conf` so a machine
  migrating off elogind keeps its settings without copying them.
  `HandleLidSwitch` and its ExternalPower/Docked variants,
  `HandlePowerKey`, `HandleSuspendKey`, `HandleHibernateKey`,
  `HoldoffTimeoutSec`, `InhibitDelayMaxSec`.

  **Every handler defaults to `ignore`**, which is not systemd's default —
  it powers off on the power key and suspends on lid close. Enabling those
  would change what the hardware does the moment this daemon gained a
  watcher, on every existing installation, with nothing edited to ask for
  it. It is also often the better answer on a desktop: GNOME's
  settings-daemon and XFCE's power manager read these properties to decide
  whether logind already owns a key, and `ignore` tells them to handle it
  themselves, which they do, with a UI and a user setting.

  **Not yet exercised against real hardware.** The ioctl request numbers
  and every event code are pinned against values compiled from
  `linux/input.h`, because a wrong request returns EINVAL, every device
  then looks uninteresting, and the symptom is a lid that does nothing
  with no error anywhere. But no `/dev/input/event*` is readable as a
  non-root user and uinput needs root, so device discovery has never run
  against a live kernel. First exercise is on a laptop.

- **The test suites run on every pull request** — 228 functional cases in
  eight QEMU shards and all 40 fuzz targets, plus the four performance
  harnesses as a smoke test. Nothing ran them before: the SLSA workflow
  builds release binaries and tarball-verify runs `go test`, but only on
  `release: created`, so no branch and no pull request was checked by
  anything.

  No KVM is required, and measurement rather than assumption says why
  that is fine: software emulation costs 1.47x here (21.5s against 14.6s
  per case), not the order of magnitude emulation usually implies, because
  these cases wait on sleeps and boots rather than burning CPU.

  The perf harnesses are a smoke test and not a measurement — a shared
  runner's milliseconds are not comparable with anything and no threshold
  is asserted. Its memory figures are: RSS and VmPeak came within 3-4% of
  local, while cold boot was 3.4x slower.

- **`slinitctl suspend --no-coordination`** for the direct path to PID 1.

### Fixed

- **A NUL byte survived `decodeValue`**, so one in `/etc/machine-info` or
  `/etc/os-release` came back out and reached consumers that hand these
  values to exec and filesystem APIs, where NUL truncates silently. Found
  by `FuzzDecodeValue` and `FuzzParseOSRelease` in under a fifth of a
  second the first time CI ran them — they were sitting on the surface,
  and had gone unnoticed because nothing had ever run a fuzz target. Both
  minimised crashers are committed as the regression corpus.

- **Three independent writers of `/sys/power/state`** — the daemon's
  `Suspend`, its `Sleep` dispatcher, and `slinitctl suspend` through
  PID 1 — none of which knew about the others, so which door a request
  came through decided whether anything else happened. There is one now,
  which is also what lets the sleep hook bracket the only write.

- **`demo/build.sh` picked the kernel by directory-traversal order.** The
  linux-virt APK ships it twice: `boot/vmlinuz-virt`, a real file, and
  `lib/modules/<ver>/vmlinuz`, an absolute symlink that dangles inside the
  staging tree. Matching on name alone matched both, and `head -1`
  returned whichever the filesystem happened to hand over first — the real
  file here, the dangling symlink on a runner, where the build died on
  `cp: cannot stat`. Selecting with `-type f` removes the coin flip
  rather than moving it, as `tail -1` would have.

- **The perf harnesses hid build failures** behind `>/dev/null 2>&1`, so
  the above reported "demo/build.sh failed" and not one word about why.

- **Three tests were only right on fast hardware**, all exposed by the
  first CI runs and none of them a problem with slinit:

  - `219-nosystemd-clock-jump` asserted PID 1's *cumulative* CPU from
    `/proc/1/stat` was under 200 ticks, measuring how expensive the boot
    was rather than what the clock step cost. 16 ticks with KVM, 361 on a
    runner for identical work. Now sampled either side of the jump.
  - `223-nosystemd-journald-restart` read the producer's counter from the
    live log file alone, which the producer rotates several times a
    second, so a rotation between samples left it reading a file that had
    just been emptied — and an empty sample reads as "the producer went
    silent". Now the highest counter across the live file and its
    rotations.
  - `07-restart` gave the service a five-restart allowance against a
    three-second crash cycle, so slinit correctly gave up at about
    seventeen seconds and the assertion sometimes landed after that.
    Raised out of the way; `69-restart-limit` is what covers the limit.

- **Two cases still asserted `analyze plot` was an unimplemented stub**,
  which it stopped being in 2.4.8. Found by grepping the suites for the
  stub's message — the sort of drift that passes.

### Changed

- **`slinitctl suspend` goes through slinit-logind by default**, so it
  locks the screen like any other door. `freeze` and `standby` always take
  the direct path because `org.freedesktop.login1` has no method for them,
  and the command says so on stderr rather than letting the lock quietly
  not happen. No bus or no daemon falls back rather than failing: a
  container or an initramfs still has reason to suspend.

- **`PauseBootConsole` is honoured by `Present` and `PresentCollapse`**,
  not only the Ctrl-B debugger. They had the identical defect from 2.5.0,
  merely unwired.

- **Release tags are all lightweight.** Seven (v2.1.0, v2.2.1–v2.2.7)
  were annotated; converting them for consistency discards the messages
  their tagger wrote, so those are kept in
  [doc/annotated-tag-archive.md](doc/annotated-tag-archive.md).

- **The workflow actions moved off Node 20** before the runners stop
  forcing them onto Node 24.

## [2.5.0] — 2026-09-30

The rescue prompts — the load-failure menu, the boot-collapse menu and the
Ctrl-B debugger — now share one renderer that measures text in terminal
columns, follows the console's real width, and is not written over by the
log while it is on screen.

**A minor, and the second cut today.** One behaviour someone could be
relying on changes: while a rescue menu holds the console, log lines no
longer appear there. STABILITY.md reserves that for a minor, so this is
2.5.0 rather than 2.4.9, and the `(since)` markers were moved to match.
2.4.8 went out hours earlier as a patch that also carried behaviour
changes; that was a judgement call on fixes to code contradicting its own
documentation, and it is not a precedent this release follows.

Verified: full unit suite and `go vet` clean. Two mutation checks rather
than assertions taken on trust — reverting the column measurement to
`len()` fails the frame-width tests on both a diacritics case and a plain
ASCII truncation, and removing the console gate fails with six log lines
written into a buffer that must have stayed empty. New host-driven test
`tests/functional/debugger-menu-test.sh` plus cases 76 and 01. Not a full
functional-suite run.

### Fixed

- **The box frame broke on any content outside ASCII.** The shared box
  helpers measured with `len()` and sliced byte-wise, so the right margin
  moved by however many extra bytes a character took. The em dash in the
  prompts' own titles did it on every menu, unconditionally, and
  truncation appended a three-byte ellipsis so it broke again on every
  shortened line. Rows are measured in columns and cut on rune
  boundaries now; a service name in Japanese or an error with diacritics
  keeps the frame square.

  The truncation marker is also consistent: the box used `...` while the
  debugger's service names used `…`. Both use the single-column `…`,
  which leaves two more columns for content.

- **A log line at any level could land inside a menu's box.** Observed as
  a WARN sitting between two action rows:

      |   [s] / Ctrl-B   drop to shell                             |
      [12:56:37] WARN: Debug menu: force-fail requested but no ...
      |   [f]            force-fail first in-progress service      |

  `PauseBootConsole` gated only `bootStatus`, the compact `[ OK ] name`
  renderer. Every other level went straight to the logger's output, which
  for PID 1 is `/dev/console`. The name and the doc comment both said
  "while a caller holds /dev/console for an interactive menu"; the
  implementation delivered a fraction of it. The gate now covers the
  console write for every level, and `Present` / `PresentCollapse` gained
  the same hooks the debugger already had — they had the identical
  defect, merely unwired.

  Nothing is lost, only deferred from the screen: syslog, the ring buffer
  and the journal are all outside the gate, so an error raised while an
  operator reads the menu is still recorded.

- **`[f]` contradicted the screen.** The debugger would list seven
  services in progress, and pressing force-fail answered "no service in
  progress — nothing to force-fail". Both were true: the state machine
  keeps running while the menu is open and dispatch re-snapshots before
  acting, so the list had gone stale in the seconds it took to read. The
  message now says the list went stale and how old it was, and force-fail
  is handled inside the menu loop so the box is redrawn with current
  state instead of leaving the still photo up.

### Added

- **The box follows the console's width**, from `TIOCGWINSZ`, clamped to
  44–100 columns, falling back to the historical 62 when the kernel has
  no size recorded — the serial-console case. A 120-column console no
  longer wastes half its width and a narrow one no longer wraps the
  action rows.

  Width comes from an ioctl and never from a cursor-position query, and
  there is deliberately no full-screen cursor-addressed TUI. Terminals
  answer queries, and the answers arrive as *input*: in a menu that acts
  on a single keypress, a stray reply byte picks an action. `flushInput`
  in that package exists because this already happened. Everything the
  prompts emit is write-only.

- **Colour, and a screen cleared first.** Errors red, actions green, the
  countdown amber, the title cyan, using the same escapes pkg/einfo and
  OpenRC use, so `EINFO_COLOR=no` silences the prompts together with the
  rest of slinit's output and `TERM=dumb` is honoured. The screen is
  cleared before each box so the prompt is not buried under the boot log
  it was competing with.

  An **unset** `TERM` does not disable colour here, which is the one
  place this diverges from einfo's rule. The kernel hands PID 1 no
  environment, so TERM is normally unset at exactly the moment these
  prompts are the only thing on screen; deferring to einfo would have
  made the colour unreachable in production while passing every test on a
  developer's terminal. A character device is taken as a real terminal
  instead, `/dev/console` understanding ANSI whether or not anyone named
  it. Confirmed on a real boot, where the captured console carries the
  escapes with TERM unset.

- **An operator's guide entry for the prompts themselves.** Which of the
  three is on screen, what each key does, that all three act on a single
  keypress and auto-act on the countdown, and that the shell from `[s]`
  tries `sulogin` before `bash` before `sh` — `sulogin` first on purpose,
  since physical console access is not the same thing as a trusted user.

- **A host-driven test for the Ctrl-B debugger**, which nothing exercised
  before: it boots a busy system, opens the menu, presses `[f]`, and
  checks that every line between the opening and closing bars is a box
  row, redraw included. It also records why the QEMU monitor's `sendkey`
  is no use for this — Ctrl-B on a serial console is the byte `0x02`
  arriving on the line, not a keyboard event, so the console has to be a
  bidirectional socket. `cad-recovery-test.sh` gets away with `sendkey`
  only because Ctrl+Alt+Del is handled by the kernel's keyboard driver.

  What it does not do is reproduce the interleaving, and the test says
  so. That needs a console slow enough for one write to still be draining
  when the next begins, and the harness drains its guest console as fast
  as socat can read. Three shapes were tried — forty services completing
  at once, a service flapping on a restart loop logging throughout, and
  driving `[f]` so the menu logs — and the box stayed clean every time
  even with the fix removed. The gate is asserted directly in pkg/logging
  instead, where it is deterministic. A 50ms settle before drawing is
  retained as a cheap defence, but it is not what fixes this and is
  marked in the source as unproven.

### Changed

- **`PauseBootConsole` mutes the console entirely**, not just the compact
  boot-status renderer. This is the behaviour change that makes the
  release a minor: a log line emitted while a rescue menu is up no longer
  reaches the console. It is still written to syslog, the ring buffer and
  the journal, and it reaches the console again as soon as the menu
  resumes — every caller arms the resume with `defer`, so a menu cannot
  leave the console muted.

## [2.4.8] — 2026-09-30

Three independent features. Two of them began as "add this" and turned
into defect hunts, because the code already half-existed and the
documentation described something other than what it did.

Three behaviours change. They are listed under **Fixed** rather than
**Changed** because in each case the old behaviour was the bug: a jitter
setting that parsed and did nothing, a timer that could fire before the
time it was given, and a one-shot calendar date that repeated for ever.
An operator running timers should still read those three entries, since a
schedule that was wrong before will move.

Verified: full unit suite and `-race` on `pkg/service` + `pkg/config`
clean. New functional cases 227 (`analyze plot` against a live PID 1,
compared against what `analyze time` prints from the same reply) and 228
(cron catch-up decided on the real boot path) pass, alongside the
existing cron and boot-timing cases they could have broken — 09, 38, 161,
201, 226. The wiring fix carries a mutation check: dropping it again fails
the test. Not a full functional-suite run.

### Added

- **`socket-reuseport = yes`** sets `SO_REUSEPORT` on a service's `tcp:`
  and `udp:` listeners, so several services can bind the same
  *host:port* and the kernel hashes each connection to one of them. With
  templates that is N workers on one hot port: `worker@1`, `worker@2`,
  `worker@3` each bind `:8099` and each gets its own supervised process.

  A `socket-workers = N` directive forking N children under one service
  record was considered and rejected. It would need multi-PID tracking in
  a `ProcessService` that has one `pid`, per-worker restart, a status
  showing N pids and a protocol change — all to duplicate what templates
  already do — and it contradicts the one-service-one-supervised-process
  invariant. It also has the worse failure mode: one shared listening fd
  dies with the process holding it, where N sockets lose only the dead
  worker's and the port keeps being served.

  The option can only be set before `bind()`, so it goes through
  `net.ListenConfig.Control` rather than onto a finished listener, and
  `SO_REUSEPORT` is absent from the standard library on Linux, so this
  is the first use of `golang.org/x/sys/unix` in the socket path. Applied
  to inet listeners only: on `AF_UNIX` the kernel accepts the option and
  does nothing, and setting it there would imply a guarantee that is not
  being made. Linux requires every socket sharing a port to come from the
  same effective UID, which holds regardless of each service's `run-as`
  because slinit opens them all — that is the usual reason this pattern
  fails elsewhere.

  The program must accept on the inherited fd (`LISTEN_FDS`, fd 3 up).
  slinit binds and listens; it does not accept. A server that only knows
  how to open its own port cannot use this.

- **`slinitctl analyze plot`** writes the boot as an SVG timeline on
  stdout — the `systemd-analyze plot` equivalent, and the picture form of
  what `analyze time` prints as a list. One lane per service, running
  from the moment the service was asked to start to the moment it
  reported started.

  Durations answer "what is slow". They cannot answer "what was
  everything else waiting for", which is the question a slow boot
  actually raises. Because a lane starts at the *request*, a dependency
  wait is inside the bar: a service that was ready but blocked shows up
  as a bar that begins late, next to whatever ended just before it. A
  service still starting gets a dashed open-ended bar, which is what
  makes the plot worth taking during a boot that is hanging.

  Two things are deliberately not drawn to scale. A service whose start
  was requested after the boot target came up is a restart or an operator
  action, and on a machine with weeks of uptime it would stretch the axis
  until the boot itself was one pixel; those are counted in the header
  instead. The kernel gets a lane only when its figure adjoins slinit's
  start and is within 3× of userspace — not after a soft reboot, where
  the figure is carried from an older boot, and not under `--user`, where
  it is the machine's uptime. Both cases keep the number, in the header,
  and start the timeline where slinit did.

- **`cron-fixed-random-delay = yes`** draws the `cron-randomized-delay`
  offset once from the host's machine-id and the service name instead of
  per fire. The offset is then stable: this machine always runs in the
  same slot of the window while the fleet is still spread across it —
  the difference between "nobody knows when this box runs its backup"
  and "this box runs at 03:17, every time", the latter being what you
  can plan a maintenance window around. systemd's `FixedRandomDelay=`.
  Uses the same FNV-1a-over-machine-id shape as `ConditionFraction=`,
  separator byte included, so the two features bucket independently, and
  derives the value at first fire rather than at load: PID 1 parses
  service descriptions before the filesystem holding `/etc/machine-id`
  is necessarily readable. With no machine-id it draws once per process
  and says so, which still stops per-fire herding but does not survive a
  restart.

- **`cron-calendar` accepts considerably more of the `OnCalendar=`
  grammar.** Every date and time field now takes the same forms — `*`, a
  value, a list, an inclusive range, a range with a step, or a step from
  a start — where lists and steps used to work in the time fields and the
  date fields accepted only `*` or a single number. So
  `*-*-01..07 09:00` is 9am on the first week of every month and
  `*-*-01/7` is every seventh day from the first.

  Also new: `~N` for days counted back from the end of the month (`~1`
  is the last day, `~3..~1` the last three) which cannot be written as a
  fixed day because February disagrees with March; a two-field `MM-DD`
  date with the year omitted; full weekday names (`Monday..Friday`); the
  `quarterly` and `semiannually` aliases; expressions with no time field
  at all, where `Mon` means `Mon *-*-* 00:00:00`; and a trailing
  timezone, as in `Sun 03:00 Europe/Bucharest`.

  **Daylight saving is now decided rather than incidental.** A fire time
  that does not exist in its zone — the hour the clocks skip forward over
  — is passed over rather than substituted, so `03:30 Europe/Bucharest`
  simply does not run on the spring-forward day instead of running at
  04:30. In the repeated hour at the other transition it fires once. Both
  Bucharest transitions are tested, and the spring-forward test asserts
  its own premise and skips if a tzdata update ever fills the hole.

  The zone database is compiled into the binary (about 450KB): an init
  system has to resolve a zone name with no `/usr/share/zoneinfo`,
  because PID 1 parses service descriptions before the filesystems
  holding tzdata are mounted, and a minimal rootfs may not ship it.

- **`cron-persistent` records move under `$XDG_STATE_HOME/slinit/cron`
  in user mode**, following the same XDG-then-`$HOME` shape the control
  socket already used. A user-mode daemon cannot write `/var/lib`, so it
  was logging a failure on every fire and never catching anything up.

### Fixed

- **`cron-randomized-delay` and `cron-persistent` did nothing in interval
  mode.** Both were applied by the calendar loop only, and
  `SetCronConfig` was never handed either value, so `cron-interval`
  together with `cron-randomized-delay` parsed and then behaved exactly
  as if unset. Both now reach both modes through a single
  `SetCronModifiers` — which is also why that replaced
  `SetCronAccuracy`: applying the modifiers per mode is what let two of
  the three go missing in the first place. In interval mode the offset is
  added to the initial `cron-delay` and waited out after each period, so
  a slow run cannot make the cadence drift.

  Honouring `cron-persistent` for a monotonic schedule is a deliberate
  divergence from systemd, which restricts `Persistent=` to
  `OnCalendar=` on the grounds that a monotonic timer has no absolute
  time to have missed. slinit keeps the last-run instant on disk either
  way, which makes "did the period elapse while we were down" a
  well-defined question — and answering it is plainly what someone
  writing `cron-interval = 24h` beside `cron-persistent = yes` means. A
  catch-up run skips the initial `cron-delay`, which exists to stagger a
  normal start rather than to hold back a run that is already late.

- **`cron-accuracy-sec` could fire before the time it was given.** It
  truncated the fire time *down* to a bucket, with a comment claiming
  that matched `AccuracySec=`. It does not: systemd's window opens at the
  nominal time and extends forward. Snapping now rounds up, so the window
  is *[nominal, nominal+accuracy]* and a service never runs early.
  Buckets are aligned to UTC, which is invisible unless a zone's offset
  is not a whole number of buckets — coalescing only needs every timer on
  the host to agree with the others, not with the local clock face.

- **The year in a `cron-calendar` date was parsed and discarded**, so
  `2027-01-01 00:00` fired every January 1st for ever instead of once.
  It is a constraint now, which also required the forward search to skip
  unmatched years wholesale — a spec naming 2044 would otherwise exhaust
  the day budget — and to look further ahead than two years, since the
  old bound could not find the next `*-02-29` either.

- **A calendar fire time was constructed before it was checked**, which
  in any zone with DST meant accepting whatever the standard library
  normalised a nonexistent local time into. `NextAfter` now walks
  wall-clock components and materialises a `time.Time` only for a
  candidate that matches. This was latent rather than reported: slinit
  runs in local time and only the tests were UTC.

- **The documentation said `cron-persistent` could not survive a
  restart.** Both the man page ("the persistence store is currently
  in-memory only — a future on-disk store will let catch-up survive
  daemon restarts") and the comment on `CronRunner` were wrong.
  `readPersisted` and `writePersisted` have been reading and atomically
  rewriting `/var/lib/slinit/cron` since the directive shipped. Nothing
  changed in that path; the claim about it did.

- **`socket-listen` was documented as taking a path only.** It has
  accepted `tcp:` and `udp:` forms all along, which is what makes
  `socket-reuseport` meaningful. `socket-uid` / `socket-gid` also
  default to `-1`, not `0`, and the page did not say so.

- **`doc/features.md` was stale and partly hand-edited.** It is generated
  from `slinit-supports --format=markdown --list-all --group-by=source`,
  and was missing `CmdStartAll` and `socket-reuseport` from earlier
  releases. A note written directly into it for `CmdBootTime` has moved to
  the curated table in `pkg/features/provenance.go`, where regenerating
  cannot drop it. The `cron-*` directives still carry no provenance rows
  at all and so render as `slinit` + TODO; annotating them is separate
  work.

### Changed

- **`RplyBootTime` carries two trailing blocks**, the second holding each
  service's start and started instants, which is what `analyze plot`
  lays out. The stub it replaced refused with "the BootTime protocol
  exposes durations but not start timestamps" — true of the wire and
  never of the daemon, which has always kept both clocks on
  `ServiceRecord` and simply subtracted them.

  STABILITY.md now states the rule this relies on: a reply may grow a
  *trailing* block, never a wider field inside a repeated array. A client
  that predates the block stops reading where it always did; widening an
  entry instead moves every entry after it, so an older client misparses
  the whole array rather than stopping cleanly at a boundary it knows.

## [2.4.7] — 2026-09-27

Documentation. No directive, opcode, flag or exit status differs from
2.4.6; the only code touched is a comment in a demo service file and a
test's assertion message.

### Added

- **An operator's guide**, `doc/operators-guide.md`, linked from the top
  of the README. The README is a reference and a poor first page — 1651
  lines that assume you already know what a service description looks
  like. This is the other document: a systemctl/slinitctl cheat-sheet,
  the differences that change what an operator types rather than what
  they call things, a first service, how to read the state column, and
  troubleshooting entries drawn from problems this project actually hit.

  The five differences it leads with, because they change behaviour and
  not vocabulary: slinit has no targets; `slinitctl enable` also starts
  the service, so it is `systemctl enable --now`; `slinitctl reload`
  re-reads a description from disk and is therefore `daemon-reload` for
  one service, while `systemctl reload` is `slinitctl reload-signal`;
  there are no `.socket` / `.timer` / `.path` units, only directives on
  the service; and a service can be running without being marked active,
  which decides whether it survives its dependents going away.

  Every command in it was run in the demo VM rather than read off the
  help text. That caught three claims that would have shipped wrong:
  there is no `log-file` directive (it is `log-type = file` with
  `logfile =`), timers are the `cron-calendar` / `cron-interval` family
  rather than a bare `cron =`, and `systemctl mask` needs `manual = yes`
  together with `refuse-manual-start = yes` — `manual` alone still
  permits an explicit start. The first-service example also named
  `depends-on: network`, which is the exact trap the troubleshooting
  section warns about, since a hard dependency on a service that does not
  exist is fatal and `network` exists on some systems and not others.

### Fixed

- **The demo nginx unit and functional case 226 claimed `slinitctl
  reload` runs `ExecReload`.** It does not. `ExecReload` is not mapped at
  all: the converter reports it and drops it, because `ExecReload` names
  a command to run while slinit's `reload-signal` names a signal to send.
  A unit therefore cannot express a reload, and the demo nginx has none.

  The assertion in case 226 passed either way — a config re-read leaves
  the daemon alone, which is what it was really observing — so the wrong
  label survived. Both now describe what happens, and the guide lists the
  dropped-directive notes worth reading after a conversion.

## [2.4.6] — 2026-09-27

One `slinitctl reload` of a milestone stopped most of the system. That is
the release. Alongside it, a command for putting a machine back together
afterwards.

Verified: full unit suite and `-race` clean; the reload scenarios checked
in the demo VM, where each previously collapsed the running set; the new
command exercised there after `kill -9 -1`; functional converter cases
207 and 208 green.

### Fixed

- **Reloading a service with a dependency directory stopped the services
  it held up.** In the demo VM a clean boot went from 42 running services
  to 6 on a single `slinitctl reload all-services`, and `reload-all` did
  the same because it reaches that service too. On a real install it
  takes sshd with it.

  Dependencies were reloaded by dropping every edge and then installing
  the new set. `RmDep` releases its target synchronously, so a target
  whose `requiredBy` reaches zero stops right then — before `AddDep` can
  require it again. For a milestone holding the system up, that is the
  system.

  A guard for this already existed, and its comment described the cascade
  exactly, sshd included. It skipped the rebuild when the declared
  dependencies had not changed — but it opted out for `depends-on.d`,
  `waits-for.d` and friends, which is how milestones are written, and
  which is precisely the case where a changed directory is the reason you
  are reloading. The cure covered everything except the patient.

  Dependencies are now resolved first and applied as a diff, adding
  before removing. An edge that survives a reload is never taken away, so
  no target loses its last holder in passing, whether or not anything
  changed. The guard remains as an optimisation and its comment says so.

  Resolution moving ahead of mutation has a second effect: a dependency
  that fails to load now fails before any edge is touched, rather than
  halfway through a tear-down that then needs unwinding. The
  depth-overflow rollback shrank to undoing just this diff, where it used
  to tear down every edge and re-add a saved set — releasing targets the
  reload had never touched.

  `reload-all` also now reports every service rather than a subset: 44
  against 29 in the demo VM, because the tear-down used to leave later
  services in transitional states that were silently skipped.

- **Two converter test cases still expected `.target` to become a
  dependency.** They asserted that `After=network.target` produces
  `waits-for: network`, the behaviour removed in 2.4.5 — slinit has no
  target concept, and inventing a dependency on a service called
  "network" made units unloadable anywhere that service does not exist.
  The `pkg/config` copies of the expectation were updated with the change
  and these two were missed, so the functional case had been failing
  since. They now assert both halves of the contract: nothing named
  `network` in the output, and the dropped target named in the notes, so
  a silent drop still fails.

### Added

- **`slinitctl start-all`** starts every loaded service that is not
  already `STARTED`, in one round trip. A recovery command: after
  processes have been killed out from under the daemon, or a batch was
  stopped by hand, it brings the set back without scripting a loop over
  `slinitctl ls` — a loop that is easy to get subtly wrong, since
  internal services render with a double bracket that the obvious `sed`
  strips badly, and `start` has blocked until a service settles since
  2.3.5, so a triggered service hangs it.

  Server-side, like `reload-all` and for the same reasons: the daemon
  already knows each service's state and directives, so there is no round
  trip per service and nothing changes between deciding and acting.
  slinit-native — dinit has no bulk start.

  Four kinds of service are passed over rather than started.
  Transitional ones, matching `reload-all`. Stop-pinned ones, because a
  pin is recorded operator intent and outranks a sweep. Those declaring
  `refuse-manual-start`, since the bulk path has no business being more
  permissive than the per-service path that refuses them. And
  `manual = yes`, which `slinit-service(5)` documents as refusing every
  activation path except an explicit `slinitctl start` of that service —
  a sweep is not that, and starting them here would make the directive
  mean less than it says.

  The summary reports started and skipped, and no failure count on
  purpose: starts are issued rather than awaited, so a synchronous figure
  would always read zero. It prints "Starting N service(s)" rather than
  claiming they started.

  It marks what it starts active, so it does not reproduce the
  dependency-only activation a boot produces. `slinitctl shutdown
  softreboot` remains the way to get that state back, and the man page
  says so.

## [2.4.5] — 2026-09-26

slinit reads systemd `.service` units directly and runs them, with no
file generated anywhere. Putting a real daemon through that path — nginx,
in the demo VM — then found three ways slinit mishandled forking
services, all of them older than this release and none of them visible
from a shell stub.

The compatibility layer is the feature. The three fixes are the reason it
is usable.

Verified: full unit suite and `-race` clean; the functional case that
carries nginx passes six runs in a row where it failed two in five
before; eight stop, kill and lifecycle cases pass beside it; and two
consecutive `softreboot --fast` cycles leave nginx serving, which was the
first thing to break.

### Added

- **systemd `.service` units load and run directly.** A service name with
  no native description resolves to a unit under */etc/systemd/system*,
  */run/systemd/system*, */usr/lib/systemd/system* or
  */lib/systemd/system*, in that order so an administrator's override
  beats the packaged copy. The unit is translated in memory; nothing is
  written to disk, so there is no second copy to regenerate and no
  question of which file is authoritative.

  Both spellings resolve: *foo* and *foo.service*. A native description
  always wins, so a package shipping both leaves slinit running the one
  the administrator wrote. Only `.service` loads — timers, sockets and
  targets are systemd abstractions that land on `cron=`, path-activation
  directives and the boot graph, and translating them mechanically would
  produce a service that starts and does the wrong thing.

  The fallback resolves names; it never enumerates a directory. Installing
  a package that ships units therefore adds nothing to the boot graph — a
  unit runs only once something asks for it by name.

  There is one translation in the tree, not two. `slinit-systemd-convert`'s
  parser moved into `pkg/config` and both consumers share it, with the
  live path going through the converter's own emitter and then the real
  parser rather than assembling a description field by field. Two mappings
  would disagree about what a unit means the first time either changed,
  which is the worst failure available to a compatibility layer.

- **nginx in the demo VM, as a systemd unit.** `demo/systemd-units/nginx.service`
  is a stock unit in the shape distributions ship one — `Type=forking`
  with a `PIDFile`, `ExecReload`, `RuntimeDirectory` and a hardening
  block. It is the first end-to-end exercise of the path above, and what
  surfaced everything below.

- **A functional case that runs it**, and a `systemd/` subdirectory
  convention in the test harness that installs units where the fallback
  looks, mirroring the `initd/` convention already there.

### Fixed

- **Forking daemons were lost at startup, about two runs in five.** Two
  independent causes, the first hiding the second.

  The pid file was read exactly once, immediately after the launcher
  exited. A forking daemon writes that file from the child, after the
  parent it forked from is already gone, so it is routinely not there yet
  at that instant — measured with nginx, absent in 7 of 10 starts and
  appearing within a few hundred milliseconds. It is polled now, bounded,
  and on a goroutine because that path holds the ServiceSet lock and
  waiting inline would freeze every other service.

  The wait owns its deadline rather than leaning on the start-timeout
  timer already armed, because that timer only acts once a PID is known
  and on this path there is none yet. Trusting it would have wedged the
  service in STARTING forever, which is worse than the failure being
  fixed. Waiting is limited to a file that is absent or empty; present
  but unparseable is a real error and still fails at once, so a
  misconfigured service is not made to sit out the whole timeout.

  With that fixed the failures changed shape and exposed the second
  cause: the launcher's whole process group was SIGKILLed the moment the
  launcher was reaped. A forking service's daemon is in that group until
  it calls `setsid()` for itself, so slinit was racing its own daemon's
  detach and sometimes killing the process it was about to adopt. The
  group kill now happens only when the launcher exited badly, where there
  is nothing to adopt.

- **Stopping a forking service orphaned its workers.** The daemon's pid
  was signalled alone. Workers are the master's children and share its
  process group, so the master died and they did not — reparented to
  PID 1, outliving the generation that started them. nginx left a worker
  holding port 80 across a soft reboot and every later start failed to
  bind, so the demo VM came up failed from its second generation onward.

  The group is signalled now, resolved through `getpgid` rather than
  assuming it equals the pid, since an adopted daemon was forked by
  something else. `signal-process-only` opts out.

  The helper refuses to signal slinit's own process group. A pid file is
  operator-supplied input, and one naming anything inside that group
  would turn a service stop into a signal to PID 1 and every service
  under it.

  All three of these restore dinit behaviour rather than diverge from it:
  dinit's `kill_pg` gates on the same flag with the group as its default,
  and its bgproc path adopts a daemon with no group kill at all. The
  polling is the one deliberate divergence — dinit reads once too, and
  systemd polls.

- **Three defects in `slinit-systemd-convert`, all shipping.** Routing
  its output through the real parser found them immediately.

  `NoNewPrivileges` was emitted as `no-new-privs = yes`, a setting that
  does not exist; slinit rejects the file, so every converted unit that
  hardened itself this way was unloadable. It is an `options` member.
  `Description=` was emitted as a comment, so it survived in the file for
  a human to read and never reached the service. And twenty directives
  slinit implements as deliberate equivalents of systemd's were deferred
  to the operator with a note — the `protect-*` and `restrict-*` cluster,
  `private-tmp`, `system-call-filter`, the per-service directory
  directives, `nice` and `oom-score-adj`. Two of those notes named
  directives that do not exist, so an operator following them wrote a
  file slinit rejects.

  `RuntimeDirectory` was not cosmetic: */run* is a tmpfs, so a unit
  relying on it starts into a directory that is not there.

  The first defect survived because the converter's tests compared
  emitted text against expected strings, and the expectation carried the
  same misreading as the code. Round-trip tests now feed the output to
  the parser, which is the contract a string comparison cannot check.

- **`After=network.target` became a dependency on a service named
  `network`.** A missing dependency is fatal and that line is in nearly
  every unit a distribution ships, so almost none of them would have
  loaded anywhere without such a service. slinit has no target concept;
  `.target` references are dropped with a note naming them, mirroring how
  the LSB path drops `$all`. Real unit references still pass through.

- **The performance suite leaked services into PID 1.** Five cases
  benchmarked `slinitctl start` in a loop and cleaned up with `unload`
  alone. The benchmark leaves the service started, `unload` refuses a
  service that is not stopped, and the error went to */dev/null* — so
  every run leaked one loaded service, permanently, since removing the
  file on disk does not unload what is already in memory.

  62 had accumulated on the reference machine, invisible from the service
  directory: 79 services loaded against 22 files. The cost landed on the
  suite's own numbers — one case read 149ms against a 30ms baseline and
  looked like a fivefold regression, and PID 1's RSS read 21MB against
  15MB. Two cases exist specifically to detect a memory leak in slinit, so
  a suite that leaks services into the process it measures would
  eventually have been read as proof of the bug it was written to find.

## [2.4.4] — 2026-09-25

Supply chain and a second opinion. slinit gains signed SLSA3 provenance
for every command it ships, and a second CI that builds the published
tarball somewhere the Jenkins pipeline is not. One behaviour change
comes along with them, because writing the second CI is what found it:
a data race in the recovery debugger.

These are the repository's first two GitHub Actions workflows.

Verified: the provenance run is green across all 41 binaries, with the
attested digest checked by hand against the downloaded binary; the
tarball job is green end to end; and `go test -race -count=1 ./...`,
the command that caught the race, now exits 0 with none reported.

### Fixed

- **A data race in the recovery debugger.** `Start()` spawns a
  goroutine that read `d.tty.Fd()`, while `Stop()` closes that same
  file to unstick the goroutine's blocking read. `os.File.Fd()` reads
  the state `Close()` writes without taking the file's mutex, so a
  `Stop()` arriving before the goroutine got that far was a genuine
  race — and losing it means polling a descriptor number the runtime
  has since handed to something else. The fd is now read in `Start()`,
  before the goroutine exists, and passed in.

  It survived this long because it is timing-dependent. The test
  covering it passes ten times out of ten on its own and fails only
  under a full `go test -race ./...` on a loaded machine, which is why
  it never showed up in CI. The window is narrow and the debugger only
  runs in recovery mode, but the process it would corrupt is PID 1.

### Added

- **SLSA3 provenance for all 41 Go commands.** Each release binary now
  ships a signed `.intoto.jsonl` recording the exact build: argv,
  environment, Go toolchain, and the commit it came from, verifiable
  with `slsa-verifier`.

  The builder emits exactly one binary per invocation and offers no way
  to batch, so this is 41 config files under `.slsa-goreleaser/` and a
  matrix over them rather than a single file. 41, not the 42
  directories under `cmd/`: `slinit-resource` is the OCF resource
  agent, POSIX shell rather than Go, and the xbps template leaves it
  out of `go_package` for the same reason.

  `CGO_ENABLED=0` here, which diverges from the xbps package. `pkg/utmp`
  carries a no-cgo fallback so everything still compiles, but `slinit`,
  `slinitctl`, `slinit-shutdown` and `slinit-logouthookd` built this way
  record nothing to utmp or wtmp — `who` and `last` go quiet. Static,
  reproducible binaries were judged the better trade for an artifact
  people download and verify; the packaged binaries are unaffected.

- **Tarball verification.** A GitHub Actions mirror of the Jenkins
  pipeline: vet, build every command, unit tests under the race
  detector, smoke test, archive.

  Running the same steps twice is only worth something because the two
  runners agree about almost nothing else — distribution, libc, where
  the Go toolchain came from, how many CPUs are visible. Agreement then
  carries information, and a one-sided failure is a finding rather than
  noise. The race above is what that looks like in practice.

  It builds the published tarball rather than the git checkout. That
  archive is what the xbps template consumes and what anyone
  downloading a release actually gets, and a repository can build
  cleanly while the tarball cut from its tag does not. With no tag
  given it verifies the latest *release*, which is not the latest
  *tag*: releases here exist only for minor versions.

## [2.4.3] — 2026-09-25

One fix, and it is the one that matters: eight concurrent
`slinitctl setenv` on a single service killed PID 1 and panicked the
kernel. v2.4.2 shipped with it, and the ISO built from v2.4.2 carries
it.

The bug was reachable from the control socket the whole time, by an
unprivileged-looking operation, with no unusual configuration. What
kept it hidden was not its rarity — a test for it has existed for
releases. That test had simply never run, because the performance
suite was stopping silently at case 46 of 92 and the case that
triggers the crash is number 47.

Verified: the reproducer fails under `-race` before the fix and passes
after; `go test -race ./pkg/service/... ./pkg/control/...` clean; the
full unit suite clean; 219/219 acceptance against a live ceres with
zero skips; and the crashing performance case itself now runs thirty
iterations of 240 concurrent writes without incident.

### Fixed

- **Concurrent `setenv` on one service killed PID 1.** Every control
  connection is served on its own goroutine, and `CmdSetEnv` reaches
  the per-service environment map through `SetEnvVar`/`UnsetEnvVar`
  without passing through the ServiceSet mutex. The map was bare. Two
  connections writing it at once is a Go runtime *fatal error*, not a
  panic any recover can catch — the process is gone, and when the
  process is PID 1 the kernel panics with it.

  "ServiceSet is mutex-protected, therefore the control path is safe"
  was the assumption; it does not hold for state hanging off a
  `ServiceRecord` that handlers reach into directly. Same shape as the
  `DirLoader` race fixed in 2.2.7.

  `envMu` now guards the map, taken in the leaf accessors only —
  `SetEnvVar`, `UnsetEnvVar`, `ResetEnv`, `GetAllEnv`, `BuildEnvSlice`.
  `BuildFullEnv` and `BuildEnvWithFile` reach the map through
  `BuildEnvSlice` rather than touching it, so the lock cannot nest and
  cannot deadlock against itself. `slinitctl show` was ranging over the
  map directly from a connection goroutine and now goes through
  `GetAllEnv`.

  Regression tests `TestServiceRecord_ConcurrentEnvMutation` and
  `TestServiceRecord_ConcurrentResetEnv`, both under `-race`.

- **The performance suite had been silently truncated at case 46 of
  92.** Case 430 ended with a best-effort cleanup — `rm-dep` for an
  edge the loop had already removed — written without `|| true`.
  Redirecting output to `/dev/null` hides the message but not the exit
  status, and a sourced case's status is its last command's, so
  `run.sh`'s `set -e` aborted the entire run there and printed nothing
  explaining why. Case 470, which crashes PID 1, is past that line and
  had never executed once.

  Case 380 carried the identical latent pattern and is fixed with it.
  `run.sh` now names the case and its exit code instead of stopping
  mutely, and says that a case fails on its last command — the specific
  confusion that let this sit, since every benchmark above the cut
  printed normally.

- **Two acceptance cases were asserting a world that no longer
  exists.** `03-essential-services` required `elogind` to be STARTED;
  sunlight-os runs the native `slinit-logind` and the elogind *service*
  is gone, though the package stays, since `pam_elogind.so` lives in
  it. `30-ready-notification` watched for the `STARTING` window after a
  plain `start`, which has blocked until the service settles since
  2.3.5 — the two-second hold was over before the first check, so the
  case reported "reached STARTED before READY=1" while the hold was
  working correctly. It reported a defect that was not there; the
  blocking start was itself the proof. It now passes `--no-wait`.

- **A performance case was timing an error path.** Case 440 listed
  `elogind` among eight services to stat in parallel. A name that
  fails to load does not fail the case, because output goes to
  `/dev/null` — it quietly measures `slinitctl`'s error path instead of
  a real status read, which corrupts the comparison against case 060
  that the case exists to make.

- **Case 310's premise was wrong.** It claimed to isolate the
  marshalling cost of a larger payload. Both `status` and `status5`
  issue exactly one handle lookup, one command and one reply; the
  payload explains nothing. The roughly twofold gap is `status`
  additionally walking the cgroup tree and fork+exec'ing an entire
  `slinit-journalctl`, unconditionally rather than behind `-l`. Every
  `status` figure in the suite is therefore about half subprocess
  spawn, cases 030, 070, 150 and 250 included. Documented in place, so
  nobody optimises marshalling chasing it.

## [2.4.2] — 2026-09-25

slinit itself is unchanged: no directive, opcode, flag or exit status
differs from 2.4.1. What lands here is the machinery STABILITY.md had
been describing without having, a way to see the metrics endpoint in a
browser, and three demo services that were teaching the wrong lesson.

Both commitments STABILITY.md listed as unbuilt are now in place. A
deprecated directive warns — from `slinit-check` while you edit, and in
the daemon log at boot — and `slinit-service(5)` marks each new
directive with the release it appeared in, with a test that fails if
the next one arrives unmarked. Nothing is deprecated yet and nothing
needed backfilling; the point was to have the machinery before the
first deprecation rather than alongside it.

Verified: 72 unit packages, 23/23 container cases, 10/10 Kubernetes
cases on kind, the last two run together rather than separately. The
QEMU functional suite last ran green at 225/225 for v2.4.0 and is not
re-run here — nothing in this release touches PID 1.

### Added

- **Two Kubernetes cases for the metrics endpoint**, `tests/k8s/`
  k09 and k10, taking the suite to ten.

  k09 runs a real Prometheus in the cluster and asks *it* whether the
  scrape worked. That is not what k08 does: reaching the endpoint and
  liking what you read is not the same as being scrapable. Prometheus
  parses the exposition itself and drops a scrape it dislikes — a HELP
  line for a metric that never appears, a TYPE that disagrees with the
  samples, a counter not ending `_total`. `curl` is happy with all of
  those. k09 asserts the target reaches `up`, that PromQL returns
  `slinit_service_up`, and that the restart counter is registered as a
  counter rather than a gauge, which is what `rate()` requires.

  Both flapping services carry `restart-limit-count = 0`. The default
  rate limiter is three restarts inside ten seconds, and a service that
  lives one second exhausts it in about three — slinit marks it failed,
  boot fails with it, and the container halts. k10's first version had
  no such line and passed anyway, reading `0 -> 3` and finishing just
  before the pod went down: it was measuring the restart limit rather
  than a climbing counter, and would have flaked on a slower cluster.
  It now reads `0 -> 7`. The demo's six-second cycle stayed under the
  limit by one restart, which is not a margin worth depending on.

  k10 covers what a single read cannot: a counter's value at an
  instant says nothing. It samples `slinit_service_restarts_total`
  repeatedly to show it never goes backwards while the pod lives, then
  replaces the pod and shows it starts lower — the reset semantics
  `rate()` depends on. `restartCount` is checked as an independent
  witness that the container really was replaced.

- **`demo/metrics/` — the metrics endpoint in a browser.** `./run.sh`
  builds slinit, wraps it in a busybox image as PID 1 with
  `--metrics-listen`, and brings it up alongside a Prometheus that
  scrapes it every five seconds. Prometheus lands on
  <http://localhost:9090>, the raw exposition on
  <http://localhost:9100/metrics>.

  Five demo services chosen so the numbers are not all zeroes: one
  that runs forever, one that exits every five seconds so
  `slinit_service_restarts_total` climbs at a visible rate, one that
  takes four seconds to start so startup times differ, one that fails
  on purpose so a service sits in `failed`, and the boot target. The
  README lists the queries worth typing first.

  It also says which two numbers lie in a container:
  `slinit_boot_kernel_seconds` reports the *host's* uptime, because in
  container mode there is no kernel of slinit's own to have booted,
  and `slinit_build_info` says `dev` because the demo skips the
  release `-ldflags`.


- **`slinit-service(5)` marks new directives with the release that
  introduced them**, and a test makes sure the next one does. The page
  opens with the convention — `(since X.Y.Z)` on the entry — and
  explains why it matters: service files are forward-compatible only,
  so the marker is what tells you the oldest slinit a configuration
  will run on.

  Nothing is backfilled and nothing needed to be. The commitment is
  forward-looking, and every directive slinit accepts today predates
  it: 286 shipped by v1.10.55 and `no-boot-marker` at v2.2.9, with
  none added since. Those are listed in a baseline file;
  `TestNewDirectivesCarrySinceMarker` fails on any directive that is
  neither in it nor marked in the man page, and a second test fails if
  a name lingers in the baseline after the parser drops it.

  The gap this closes is not theoretical. `no-boot-marker` arrived in
  v2.2.9 and was still absent from `slinit-service(5)` at v2.4.0 —
  found by hand two releases later, because nothing was checking.

- **Deprecation warnings, the machinery.** STABILITY.md has said since
  v2.3.7 that a deprecated directive "keeps working. Using it produces
  a warning from `slinit-check` and in the daemon log". Nothing did.
  Now the parser consults `features.Deprecation` for every directive it
  applies and calls `config.OnDeprecatedDirective`, which `slinit-check`
  wires to its `WARNING` channel and `slinit` to the daemon log at
  warning level. With no hook wired — every library caller, every test
  — the lookup is not even consulted.

  **Nothing is marked deprecated, so nothing warns yet.** That is the
  point: the rule says a deprecation is announced in a *minor* release,
  and the machinery had to exist before the first one rather than
  arrive with it. Marking one is now a table entry in
  `pkg/features/provenance.go` — `DeprecatedSince` and `ReplacedBy` —
  and a test fails until the CHANGELOG and `slinit-service(5)` say so
  too, so the announcement cannot be forgotten.

  Aliases are explicitly not deprecations, and a test enforces it:
  `termsignal`, `rlimit-addrspace` and `run-in-cgroup` are dinit
  spellings kept deliberately for the life of the major version.

### Fixed

- **`ssd-demo` reported a failed stop on any shutdown more than five
  minutes after boot.** Its supervised daemon is `sleep 300`, which
  exits on its own; the pidfile stays behind, and
  `slinit-start-stop-daemon --stop` then returns 5 — the LSB code for
  "`--stop` given a pidfile whose process is gone". Shutdown inside
  five minutes was clean, after it logged `stop command failed (exit
  code 5)`, which reads like a race and is a timer. The stop side now
  passes `--oknodo`: a daemon that is already gone is not a failed
  stop. The service reached STOPPED either way, so this was noise
  rather than a stuck teardown.

  It also now passes `--name`, which the start side always did. Without
  it, matching by pidfile checks only that `/proc/PID` exists, so a
  recycled pid would be signalled: measured, an unrelated `tail`
  holding the pid is killed without `--name` and survives with it.
  That narrows the window rather than closing it — a recycled pid that
  is itself a `sleep` still matches, and the demo VM runs several
  `sleep` loops — but the service file now says so.

  The sleeper itself is a day long now rather than five minutes. The
  number was never a timeout: nothing wanted the daemon to stop by
  itself, and while it did, the service kept reporting STARTED for the
  rest of the session with nothing left to supervise.
- **`bgprocess-demo` stopped supervising anything an hour in**, for
  the same reason. Its launcher backgrounded `sleep 3600`, and the
  service is `restart = no`, so once that exited slinit saw the
  tracked pid disappear and took the service down — a demo about
  pid-file tracking, quietly untracked. Also a day now.

  `supervise-demo` is deliberately not changed: its child exits after
  a second on purpose, because counting respawns is what it exists to
  show.


- **`namespace-demo` could not be stopped, only killed.** It runs as
  PID 1 of its own PID namespace, and the kernel does not deliver a
  signal to a namespace's init unless that process installed a handler
  (`pid_namespaces(7)`). With no `trap`, SIGTERM was discarded, so
  every shutdown waited out the 3-second `stop-timeout` and logged
  `stop timeout exceeded, sending killed` for a service that was doing
  exactly what the kernel specifies.

  Adding `trap` is the obvious fix and does not work on its own: a
  POSIX shell runs a trap only after the current foreground command
  returns, so a trapped TERM sits behind `sleep 30` for up to thirty
  seconds. The sleep is now backgrounded and the shell blocks in
  `wait`, which is interruptible. Measured in a real PID namespace:
  no trap and trap-with-plain-sleep both survive SIGTERM; trap with
  `sleep & wait` exits in 0.01s.

  Also on that line: the demo printed a literal `$` where it meant to
  print its PID. slinit expands `$VAR` at parse time and collapses
  `$$` to one `$`, so showing the shell's `$$` needs `$$$$`. It now
  reports `PID inside namespace: 1`, which is the thing the demo
  exists to show.

  `stop-timeout-demo` is deliberately left alone — it carries
  `trap '' TERM` on purpose, and its escalation message is the point.


## [2.4.1] — 2026-09-24

One fix, in `slinit-logind`. **Upgrade if anything on the machine asks
login1 which session a pid belongs to** — a desktop portal, a session
tracker, `loginctl`-style tooling — on a host where processes live
under systemd-style session scopes.

Verified the way CI does it — `go vet` clean, `go test -race -count=1
./...` green across all 72 packages that have tests — and by mutation:
with the check removed, the two cases that stand in for the CI failure
fail again.

The QEMU functional suite last ran at 225/225 against the v2.4.0 tree.
It is not re-run here, and would not have caught this anyway: exactly
one of its 225 cases touches `slinit-logind`, and it exercises
`KillUserProcesses`, not pid-to-session resolution. This bug's natural
habitat is a login session, which the demo VM does not have.

### Fixed

- **`slinit-logind` resolved any pid on a systemd host to a session it
  had never heard of.** `findSessionByCgroup` has two layouts to
  handle: the flat one slinit-logind writes
  (`/sys/fs/cgroup/`*id*, elogind's), and systemd's nested
  `.../session-`*id*`.scope`, kept so a record written by an older
  daemon stays resolvable. The flat branch checked that a session
  record existed before trusting the name; the nested branch returned
  whatever it scraped out of the path. On a host running systemd every
  process sits under a session scope, so `GetSessionByPID` answered
  with an object path for a session that does not exist, instead of
  `NoSessionForPID`. `GetUserByPID` was unaffected — it re-reads the
  record and falls through when it is missing.

  Both layouts now consult the same existence check. The parsing moved
  into `sessionFromCgroup`, which takes the content and an `exists`
  callback, so it can be driven against chosen input rather than
  against whatever cgroup the test process happens to live in — the
  previous test kept its own copy of the parser, which is how a bug in
  the original went unnoticed while the copy stayed correct.

  Found by CI. It could not reproduce from a desktop terminal, whose
  cgroup has no `session-` component, and reproduced on every login
  session and build agent.


## [2.4.0] — 2026-09-24

A documentation release. No change to how slinit runs: the control
protocol, the service-file grammar, the CLI surface and every exit
status are exactly what 2.3.9 shipped. What changed is how much of
that a reader can trust, after a pass over all 66 Markdown files that
checked each claim against the code rather than against the previous
revision of the claim.

Three of the findings were not stale numbers but statements that had
become untrue:

- **The README and `slinit(8)` both said logind session and seat
  management remains "intentionally out of scope".** `slinit-logind`
  has implemented it since v2.3.1 and runs GDM with GNOME 48. Both now
  say what is actually out of scope — systemd's unit object model on
  D-Bus, and the ecosystem daemons.
- **`slinitctl(8)` never mentioned `show`**, while STABILITY.md points
  scripts at `slinitctl show` twice as *the* stable machine-readable
  surface. STABILITY.md's own rule is that anything undocumented is
  not promised, so the two contradicted each other.
- **CLAUDE.md and EXAMPLES.md both cited `activation-timeout`** as an
  existing directive to reason about. It exists nowhere: not in the
  parser, not in the man pages, not in dinit.

### Added

- **`slinit-logind(8)`** — the daemon had shipped in v2.3.1 without a
  man page, and was the last binary without one. Covers the D-Bus
  surface, the `/run` trees it owns and the ones it provides for
  libelogind, why `/run/systemd/system` is deliberately absent, and
  why session activity follows the foreground VT.
- **`slinit-shutdown(8)` gained the seven options it accepted but
  never documented**: `-f`/`--force`, `-n`/`--no-sync`, `-d`/
  `--no-wtmp`, `-w`/`--wtmp-only`, `--no-wall`, `-i`/`--interactive`.
- **`slinitctl(8)` gained `show`** and the `analyze` subcommands
  (`critical-chain`, `dot`, and `plot`, which is a documented
  not-implemented stub).
- `slinit-journald(8)` gained `-version` and `-volatile-dir`;
  `slinit-service(5)` gained `no-boot-marker`, the one directive of
  287 it was missing.
- **STABILITY.md now covers the metrics endpoint and the container
  results file.** Eleven metric names are served at `/metrics` and
  people build alerting rules on them, which makes them an interface:
  names and types are fixed within a major, new ones may appear, and a
  `_total` counter stays monotonic. `/run/slinit/container-results` is
  read by whatever supervises a container, so its file names and their
  meaning are covered too.
- `pkg/features` gained a `finit` source. The README has listed finit
  as an upstream since v2.2.9, but the enum had no value for it, so
  `CmdSwitchRoot` and `CmdSuspend` were filed as slinit-native
  inventions.

### Changed

- **`tools/stats` classifies the feature surface through
  `pkg/features`** instead of its own regex, so it and
  `slinit-supports` cannot disagree about what a directive is. It had
  counted every `case "x":` label in the parser and reported 318; 290
  are directives, and the rest are values an operator can never type —
  service types, scheduling policies, NUMA policies, bare `yes`/`no`.
  Service options and reply codes now get their own lines instead of
  being folded into the directive and opcode totals.
- **`doc/features.md` says how much of itself is curated.** 180 of its
  366 entries are auto-placeholders that fall back to `slinit` as
  their source, so the `slinit` group read as a list of 201 inventions
  when 180 of them are simply un-triaged. The generator now counts its
  own placeholders at render time, which means a regeneration cannot
  drop the caveat — as it had dropped the previous hand-written
  preamble.
- **STABILITY.md admits what it describes but does not have.** Two of
  its commitments — "since X.Y.Z" markers in `slinit-service(5)`, and
  deprecation warnings from `slinit-check` and the daemon log — are
  not built. Nothing is deprecated yet so nothing has been missed, but
  a policy describing machinery nobody wrote is worse than one that
  names the gap. Both now say so, with a section listing them.
- STABILITY.md's History gained v2.3.9's cgroup-directory reclamation.
  Nothing documented promised the directory would outlive the service,
  but an external script writing into a stopped service's cgroup would
  now find it gone, and "a setup could be relying on it" is the test
  this policy applies. It belonged in a minor.

### Fixed

- **`tests/performance/ssh/README.md` printed a command that fails.**
  It told the reader to run `cases/30-ctl-status.sh`; the file is
  `030-ctl-status.sh`, as are all 92 cases. Its section heading had
  also outlived four releases, and the template it hands new
  contributors used a two-digit prefix.
- **`demo/README.md` documented one of `run.sh`'s ten flags.** The
  other nine are boot modes — rescue, emergency, the two debug shells,
  `confirm-spawn`, `panic-after` — each mapping to the kernel-cmdline
  key a real machine would use, which makes them the cheapest way to
  exercise those paths. Now a table.
- **`slinit(8)`'s `SEE ALSO` listed 28 pages and missed 14**,
  including every journal binary, both container tools, all three
  migration converters, and `slinit-logind` itself. `AUTHORS` credited
  three of the seven upstreams.
- **`tests/functional/README.md` now says that a skipped case reports
  PASS.** Roughly one case in ten skips, for want of cgroup v2,
  `util-linux`, `/etc/machine-id`, a TPM or NUMA in the VM. This is
  not housekeeping: `164-slice-hierarchy` asserts exactly the
  behaviour v2.3.9 fixed, and had been skipping since it was written —
  which is how `slice` came to be dropped by the loader for the whole
  life of the directive while keeping a green test.
- Counts corrected wherever they appear: 2111 → 2196 unit tests, 79 →
  81 Go dirs, 302 → 330 `_test.go` files, 29 → 34 packages, 35 → 42
  binaries, 218 → 225 functional cases. "27 fuzz targets" was right
  about `tests/fuzz` and wrong about the repo, which has 40 — the
  other 13 sit beside the code they exercise, so `go test -fuzz=...
  ./tests/fuzz` reaches two thirds of the surface.

### Verification

Checked across all 43 man pages and found clean: cross-references,
cited filesystem paths, every flag of every binary against its page,
and every declared default against the constant behind it.
`slinit-service(5)` was checked in both directions — every directive
the parser accepts is documented, and every directive documented still
exists.

72 unit packages pass. The QEMU functional suite has not been re-run
for this cut; it last ran for v2.3.5. No binary behaviour changed, so
nothing in this release could move it.

## [2.3.9] — 2026-09-23

A soft-reboot release. Every fix below was found by driving the demo VM
through repeated soft reboots and looking at what came back wrong — a
missing blank line that turned out to be a lost terminal, a kernel boot
time that grew with each generation, a `slice` directive that had never
worked on its own, cgroup directories nobody reclaimed, and a hurried
reboot that could break every boot after it.

This is a patch. Everything here is a bug fix or an additive protocol
extension, which is what [STABILITY.md](STABILITY.md) allows in one.
Two of the fixes are visible from outside, though, so they are listed
again under `Changed` with what to check.

Verified: 72 unit packages including `-race` on `pkg/service` and
`pkg/control`, plus the demo VM across repeated soft reboots. The
stop-command grace got a controlled comparison: on 2.3.8 and on this
build the immediate kill fires at the same point in the teardown, right
after `persist-journal-mount`, and where 2.3.8 logged three
`stop command failed (killed by signal 9)` and then failed to start
`ssd-demo` and `supervise-demo` on the next boot — and on every boot
after that — this build logs none and brings both back. The QEMU
functional suite has not been re-run for this cut; it has not run since
v2.3.5.

### Fixed

- **A soft-rebooted slinit lost the boot console's colour and its
  teardown separator.** `syscall.Exec` inherits fd 1 and fd 2, and the
  outgoing instance had them pointing at its own catch-all pipe — whose
  reader dies with the process image. The next generation repaired the
  descriptors by reopening `/dev/console`, but only after it had already
  asked `isTerminal(1)` at the top of `main`, so it spent the rest of
  its life believing it was not on a terminal: no ANSI green on
  `[ OK ]`, and no clear-line before the `[STOPPD]` cascade, which is
  why the blank line after `Shutting down slinit (...)` was there in one
  generation and missing in the next. `SoftReboot` now drains the
  catch-all and puts fd 1/2 back on the console before the exec, and the
  repair path re-samples `isTerminal` so a soft reboot performed by an
  older slinit is handled too. Draining before the exec also stops the
  last lines of the outgoing generation from dying in the pipe.
- **`slinitctl boot-time` reported the machine's uptime as the kernel's
  boot time after a soft reboot**, a figure that grew with every
  generation (`20.150s (kernel)`, then `22.180s`, on a machine whose
  kernel took 550ms). The kernel does not restart during a soft reboot,
  so the new generation cannot measure it; the real figure now travels
  in the soft-reboot snapshot, alongside a count of generations.
  `boot-time` gained a line saying which soft reboot this is and how
  far into the machine's uptime it started. A snapshot from a slinit
  that predates the fields says "kernel time not carried across the
  soft reboot" instead of substituting the uptime.

- **`slice` was ignored unless `cgroup` was set too.** The loader
  applied it only inside the branch guarded by a non-empty `cgroup`, so
  a service configured with `slice` alone ran in the daemon's default
  cgroup — no grouping, no per-slice limits, and no diagnostic saying
  so. `slinit-service(5)` documents slice as sufficient on its own
  ("**cgroup** or **slice** must be set"), and `slinitctl run --slice`
  relied on exactly that. An explicit `cgroup` still wins when both are
  present.
- **A service's cgroup directory is now reclaimed when it stops.**
  slinit creates these itself and nothing removed them, so every
  `slinitctl run --slice=NAME` left one behind — the transient units are
  named `run-<rand>`, so the names never repeat and the directories
  accumulate without bound, surviving soft reboots because a soft reboot
  does not touch cgroupfs. Measured on the demo VM: five invocations,
  five directories still present three soft reboots later. The removal
  is an `rmdir`, so a cgroup that still holds processes or child cgroups
  is left untouched, and a service with neither `cgroup` nor `slice` is
  skipped entirely — its effective path is the daemon-wide default that
  every other unconfigured service shares.
- **One hurried soft reboot could break every boot after it.** `shutdown
  <kind> now`, and `--fast`/`--superfast` on a soft reboot, SIGKILLed
  every service PID at once — and a `scripted` service reports its
  *stop-command* as its PID once the start command is gone. So the
  cleanup script was shot mid-flight. For a service whose daemon is
  detached (`slinit-start-stop-daemon`, `slinit-supervise-daemon`) that
  script is the only thing that ever stops the daemon, so the daemon
  survived with its pidfile intact and the next boot's `--start` refused
  to start over it, exiting 1. The failure then repeated on every
  subsequent boot, hurried or not, until a full kernel boot cleared the
  orphan. A stop-command already running now gets one second before the
  SIGKILL; everything else still dies at once. No other service type was
  affected — `ProcessService` reports its main process and
  `BGProcessService` its daemon, and neither puts the stop-command's pid
  in `PID()`.

### Changed

- **A stopped service's cgroup directory disappears.** It used to
  linger, so anything that wrote to `/sys/fs/cgroup/<slice>/<service>/`
  while the service was down found it there. slinit recreates the
  directory and rewrites every setting from the service's configuration
  on the next start, so nothing slinit manages is lost — but an external
  script that pokes at a stopped service's cgroup needs to create the
  directory itself, or run while the service is up.
- **`shutdown <kind> now` takes up to a second longer when a
  stop-command is running.** That second is the fix above; services
  themselves still die at once, and nothing waits on a stop-command that
  has already finished, which is the normal case. To confirm which
  behaviour a binary has: run a hurried shutdown and watch for
  `stop command failed (killed by signal 9)` — present on 2.3.8 and
  earlier, gone here. A script that outlives its second logs
  `stop command still running after 1s, sending SIGKILL` instead.

### Added

- `BootTimeInfo` carries the soft-reboot count and the generation's
  start uptime in an optional trailing block on `RplyBootTime`. Older
  clients stop reading before it; a newer client talking to an older
  daemon finds no tail and reports a plain boot.
- The soft-reboot snapshot gained `kernel_boot_ns` and `soft_reboots`.
  Both are optional, so snapshots round-trip in either direction.

## [2.3.8] — 2026-09-23

A container and observability release: slinit gets a Prometheus
endpoint, `slinitctl shutdown` gets three faster gears, and the Docker
and Kubernetes suites that found most of the fixes below are in the
tree.

**This is a patch number carrying two behaviour changes that
[STABILITY.md](STABILITY.md) would have put in a minor** — the
container exit code for a requested stop, and what `shutdown <kind> now`
does. Both are in `Changed` below, with what to do about them. Read that
section before upgrading if you script either. The deviation is recorded
in STABILITY.md's History, next to v2.3.5's.

Verified: 72 unit packages, 23/23 container cases, 8/8 Kubernetes cases
on kind. The QEMU functional suite has not been re-run for this cut.

### Changed

- **`slinitctl shutdown` now has four degrees of haste.** Typing `now`
  used to be the same as leaving the time out, because `now` was
  already the default. It now means what it sounds like:

  | Command | What it does |
  |---------|--------------|
  | `slinitctl shutdown halt` | unchanged: SIGTERM, each service's `stop-timeout`, then SIGKILL; sync, unmount, syscall |
  | `slinitctl shutdown halt now` | SIGKILL the services at once — a long `stop-timeout` can no longer hold the machine up; still syncs and unmounts |
  | `slinitctl shutdown halt --fast` | no teardown at all: sync and the syscall, as `reboot -f` does |
  | `slinitctl shutdown halt --superfast` | the syscall alone — no sync, no utmp record, as `reboot -ff` does. Unwritten data is lost and the next boot finds an unclean filesystem |

  Measured against a service that ignores SIGTERM and asks for a 10s
  stop-timeout: 10.3s for the plain form, 0.3s for the hurried ones.
  Neither `--fast` nor `--superfast` can be scheduled, the two refuse to
  be combined, and in container mode, where there is no syscall to make,
  both behave as `now`.

  On the wire this is an optional flags byte after `CmdShutdown`'s type
  byte. A daemon that does not know it reads the type and ignores the
  rest, which is the graceful path — so a new `slinitctl` against an
  older daemon degrades to today's behaviour rather than failing.

- **A requested stop ends a container with 0, not 1.** `slinitctl stop`
  on a container's workload left nothing running, and slinit called that
  a boot failure: exit 1 and `ERROR: Boot failure detected`, for
  something the operator had just asked for. In Kubernetes that is a
  `Failed` pod after a deliberate `kubectl exec … slinitctl stop`.
  Container mode now separates the two — nothing running because a stop
  was requested exits 0 with `All services stopped on request`, while
  nothing running with nobody asking is still a boot failure with exit 1.
  A workload that ran to completion still reports its own code either
  way. `slinitctl shutdown halt now` remains the direct way to end a
  container.

### Fixed

- **`slinitctl shutdown softreboot --fast` halted the machine.** Both
  `--fast` and `--superfast` go to `reboot(2)`, and the type-to-command
  mapping quietly fell through to `LINUX_REBOOT_CMD_HALT` for anything
  it did not recognise. A soft-reboot is not a kernel operation — it
  re-executes slinit in place — so asking for one in a hurry printed
  `reboot: System halted` and the box was gone. `remain` had the same
  hole.

  The haste flags describe work skipped on the way to the kernel, so
  they now only choose a syscall path when the kernel is where the
  request ends. A soft-reboot, `remain`, container mode and anything
  where slinit is not PID 1 all take the kill path instead, hurrying
  the teardown — which for a soft-reboot is the whole of it.
  `slinitctl shutdown softreboot now` was always correct and is
  unchanged. `shutdown.KernelShutdownCmd` now reports whether a type is
  a kernel operation at all, and the force paths say so in the log
  before falling back to a halt.

- **`slinitctl reboot`, `halt` and `poweroff` exist now.**
  `slinitctl.8` has described them as top-level shortcuts for a while —
  "provided so `slinitctl reboot` works as muscle-memory from other init
  systems" — but nothing implemented them: the dispatcher answered
  `Unknown command: reboot`. They now route to the same code the long
  form uses, so they take the same time argument and the same flags:
  `slinitctl reboot now`, `slinitctl halt --fast`, `slinitctl poweroff
  +5`, and `kexec` / `softreboot` too.

- **A container's log is clean now.** slinit no longer warns about a
  missing `/etc/machine-id` in container mode: images routinely ship
  without the file, the identity belongs to the runtime, and there is no
  reboot for it to stay stable across, so the advice ("run
  slinit-init-maker") was not actionable — and it was the first line of
  every `docker logs`. Mount a machine-id in if the journal's host
  identity has to persist. The warning is unchanged for a normal boot,
  where it means something. `journal.SetTransientIDWarning` controls it.
  The clear-line escape slinit writes when shutdown begins is also
  skipped when the console is not a terminal.

- **Three things wrong with what a container's log said.** Reading a
  failing pod's output showed all of them at once:
  - **ANSI colour was emitted even when the output is not a terminal.**
    Colour depended on `NO_COLOR` alone. A container's stdout is the
    runtime's log stream, so the escape sequences were noise, and
    viewers that strip them partially rendered `[ OK ]` as `[ OK []`.
    Colour is now decided by whether the output is a terminal, checked
    before the catch-all logger redirects stdout (asking later always
    answers "no").
  - **A service that died printed `[ OK ]`.** Outside shutdown, a stop
    event rendered with the success marker, so a crash produced an ERROR
    line about the exit code followed by `[ OK ] name`. Stops now render
    as `[STOPPD] name` whether or not the system is shutting down.
  - **The exit reason contradicted itself.** The event loop called every
    "all services stopped" a boot failure, which the container path then
    followed with "workload finished". In container mode the loop now
    reports the fact and lets the container path say what it meant.

- **A workload that succeeded made the container exit 1.** With the boot
  service as the workload, slinit took its exit code — unless that code
  was 0, in which case "all services stopped without a shutdown" was
  read as a boot failure and reported as 1. A Kubernetes Job that did
  its work landed in `Failed`, and `docker run` said the job had failed.
  slinit now distinguishes a workload that ran and finished from
  services that stopped without ever producing a result: the first hands
  over its code, 0 included, and only the second is a boot failure.
  Found by the new Kubernetes suite; the Docker suite only tested a
  non-zero code.

- **`docker logs` went silent once boot finished.** slinit mutes the
  catch-all's console tee when the boot target comes up: on real
  hardware that console is a serial line it shares with getty, and
  `/run/slinit/catch-all.log` keeps the full record. A container has
  neither — the console is the runtime's log stream, and the file dies
  with the container — so everything after boot went nowhere an
  operator could reach. A service crash-looping to its restart limit
  produced no output at all, and neither did the boot failure that
  ended the container. The tee is no longer muted in container mode.

### Added

- **A Prometheus endpoint: `slinit --metrics-listen host:port`** (or
  `unix:/path`), serving `/metrics`. Off unless asked for.

  It exposes what slinit already counts, and nothing else: kernel and
  userspace boot time, whether the boot target is up, services by state,
  and per service whether it is up, whether its last start failed, how
  long it took to start, and how many times the supervisor has restarted
  it. Per-service series are the point — they are what says *which*
  service is flapping. Restart and watchdog counts are counters that
  only go up; the rest are gauges read at scrape time, so an endpoint
  nobody scrapes costs nothing.

  The HTTP is written out by hand rather than with `net/http`: this runs
  in PID 1, and a scrape needs a request line, a status line and a body.
  The endpoint costs the daemon 57 KB, against the megabytes `net/http`
  would have added. There is no keep-alive, no second route, and a
  deadline so a client that connects and says nothing cannot hold a
  connection.

  A unix socket is the safer choice where the scraper is local: the
  metrics name every service and say when each restarted. The socket is
  created 0666 for a non-root scraper, and replaces one left behind by a
  crash.

  Covered by container case 23 (scraped from the host, including a
  service killed from outside and its counter moving) and k8s case k08
  (the kubelet's own httpGet probe against `/metrics`, plus a scrape
  from a second pod through a Service, with the `prometheus.io/*`
  annotations).

- **Ten more container cases (11-20).** Shutdown requested from inside
  with each type (`halt`, `poweroff`, `reboot`, `softreboot`), restart
  after an external SIGKILL, the container ending when nothing keeps the
  boot target up, post-boot log visibility, slinit as PID 2 under
  `docker run --init`, `docker pause`/`unpause`, a service hitting
  `--memory` without taking the container with it, PID 1 surviving
  `--pids-limit` exhaustion, process-tree cleanup on stop, and SIGHUP
  as a no-op.

- **`tests/k8s/`: slinit as a Kubernetes workload.** Six cases on a
  local [kind](https://kind.sigs.k8s.io/) cluster, where a kubelet
  rather than a runtime CLI is in the middle: pod lifecycle and
  `kubectl exec`, a batch workload's exit code deciding Succeeded vs
  Failed, `kubectl logs` carrying the reason a pod died, `restartPolicy:
  Always` restarts, readiness and liveness probes driven by `slinitctl`,
  and a SIGTERM-ignoring service killed by slinit rather than by the
  kubelet at the end of the grace period. Service files arrive as a
  ConfigMap. The cluster is created once and reused; its kubeconfig
  stays in `tests/container/_build`, leaving `~/.kube/config` alone.

## [2.3.7] — 2026-09-22

A container-mode release, and the first to ship a written stability
commitment ([STABILITY.md](STABILITY.md)). **Upgrade if you run slinit in
containers:** a workload that exits immediately left `slinit -o` running
forever, and a container that failed to start gave no reason in
`docker logs`. No wire protocol change, no config surface change, no
upgrade action.

Verified with the new `tests/container/` suite on Docker 29.7: 10/10
cases, and a 200-cycle spawn/shutdown soak with no failures and no
runtime SIGKILLs (ready p50 403ms / max 591ms, stop p50 1219ms / max
1290ms, stop time dominated by a deliberate 1s stop-timeout).

### Fixed

- **A boot service that exited instantly left slinit waiting forever.**
  The boot cascade runs before the event loop, and the service set only
  created its "a service went inactive" channel when the loop first
  asked for it. A service that died in that gap had its notification
  dropped, so the loop never noticed that nothing was running. In a
  container, `slinit -o` whose workload exited at once never exited
  itself. As bare-metal PID 1, the same boot hung without reaching the
  recovery menu. The channel now exists from the start, and the
  notification waits for the loop.
- **The last log lines before an exit were lost.** `os.Exit` skips the
  deferred catch-all `Stop()`, so whatever was still in the catch-all
  pipe never reached the console. Those are the lines that say why
  slinit is exiting: a container with a missing service exited 1 with
  nothing in `docker logs` but startup warnings. Every exit from `main`
  now drains the catch-all first, with a 2s cap in case an orphan still
  holds the pipe open.
- **Two warnings on every container start.** slinit re-set the hostname
  from `/etc/hostname`, although the runtime had already set it to the
  same value, and the call failed without `CAP_SYS_ADMIN`. It now does
  so only when the name differs. The interactive boot debugger no longer
  starts in container mode. It failed to open a `/dev/console` that does
  not exist without a tty, and its reboot and poweroff actions take the
  bare-metal shutdown path, which bypasses the container exit code.
- **`slinit-logind`: the GDM greeter stayed blank after a quick
  logout.** Every session reported `Active=yes` forever, and
  gnome-shell's greeter fades its login dialog back in only when its
  session's `Active` changes to true. Session activity now follows the
  foreground VT, the way elogind decides it. `Seat.ActiveSession` and
  `Seat.Sessions` are updated as sessions change, where they used to be
  fixed at startup. `ActivateSession*` and `Seat.SwitchTo` really switch
  VTs. Still open: after a logout shorter than gdm-x-session's 10s
  registration delay, the re-used greeter shows but its password field
  stays inactive; `slinitctl restart gdm` recovers.

### Added

- **`tests/container/`: slinit as PID 1 of a real container.** Ten
  host-driven cases pin container mode's contract under Docker: exit
  code propagation (including 128+signal), fast failure on a broken
  service tree, zombie reaping, SIGINT and SIGRTMIN+3/+4/+5 halt codes,
  stop-timeout and SIGTERM escalation, `docker exec slinitctl`, and a
  read-only rootfs. `soak.sh` repeats the spawn/shutdown cycle (100 by
  default) and reports non-zero exits, runtime SIGKILLs and slow stops.
  Before this suite, container mode was only exercised with slinit as a
  child of a shell. Its first run found the first three fixes above.
  Podman is accepted but has not been run.

- **`STABILITY.md` — a written stability commitment.** It says which
  surfaces are stable and for how long: `CPVersion=7` until v4.0.0,
  service directives not removed or reinterpreted within a major, and
  `slinitctl` exit statuses. It also sets the semver rules the releases
  follow and the deprecation path, and says what is not covered: the Go
  packages under `pkg/` and human-readable output. Its History section
  records two earlier deviations. v2.3.5 changed `slinitctl start` in a
  patch release. The v2.3.0 entry below says an older parser silently
  skips an unknown directive, but it has always been a load error.

### Compat

- Wire protocol, config surface, package manifests: unchanged.
- Runtime deps: unchanged.
- **The boot debugger (Ctrl-B at boot) no longer runs in container
  mode**, including under `docker run -t`. Under STABILITY.md's rules
  this is a fix, not a removal: without a tty it could not start, and
  with one its reboot and poweroff actions took the bare-metal shutdown
  path, so the container's exit code was never written.
- **`slinit-logind` sessions on a background VT now report
  `Active=no`, `State=online`**, and `ACTIVE_SESSIONS` in
  `/run/systemd/users/*` lists only foreground sessions. elogind has
  always behaved this way. Sessions without a seat (ssh) and seat0
  sessions without a VT number stay active, as before.

## [2.3.6] — 2026-09-21

A PID-1 safety release. **Upgrade if you run slinit as init on a machine
with a keyboard:** on v2.3.5 and earlier, Ctrl+Alt+Del pressed during
boot panics the kernel. No wire protocol change, no config surface
change, no upgrade action.

### Fixed

- **Ctrl+Alt+Del during boot killed PID 1, and the kernel panicked.**
  Observed as `Kernel panic - not syncing: Attempted to kill init!
  exitcode=0x00000200` on a rescue-mode boot.

  `InitPID1` turns off the kernel's own Ctrl+Alt+Del handling, so the
  key arrives as SIGINT to PID 1. The kernel only drops a signal to
  PID 1 when PID 1 has no handler for it. The Go runtime installs
  handlers for every signal at startup, so that protection never
  applies to slinit. Until `signal.Notify` claims a signal, the
  runtime's default governs it, and for SIGINT that default is
  `exit(2)`. slinit only claimed its signals in `EventLoop.Run`,
  roughly 1600 lines into `main`. Mounts, service loading and the whole
  start cascade ran before that point with nothing claimed. The same
  applied to SIGTERM, SIGQUIT, SIGHUP, SIGUSR1, SIGUSR2 and the
  systemd-compatible RT shutdown signals.

  The shutdown signals are now claimed as the first thing `main` does,
  and the event loop adopts that channel. SIGCHLD is deliberately still
  claimed later, by `Run`. Nothing reads it during boot, orphan reaping
  would fill the channel's buffer, and once the buffer is full the Go
  runtime drops further signals, including the Ctrl+Alt+Del this fix
  exists to catch.

- **Ctrl+Alt+Del did nothing at a recovery prompt.** With the panic
  fixed, the key was caught but never acted on while slinit waited at
  the boot-failure menu (`recovery.Present`, before the loop starts) or
  the collapse menu (`recovery.PresentCollapse`, after it returns). In
  both places the event loop is not running. The only way out was the
  60s auto-reboot. Both prompts now reboot on a shutdown signal. A
  single press reboots in about 2s, confirmed on real hardware.

- **Rescue and emergency mode read their own empty service set as a
  collapse.** `checkInactive` saw no running services, which is the
  whole point of rescue mode, and ended the event loop the moment the
  mode started. That closed the signal channel, which is the other
  reason Ctrl+Alt+Del did nothing there.

### Security

- **`_COMM`, `_EXE` and `_CMDLINE` in the journal could be forged.**
  The receiver was meant to trust only its own `/proc` snapshot of the
  sender, never the sender's word. But it overwrote those fields only
  when the snapshot succeeded. A sender that exited straight after
  logging kept whatever values it had claimed, so any local user could
  stamp log lines with any command name. The fields are now cleared
  before the snapshot: an entry from a vanished sender has no command
  attribution, rather than a forged one.

### Added

- **`tests/functional/cad-recovery-test.sh`**, a host-driven test. It
  boots a VM whose boot service cannot load, waits for the recovery
  menu, and presses the real key combination through QEMU's monitor
  (`sendkey ctrl-alt-delete`), not a `kill(2)` imitating it. Pass means
  the guest rebooted. Against a pre-fix build it reproduces the
  reported panic exactly, down to `exitcode=0x00000200`. `run-tests.sh`
  does not run it; run it explicitly.

- **Guards against the signal fix regressing.** Functional case 225
  checks that PID 1 keeps running after the signals it should survive
  (USR1, HUP, PIPE, KILL, STOP). `TestShutdownSignalSet` pins the
  signals it must claim instead: a signal dropped from that set gets
  Go's fatal default back. The unit test is needed because a guest VM
  cannot tell its own orderly reboot from its own panic.

- **The rest of the nosystemd.org checklist:** `#2913` (a message from
  a process that has already exited keeps its attribution, which is
  how the Security item above was found), `#6237` (an account named
  `0day` resolves by name, not as UID 0), and system-wide resource
  limits (a malformed rlimit is a load error, not silently ignored).

### Corrected

- **`#2460` is not a slinit bug.** v2.3.5 listed it as open and implied
  `slinitctl status` gets slower as the disk journal grows. It does
  not. `status` asks PID 1 over the control socket and is answered from
  the in-memory ring of at most 4096 events, whatever the size of the
  journal on disk. The linear scan only runs when you read a journal
  file explicitly, with `--file`, `--directory` or `-b` for a past
  boot. The test now bounds that path, and its comment says so. Of the
  checklist, only `#11810` (suspending twice) and `#72759` (ecryptfs
  unmount on logout) remain. Both need hardware or setup the test VM
  does not have.

### Compat

- Wire protocol, config surface, package manifests: unchanged.
- Runtime deps: unchanged.
- Journal entries from a sender that exited before its `/proc`
  snapshot now have empty `_COMM`/`_EXE`/`_CMDLINE`, where they
  previously kept the sender's claimed values.

## [2.3.5] — 2026-09-20

A correctness release for `slinitctl start`, plus the first slice of a
regression suite built from the systemd bug list on nosystemd.org. One
commit's worth of work; no wire protocol change, no config surface
change.

**Read the Changed section before upgrading if you script slinitctl** —
`start` now blocks until it knows the answer.

### Changed

- **`slinitctl start` now waits for the outcome and its exit code
  reflects it.** This is a behaviour change for every caller.

  It previously returned as soon as the daemon accepted the request:
  `handleStartService` writes the ACK straight after queueing the
  start, so `slinitctl start foo && echo ok` printed `ok` for a service
  that had just failed to launch. `dinitctl` has always waited and
  returned 1 on `FAILEDSTART`, so this was a parity gap as well as the
  shape of systemd#6478 ("systemctl should not consider active->failed
  as a successful operation").

  `start` now blocks until the service reaches a terminal state and
  exits non-zero on failed-start, start-cancelled, or stopped. The
  events were already on the wire — `allocHandle` auto-subscribes and
  `readReply` was discarding them; it now stashes them, because the
  daemon emits from the service state-machine goroutines and a fast
  service can report Started *before* the command reply arrives.

  **What to change in your scripts:** pass `--no-wait` where you
  relied on immediate return. The one case where this is not optional
  is a `triggered` service: it sits in STARTING by design until
  `slinitctl trigger` fires, so `slinitctl start` on one blocks until
  something else triggers it. The in-tree demo hit exactly this and
  deadlocked its own boot; `demo/services/trigger-autofire` now uses
  `slinitctl --no-wait start`.

  Performance figures move with it: the `CtlStart_*` cases in
  `tests/performance/ssh/` used to measure an IPC round-trip and now
  include service startup, which is what that tier's README always
  claimed to be measuring.

  `slinitctl run` is deliberately exempt. It has its own settling
  logic gated on `--wait` / `--collect`, so it starts the transient
  unit with `--no-wait`; otherwise a plain `slinitctl run` of a
  scripted unit would block until the command finished, which is the
  opposite of what that subcommand is for.

### Added

- **Regression suite derived from the systemd bug list on
  nosystemd.org.** Each case names the upstream issue it mirrors and
  asserts slinit does not have the equivalent defect — the value is
  less the regression cover than that each test documents a design
  decision by contrast.

  Unit: `#4863` (a NUL in a log line must not truncate the record),
  `CVE-2018-16864` (oversized lines stay bounded), `#5644`
  (`R! /dir/.*` must not escape the directory it was given — slinit
  does no glob expansion, and the test exists so adding it later
  cannot reintroduce the bug), `#1596` (`-n` selects the newest
  entries, `-r` only reorders them), `#6369` (a trailing-dot FQDN is
  refused cleanly, before anything is written).

  Functional: `#1143` (a wall-clock step must not wedge or spin PID 1),
  `#1312` + `#6478` (a failed hard dependency leaves the dependent down,
  without a restart loop, and the CLI reports it), Debian `#825394`
  (a detached background job survives session teardown), `#2402`
  (efivarfs is never mounted read-write), `#6620` (the log sink can
  turn over completely beneath a running producer without silencing
  it — slinit has no separate journal process whose restart could
  orphan a writer).

  Six items from the list remain: `#2913` (attributing messages from
  a process that has already exited), `#6237` (user names starting
  with a digit), system-wide resource limits, `#2460` (`status`
  latency with a disk journal), `#11810` (suspending twice) and
  `#72759` (ecryptfs unmount on logout). The last two need real
  suspend hardware and an ecryptfs setup.

### Compat

- Wire protocol, config surface, package manifests: unchanged.
- Runtime deps: unchanged.
- **Scripts calling `slinitctl start` may need `--no-wait`** — see
  Changed. This is the only upgrade action.

## [2.3.4] — 2026-09-20

One commit, two `slinit-logind` fixes, both surfaced within hours of
v2.3.3's ISO landing on ceres — by using the GNOME desktop rather than
by testing it. No wire protocol change; no config surface change.

**Upgrade if you run a graphical session**: without this, locking the
screen from the GNOME menu is a one-way trip.

### Fixed

- **A locked GNOME screen could never be unlocked.** The password was
  accepted every time — GDM logged `pid 1491 reauthenticated user 1001
  with service 'gdm-password'` — and the shield stayed up.

  gnome-shell lifts the lock screen from exactly one place
  (`js/ui/screenShield.js`):

  ```js
  this._loginSession.connectSignal('Unlock', () => this.deactivate(false));
  ```

  There is no verification-complete handler that does it. `/usr/bin/gdm`
  carries the string `UnlockSession` next to
  `org.freedesktop.login1.Manager`, so the chain is: shell asks GDM to
  reauthenticate → GDM calls `Manager.UnlockSession` → logind emits
  `Unlock` on the session object → the shell deactivates.

  `UnlockSession` was `return checkSess(id)`: it confirmed the session
  existed, answered success, and emitted nothing. GDM believed it had
  done its job and the shell was never told. `LockSession`,
  `UnlockSession` and the plural forms now emit, and the signals are
  declared in the session's introspection.

- **`Session.SetLockedHint` discarded the value**, so
  `loginctl show-session -p LockedHint` answered `no` with the screen
  plainly locked. It is stored now, and the write emits
  `PropertiesChanged`. Keeping it needs the `prop.Properties` handle
  that `prop.Export` returns and `registerSessionObject` used to drop on
  the floor; it is retained per session, which is what any future
  property update will need too.

- **`GetSessionByPID` failed for every process except a session's own
  leader.** `findSessionByCgroup` scanned for systemd's nested
  `session-<id>.scope` naming, which slinit-logind never writes — we
  place sessions flat at `/sys/fs/cgroup/<id>`, elogind's layout, where
  the session id is the FIRST path component. That is precisely what
  libelogind's `cg_path_get_session()` reads, and the whole reason the
  layout is flat.

  So the fallback only ever matched the one pid
  `findSessionByLeaderLocked` already covers, and missed everything
  forked from it: `GetSessionByPID` on a live desktop's gnome-shell
  answered `NoSessionForPID` while `/proc/<pid>/cgroup` read `0::/c2`.
  It also broke `/org/freedesktop/login1/session/self` for non-leaders;
  `.../auto` only worked because it falls back to the user's display
  session. The nested form is still accepted after the flat one, so a
  host that really does use systemd's layout stays resolvable.

### Known issues

Unchanged from 2.3.3: GDM's Wayland greeter still paints nothing
(`WaylandEnable=false` is the workaround), and `PauseDevice` /
`ResumeDevice` are declared but not emitted, so a VT switch away from
and back to a Wayland session is not expected to hand DRM master over
correctly.

### Compat

- Wire protocol, config surface, cmdline, package manifests: unchanged.
- Runtime deps: unchanged.
- elogind is still required — see 2.3.3.

## [2.3.3] — 2026-09-20

Point release on the 2.3.x line. Four `slinit-logind` commits plus one
log-rotation fix, all driven by bringing GDM + GNOME 48 up on ceres
against slinit-logind with elogind's daemon stopped. Five commits since
v2.3.2; no wire protocol change; no config surface removal.

The headline outcome: **GDM's greeter, a full GNOME login and a running
GNOME desktop all work under slinit-logind on Xorg.** The Wayland
greeter still comes up blank — that is called out under *Known issues*
rather than glossed, and it is not fixed here.

### Highlights

- **`org.freedesktop.login1.Manager` now has a property dict**
  (`cmd/slinit-logind/managerprops.go`, `802295b`). All 52 of
  elogind's Manager properties are served; previously the path
  answered method calls but carried no properties at all, so
  `loginctl show` came back empty and anything reading lid, AC or
  inhibitor state off the Manager silently used its own defaults.

  Where elogind reports what its `logind.conf` *would* do, we report
  what slinit-logind *actually* does: every `Handle*Key`,
  `HandleLidSwitch*` and `IdleAction` is `ignore`, because there is no
  evdev button watcher and no idle timer. That is also the better
  answer for the desktop — gnome-settings-daemon and
  xfce4-power-manager read these to decide whether logind already owns
  the key, and `ignore` tells them to handle it themselves. Same
  reasoning for `RemoveIPC=false` and `InhibitDelayMaxUSec=0`.
  `LidClosed`, `OnExternalPower`, `NCurrentSessions`,
  `NCurrentInhibitors`, `SleepOperation` and `RuntimeDirectorySize`
  are genuinely derived from procfs, sysfs and `/sys/power/state`.

- **`/run/systemd/users/<uid>` and `/run/systemd/seats/<id>` are
  rebuilt from every live session** (`cmd/slinit-logind/session.go`,
  `3b9381b`). This is what unblocked GDM.

  `sd_uid_get_sessions()` — the lookup mutter falls back to when
  `sd_pid_get_session()` comes up empty — reads nothing but the
  `SESSIONS` / `ACTIVE_SESSIONS` / `ONLINE_SESSIONS` arrays out of the
  user file, and we wrote only `NAME`, `STATE` and `RUNTIME` there. The
  fallback enumerated zero sessions and gnome-shell exited before
  painting. The seat record had the mirror-image bug: it was rendered
  from the single session being created, which clobbered the
  `IS_SEAT0` / `CAN_MULTI_SESSION` / `CAN_TTY` / `CAN_GRAPHICAL` flags
  written at startup, so `sd_seat_can_graphical()` began answering "no"
  the moment the first session appeared. Both are aggregates over every
  live session, so neither can be derived from the one at hand.

- **Sessions are reaped when their leader dies**
  (`cmd/slinit-logind/session.go`, `ccb9fc9`). `pam_close_session`
  calls `ReleaseSession` on a clean logout, but a crashed greeter or a
  SIGKILLed session never got there and the record stayed registered
  forever. The consequence is not subtle: gdm, seeing a greeter session
  still listed on seat0, refuses to start a replacement, so one crashed
  greeter wedges the display manager until the files under `/run` are
  deleted by hand. A goroutine now parks in `poll()` on the leader's
  pidfd — no timer, no cost while the session lives — and startup reaps
  records whose leader is already gone, since the state in `/run`
  outlives the daemon.

- **`Session.TakeControl` / `TakeDevice` are real**
  (`cmd/slinit-logind/device.go`, `ccb9fc9`). DRM master is claimed
  explicitly on `TakeDevice`, with elogind's EBUSY retry, instead of
  relying on the kernel's implicit grant to the first opener. Devices
  are tracked per session, so `ReleaseDevice` closes the one it names
  and `ReleaseControl` closes the rest — `TakeDevice` used to hand out
  a descriptor and deliberately leak ours, which left a
  master-holding DRM fd nobody could close.

- **The `self` and `auto` session object paths are served**
  (`cmd/slinit-logind/alias.go`, `7b757ad`).
  `/org/freedesktop/login1/session/self` is the caller's own session;
  `.../auto` is that, falling back to the display session of the
  caller's user. gnome-shell's greeter runs without `XDG_SESSION_ID` in
  its environment and builds a proxy on `.../session/auto` to find
  itself; with no object there the proxy still constructed, `Id` came
  back undefined, and the following `GetSession(null)` failed with
  "Argument string may not be null".

### Added

- Manager properties: all 52 from elogind's vtable, name- and
  signature-compatible. `TestManagerPropCoverage` pins the set against
  that vtable and `TestManagerPropSignatures` checks each getter
  marshals to the signature it declares.
- `/org/freedesktop/login1/session/{self,auto}` object paths, with the
  full Session method and property surface, resolved per caller.
- `Manager.GetSession("self"|"auto")`; `loginctl` passes `auto`
  whenever it is asked about the current session.
- `pid == 0` meaning "the caller" on `Manager.GetSessionByPID` and
  `Manager.GetUserByPID`, matching elogind, which resolves it from the
  bus message's credentials.
- `systemd1.Manager.GetUnitByPIDFD`, which polkitd reaches for before
  `GetUnitByPID` on every authorisation check.
- `--debug` now traces session setup: the leader pid, the resolved
  ancestor chain with comms, each cgroup migration with a read-back of
  where the pid actually landed, and the scope's settled membership.
  Session setup is the one place a post-mortem is useless — the
  gdm/gnome fork chain is gone within a second of a failure.

### Fixed

- `logfile-max-files` was briefly exceeded during rotation
  (`pkg/service/logrotate.go`, `abcbefd`). `rotateLocked()` renamed
  first and pruned second, leaving `maxFiles + 1` rotated files on disk
  in between; it now prunes to `maxFiles - 1` before the rename, so the
  rename brings the count to exactly `maxFiles`. Functional test 46 was
  intermittently failing on this and now also freezes the producer
  before counting — at `max-size=512` each rotated file lived under a
  millisecond, so `ls` raced the rotator both ways.
- The cgroup migration climbed the ancestor chain unconditionally. On
  gdm the second entry is `/usr/bin/gdm` itself, so the display manager
  was dragged into a session scope it could never be `rmdir`'d out of —
  the source of the litter of empty `/sys/fs/cgroup/c*`. Migration now
  stops at the first pid that verifiably lands in the scope; the trace
  above shows the caller is `gdm-session-worker` and that migrating it
  alone is sufficient.
- The `gdm-session-worker` `/proc` scan is now the fallback it was
  meant to be, running only when the ancestor chain found nothing. Run
  unconditionally it swept up the workers of *other* live sessions and
  moved them into the session being created, which on a machine with a
  greeter plus a logged-in user re-parented the wrong one.

### Changed

- `ensureSeat` renders `/run/systemd/seats/<id>` through the shared
  writer instead of keeping its own copy of the field list. Field sets
  and ordering for both the user and seat records follow elogind's
  `user_save()` and `seat_save()`.
- `sessionPropValues()` is now the single source of truth for the
  Session property dict; `registerSessionObject` builds its `prop.Prop`
  table from it rather than carrying a second copy, so the per-session
  objects and the new alias paths cannot drift apart.
- Sessions are reported active across the board in the aggregate
  records. Without VT-activity tracking there is no basis to call one
  session foreground and another not, and the per-session records
  already said `ACTIVE=1`.

### Known issues

- **GDM's Wayland greeter comes up blank.** mutter takes
  `/dev/dri/card0` through `TakeDevice`, initialises KMS, and scans out
  a framebuffer it allocated itself — but the shell's UI never appears
  in it. The Xorg greeter on the same gnome-shell, in the same session
  mode, renders and logs in normally, so this is not session lookup:
  `.../session/auto` resolves on both. Workaround is
  `WaylandEnable=false` in `/etc/gdm/custom.conf`. Root cause not yet
  identified.
- `PauseDevice` / `ResumeDevice` are still not emitted, so a VT switch
  away from and back to a Wayland session is not expected to hand DRM
  master over correctly. Untested.
- `dropAndClose` calls `drmDropMaster` on our descriptor, which shares
  an open file description with the client's. A compositor that calls
  `ReleaseDevice` without closing its own copy would have master pulled
  out from under it. Not observed in practice.

### Compat

- Wire protocol: unchanged from 2.3.2.
- Config surface: unchanged.
- Cmdline: unchanged.
- Package manifests: no rename or removal. `slinit-logind` and
  `pkg/service` are the only areas touched.
- Runtime deps: unchanged (still `godbus/dbus/v5` as the only
  non-`x/sys` runtime dep).
- **elogind is still required.** `pam_elogind.so` is what calls
  `CreateSession`; slinit-logind implements only the D-Bus server side.
  On Void the `elogind` package also owns that module, `loginctl` and
  `busctl`, and `gnome-shell` and `xfce4` depend on it. Removing it
  needs a native `pam_slinit.so` first.

## [2.3.2] — 2026-09-19

Point release on the 2.3.x line — three focused corrections to the
`slinit-logind` daemon shipped in 2.3.1, all surfaced by live
integration testing on ceres (XFCE via LightDM and GDM+GNOME 48
via elogind-reference). Three commits since v2.3.1; no wire
protocol change; no config surface removal.

### Highlights

- **`login1.Manager.Reboot` (and PowerOff/Halt) now actually
  reboot the machine** (`cmd/slinit-logind`, `6014144`).
  `runShutdown()` was invoking `slinit-shutdown reboot`
  positional-verb style, but slinit-shutdown parses its argv as
  short/long flags (`-r`/`--reboot`, `-h`, `-p`). The child got
  rejected with "Unrecognized option: reboot" and exited
  non-zero, yet `exec.Command.Start()` only reports fork/exec
  failures so `Manager.Reboot()` still returned success. XFCE's
  Restart button called login1.Reboot on our stub, the D-Bus
  reply said "yes", xfce4-session tore down the session
  expecting a reboot in flight — but the machine stayed up.
  Net effect was a silent logout with no reboot.

  Fix: map the systemd-style verb (`reboot`/`halt`/`poweroff`)
  to the correct slinit-shutdown flag (`-r`/`-h`/`-p`) in one
  small switch before exec. Unknown verb returns
  `org.freedesktop.login1.Error.OperationInProgress` so a future
  caller for something unsupported (e.g. `kexec`) gets a real
  error back instead of a silent no-op. Verified live: `sudo -u
  sunlight busctl call ... Reboot` from an active XFCE session
  triggers `execve("/usr/sbin/slinit-shutdown", ["-r"])` followed
  by SIGTERM from PID 1.

- **systemd1 stub steers `gnome-session-*` StartUnit into
  gnome-session's non-systemd fallback path**
  (`cmd/slinit-logind/systemd1.go`, `c8bdb6b`). The stub was
  returning success + emitting JobRemoved on every StartUnit,
  which convinced gnome-session-binary the target was starting
  but not that it had reached `ActiveState=active` — elogind
  + real systemd emit a rich signal stream (UnitNew,
  PropertiesChanged on the unit path, JobNew, ...) on that
  transition, which our stub can't fake without also faking the
  entire dependency tree those signals refer to. After ~10s of
  silence gnome-session-binary printed "Session termination
  requested" and unwound without ever spawning gnome-shell.

  Fix: return `org.freedesktop.systemd1.LoadFailed` from
  StartUnit when the unit name starts with `gnome-session-`.
  gsm-manager.c handles that error by falling into the
  `Falling back to non-systemd startup procedure due to error:
  %s` code path, which reads gnome-login.session's
  RequiredComponents and execs each .desktop's Exec directly —
  the same end state Chimera Linux forces at compile time with
  `-Dsystemduserunitdir=/tmp`. gnome-session-binary now
  progresses past StartUnit, loads
  `/usr/share/gnome-session/sessions/gnome.session`, resolves
  all 17 RequiredComponents (org.gnome.Shell + 16
  org.gnome.SettingsDaemon.*), and reaches "Done adding required
  components". Also adds a lightweight per-method dispatch
  tracer behind the daemon's existing `--debug` flag —
  `systemd1-stub: <method>(<args>)` per call.

- **`CreateSession` migrates its whole PAM ancestor chain plus
  any gdm-session-worker into the session cgroup**
  (`cmd/slinit-logind/session.go`, `b0c6d2b`). libelogind's
  `sd_pid_get_session()` reads `/proc/<pid>/cgroup` and takes
  the first path component — every process under a session must
  land inside `/sys/fs/cgroup/<sid>` or session lookup fails.
  The prior code wrote only the raw D-Bus caller PID and
  swallowed errors: when the caller was a transient PAM helper
  (pam_elogind's account-helper) that exited between the write
  and the scope's next observed state, the scope ended up
  empty — polkit stopped granting "active local session" and
  gnome-shell died with "Failed to setup: Failed to find any
  matching session".

  Fix does three things: (a) walks `/proc/<pid>/status:PPid`
  synchronously inside CreateSession to snapshot the caller's
  ancestor chain before any process in it can exit, then
  migrates every entry (not just the first — kernel accepts a
  dead-pid write silently, so a chain-wide migration is the
  only way to guarantee the scope isn't left empty); (b) scans
  `/proc` for any process whose comm starts with
  `gdm-session-wor` and migrates that too, without a uid filter
  (Void's PAM helper parent chain runs through `/usr/bin/gdm`
  itself, not through gdm-session-worker; explicitly migrating
  the worker gives the scope a long-lived root the fork tree
  can inherit from); (c) redirects `os.Stderr` to
  `/var/log/slinit-logind.log` when `--debug` is set, because
  slinit's runner attaches services' fd 2 to `/dev/null` and
  the stub's diagnostic prints were silently vanishing. Only
  the redirect path is `--debug`-gated; production (`--debug`
  off) behaviour is unchanged.

  Live-tested on ceres: CreateSession fires with the expected
  chain, both ancestors get written, /proc scan finds
  `gdm-session-wor` and migrates it, gnome-session-binary
  reaches the fallback path and resolves the full
  RequiredComponents list. gnome-shell still surfaces "Failed
  to find any matching session" on the very next stage — on
  Void the gdm-session-worker → user-session fork chain
  appears to detach from the migrated worker in a way this
  scan doesn't fully catch. That gap is where the next
  diagnostic pass lands; the `/var/log/slinit-logind.log`
  redirection from this same commit is the input for it.

### Added

- `slinit-logind --debug` now redirects the daemon's own stderr
  to `/var/log/slinit-logind.log`, so the systemd1 stub's
  dispatch trace and the session-machinery's diagnostics
  survive the slinit runner's default fd 2 → `/dev/null`.
  `--debug` off (production default) is unchanged: stderr keeps
  going to /dev/null the way it did in 2.3.1.
- `readPPid(pid)` helper: parses `PPid:` out of
  `/proc/<pid>/status`. Used by `CreateSession`'s synchronous
  ancestor walk.
- Per-method dispatch tracing in the systemd1 stub. Every call
  through `Set/Unset/UnsetAndSetEnvironment`, `GetUnit`,
  `LoadUnit`, `GetUnitByPID`, `Subscribe`/`Unsubscribe`,
  `Reload`/`Reexecute`, `ResetFailed(Unit)`, `ClearJobs`,
  `KillUnit`, and the shared `startJob` router prints one
  `systemd1-stub: <method>(<args>)` line to the daemon's
  stderr when `--debug` is set. Zero cost when off.

### Fixed

- `Manager.Reboot`/`PowerOff`/`Halt`/`WithFlags` variants now
  invoke `slinit-shutdown` with the correct flag argument
  (`-r`/`-p`/`-h`) instead of a positional systemd-style verb.
  The prior code produced a silent no-op — the child exited
  non-zero and the D-Bus reply reported success anyway. XFCE's
  Restart button hits this path, so the practical outcome was
  "click Restart, session logs out, machine stays up".
- `CreateSession` no longer leaves session cgroups empty when
  the D-Bus caller is a short-lived PAM helper. `sd_pid_get_
  session()` on downstream processes now returns the session
  id instead of nothing, which was the underlying cause of
  polkit's "not an active local session" refusals under
  slinit-logind and gnome-shell's "Failed to find any matching
  session" abort.

### Changed

- systemd1 stub's `StartUnit` now returns
  `org.freedesktop.systemd1.LoadFailed` when the unit name has
  the `gnome-session-` prefix. This is a behavioural change vs
  2.3.1 (the stub used to silently succeed on every StartUnit)
  and steers gnome-session-binary into its non-systemd fallback
  path, which actually spawns gnome-shell via the legacy
  autostart flow. Other StartUnit callers (non-GNOME) still see
  the inert success path from 2.3.1.

### Compat

- Wire protocol: unchanged from 2.3.1.
- Config surface: unchanged.
- Cmdline: unchanged.
- Package manifests: no rename or removal. `slinit-logind` is
  the only binary touched.
- Runtime deps: unchanged (still `godbus/dbus/v5` as the only
  non-`x/sys` runtime dep).

## [2.3.1] — 2026-09-17

Point release on the 2.3.x line. Two focused feature additions
(**slinit-logind**, the native `org.freedesktop.login1` daemon,
and a **systemctl-style status/show** family for `slinitctl`) plus
a small correctness cluster (one write-deadline leak, one PID-1
hostname-seeding fix that had been silently mis-tagging early
journal entries). No wire-protocol change; no removal of any
existing surface.

Development shape: 17 commits since v2.3.0 across three tracks
covered in Highlights below. Full unit + acceptance + functional
suite green on ceres (Void x86_64 KVM, kernel 7.2.3-lowlatency-
sunlight1); slinit-logind additionally validated on a fresh
XFCE + LightDM stack (session `c2` allocated on seat0/VT7, full
xfce4-panel + xfce-polkit + xfsettingsd tree healthy) as a live
elogind replacement.

### Highlights

- **slinit-logind — native `org.freedesktop.login1` daemon**
  (`cmd/slinit-logind/`, ~1.9k LOC across 7 commits). First
  runtime dep beyond `x/sys` (`godbus/dbus/v5`); pulled in
  because reimplementing the D-Bus wire format for one consumer
  was not the right complexity trade-off. Owns the login1 bus
  name and provides:

  - Manager: `GetSession`, `GetUser`, `GetSeat`,
    `GetSessionByPID`, `GetUserByPID` (with `/proc/PID/cgroup`
    fallback), `List{Sessions,Users,Seats,Inhibitors}`, session
    lifecycle (`CreateSession`, `ReleaseSession`,
    `ActivateSession`, `LockSession`, `UnlockSession`,
    `KillSession`, `TerminateSession`), user + seat lifecycle
    (`TerminateUser`, `TerminateSeat`, `KillUser`,
    `SetUserLinger`), device routing (`AttachDevice`,
    `FlushDevices`), the full 8-verb power family (`PowerOff`,
    `Reboot`, `Halt`, `Suspend`, `Hibernate`, `HybridSleep`,
    `SuspendThenHibernate`, `Sleep`) each with a `WithFlags`
    variant and matching `Can*` capability query,
    `ScheduleShutdown` + `CancelScheduledShutdown`, `Inhibit`,
    `Reload`. Sender-injected PID resolution (`dbus.Sender`
    magic-value + `GetConnectionUnixProcessID`) so callers
    passing `pid=0` (pam_elogind, older greeters) resolve to
    the caller.
  - Per-Session / per-User / per-Seat D-Bus objects with the
    full `loginctl` property surface (~25 per Session). Real
    `Session.TakeDevice` — resolves `M:m` via
    `/sys/dev/{char,block}/*/uevent` DEVNAME + hands the fd
    back over the D-Bus unix-fd wire.
  - Runtime layout follows the **elogind convention**, not
    systemd's: per-session cgroup scope at `/sys/fs/cgroup/<id>`
    (flat, NOT nested under `user.slice/…`) — libelogind's
    `sd_pid_get_session()` takes the FIRST path component of
    `/proc/PID/cgroup`, so systemd-style nesting would break it.
    Compat records land in `/run/systemd/{sessions,users,seats,
    machines}/` in shell-variable format so polkit's
    `PolkitUnixSession` and `pam_elogind` continue to work
    unmodified.
  - `/run/user/<UID>` created 0700 owned by the user;
    `/run/user` itself 0755 so the user can traverse into their
    own dir (a 0700 parent silently breaks XFCE menu discovery
    ~2-3 min into the session — caught the hard way).

  Elogind stays installed on target distributions purely for
  `libelogind.so.0` (dynamic dep of polkitd, gdm, pam_elogind,
  loginctl); only the **daemon** is replaced. Runtime cutover
  proven on Sunlight OS ceres — full XFCE stack, `loginctl`
  reports the expected session, `sd_pid_get_session()` returns
  `c2` for every user process, polkitd resolves subjects
  successfully without a live elogind.

- **`slinitctl status` / `show` / `status5` — systemctl parity**
  (~1.3k LOC across 7 commits). `slinitctl` now renders a
  status block that matches `systemctl status` line-for-line at
  the human level (Unit + Loaded/State/Since triple + Main PID +
  cgroup tree + last 10 journal lines), plus a `show` subcommand
  that mirrors `systemctl show`'s `Key=Value` dump — ~70 fields
  per service including live cgroup v2 accounting counters
  (`MemoryCurrent`, `MemoryPeak`, `CPUUsageNSec`, `TasksCurrent`,
  `IOReadBytes`/`WriteBytes`, `PSI-*`) read on demand from the
  service's scope. `status5` (the s6-style variant) gained
  Type + PID + `si_code`/`errno` symbol expansion, and a
  `-l/--long` flag that promotes it to the same `show`-backed
  Details block. `-l/--long` is now consistent across `status`,
  `status5` and `show`. New wire opcode `CmdServiceShow` (with
  the existing dinit-compat opcodes untouched).

- **`writePacket` write-deadline leak fix** (`pkg/control`,
  `5c73c95`) — the control-server writes a 5 s write deadline
  onto every response so a stuck reader can't wedge a handler
  goroutine indefinitely. Deadline is cleared with
  `SetWriteDeadline(time.Time{})` after each successful write
  and the connection is closed on timeout, matching the read
  side's semantics. Found via a deadline-audit sweep prompted
  by the `slinit-journalctl -f` hang fix in 2.3.0; no observed
  hang triggered the fix but the leak-on-timeout path was real.

### Added

- `cmd/slinit-logind/` — native login1 daemon. See Highlights.
  Ships as a standalone binary; no service file lands in the
  `slinit` package itself (packaging concern; Sunlight OS ships
  it via `sunlight-slinit-services` 1.4.0).
- `slinitctl status` gained: cgroup process tree (indented under
  the Main PID line) + last 10 journal lines (via
  `slinit-journalctl` — same query the operator would run by
  hand, filtered by the service's unit tag).
- `slinitctl show <svc>` — new subcommand. `systemctl show`
  analogue; dumps ~70 fields as `Key=Value` for machine
  consumption. Fields cover config surface (Type,
  ExecStart[Pre,Post,Reload], User, Group, RestartPolicy,
  RestartLimitBurst / IntervalSec, WorkingDirectory,
  environment sources, hardening knobs — DynamicUser,
  NoNewPrivileges, AmbientCap, RestrictNamespaces,
  CapabilityBoundingSet, ProtectHome, ProtectSystem,
  ProtectKernel*, PrivateDevices, PrivateTmp, SystemCallFilter,
  the full restrict-* set), runtime state (ActiveState,
  SubState, LoadState, TriggeredBy, Triggers, MainPID, ExecMain*,
  Result), and live cgroup v2 accounting counters read on demand
  from the service's scope.
- `slinitctl show -l/--long` — expands the standard field set
  with additional secondary fields (Slice, ControlGroup,
  ConditionResult, AssertResult, LimitCPU / LimitAS / LimitCORE
  / LimitDATA / LimitFSIZE / LimitLOCKS / LimitMEMLOCK /
  LimitMSGQUEUE / LimitNICE / LimitNOFILE / LimitNPROC /
  LimitRSS / LimitRTPRIO / LimitRTTIME / LimitSIGPENDING /
  LimitSTACK, TimeoutStartUSec / TimeoutStopUSec,
  StartLimitBurst / IntervalUSec, OOMPolicy, IOWeight,
  MemoryHigh / MemoryMax / MemorySwapMax, TasksMax). Same set
  gated by the flag across `status`, `status5` and `show`.
- `slinitctl status5` now shows Type + PID + last exit code
  with `si_code` and `errno` symbol expansion (`SI_KILL` /
  `SI_USER` / `EAGAIN`, not raw ints), and gained a
  `-l/--long` flag that appends a Details block sourced from
  `CmdServiceShow` (same content as `show`, indented inline
  under the status5 block).
- `CmdServiceShow` — new control-protocol opcode wrapping the
  show payload. Additive; existing opcodes unchanged.

### Fixed

- `pkg/control writePacket`: writes now apply a 5 s write
  deadline and close the connection on timeout, matching the
  read side. Prior code left the deadline unset, so a stuck
  reader on the control socket could park a server-side
  handler goroutine indefinitely — the read-side deadline audit
  that landed in 2.3.0's `slinit-journalctl -f` fix surfaced
  the same class of leak on the write side.
- `cmd/slinit` PID-1 hostname seeding: `os.Hostname()` at
  journal-ID init time was returning the kernel default
  `(none)` — `idCache.hostname` cached it for the rest of the
  boot, so every Load / Start / Stop event shipped to the
  journal tagged `(none)` even after a userspace early-setup
  service later called `hostname -F /etc/hostname`. Now
  seed `sethostname(2)` from `/etc/hostname` under `isPID1`
  before the journal cache primes. Gated on isPID1 so
  `--user` / `--container` invocations stay pure; missing or
  unreadable `/etc/hostname` is silently tolerated.
- `tests/functional/115-protect-hostname`: the Seccomp-install
  poll (added in `0b3f378`) held at 10x200ms which occasionally
  raced under full 218-case load — the sh child's
  `hostname()`/`sethostname()` slipped through to the host
  before the filter installed, mutating the host hostname for
  every subsequent case in the run. Bumped to 25x200ms (5 s)
  and added a best-effort restore-from-observed-value path so
  the harness self-heals when the race does fire (assertion
  still triggers, but the next case sees the original name
  instead of `functional-probe`).

### Changed

- `slinitctl status` output now includes cgroup tree + journal
  tail by default. `-l/--long` unchanged in scope but consistent
  in meaning across `status` / `status5` / `show`.
- `pkg/service.Show` renders the full expanded field set (~200
  fields with `-l/--long`, ~70 default). Prior default was ~40.

### Compat

- Wire protocol: `CmdServiceShow` added; existing opcodes
  unchanged. `slinitctl` 2.3.0 clients continue to work against
  a 2.3.1 daemon (they simply won't send the new opcode); a
  2.3.1 `slinitctl` falls back gracefully when talking to an
  older daemon that returns `NotSupported` for `CmdServiceShow`
  (renders the prior compact `status` block).
- Config surface: unchanged. No new directives, no removal.
- Cmdline: unchanged.
- Package manifests: `cmd/slinit-logind/` is a new binary. The
  slinit srcpkg does not yet list it in `go_package` (that bump
  waits for the next tag cut); packaging currently side-loads
  the binary via the sunlight-slinit-services 1.4.0 rootfs
  drop-in. The next tag cut should pick it up in `go_package`.
- Runtime deps: first non-`x/sys` runtime dep — `github.com/
  godbus/dbus/v5`. Vendored via `go.mod`; adds ~4 MB to the
  slinit-logind binary; no impact on the other cmd/ binaries.

## [2.3.0] — 2026-09-13

Milestone release — first minor bump on the 2.x line, marking the
end of the 2.2.x correctness / integration phase and the point at
which the current codebase has been continuously validated on real
desktop stacks (XFCE 4.20, GNOME 48, KDE Plasma 6, Cinnamon 6.6,
LXQt 2.4, MATE 1.26) with GDM3 and LightDM as PID-1 children,
soak-tested at 100+ back-to-back reboots on QEMU with zero
failed-start events, and shipped as an installable ISO
(sunlight-os) from a fresh live image.

No new commits vs 2.2.12 — this is a rename that consolidates the
work of the 2.2.x series into a version tag operators can pin to.
Everything that landed since 2.2.0 is now considered production-
ready on a laptop/desktop workload, not just a server one.

### Highlights of the 2.2.x → 2.3.0 arc (all shipped between
2026-09-06 and 2026-09-13)

- **finit-parity finalisation** (22 of 23 finit 5.0-rc1 items
  shipped) — `switch-root`, hardware-watchdog-driven reboot,
  `@console` sentinel, `slinit.cond=` mode selector, `hooks.d/*`,
  `/etc/rc.local`, `/etc/network/interfaces` bring-up,
  `slinit-getty` (agetty replacement, removes util-linux dep on
  embedded images), `slinit-watchdogd` (runtime WDT petting with
  `SIGPWR` handover). Two items deliberately deferred (D-Bus
  `org.finit` API, dlopen plugin ABI) with revisit triggers
  documented in README.

- **Boot-console cinematic UX** — auto-quiet on kernel cmdline
  `splash` / `slinit.quiet` (`pkg/bootmode` + `cmd/slinit`),
  banner suppression under the same trigger, catch-all mute
  post-boot, `OnShutdownAnnounce` un-mute so the shutdown WARN
  still reaches `/dev/console`. Plymouth spinner → GDM/LightDM
  handoff with zero text intermediate; ~400 ms userspace boot on
  KVM with the full graphical stack (dbus + elogind + polkitd +
  DM + docker + sshd + network).

- **`slinit-journalctl -f` no longer hangs after ~30 s**
  (`pkg/control/journal.go`) — the serve loop's 30 s read
  deadline leaked into the follow-mode `io.Copy(io.Discard,
  c.conn)` and orphaned the handler. Diagnosed via
  `/debug/pprof/goroutine` on a `-tags pprof` build showing the
  `handleJournalSubscribe` goroutine had already exited at the
  moment of the client-side stall.

- **`condition-file-value = PATH:VALUE`** native start predicate
  — reads a small sysfs file inline and compares to an
  operator-declared value, replacing the `pre-start-command =
  /bin/sh -c '...'` fork+exec pattern for gating on sysfs
  enums/bools (uart type, backlight state, thermal mode). Sub-µs
  vs 5-120 ms with high variance on cache-cold systems; ceres
  50-iter soak dropped the >400 ms userspace slow-tail from 34 %
  to ~2 %.

- **`log-forward-udp` standalone fix** — pre-existing regression
  from 2026-02-25 where the SyslogForwarder was only constructed
  inside the LogRotator branch (required a `log-file` to work).
  Services with just `log-forward-udp = host:514` silently
  dropped everything. New dispatch branch in `pkg/service/
  process.go` creates the forwarder + pipe + reader goroutine.

- **Test-harness robustness** — acceptance/69-escalating-shutdown
  no longer races the catch-all mute (uses `-B` to disable
  catch-all so the shutdown Notice always reaches stderr);
  functional/96-log-forward-udp respawns BusyBox `nc` between
  self-test and the assertion so the sticky-connect quirk does
  not swallow subsequent datagrams; `tests/performance/demo/cold-
  boot.sh` fixed a bimodal +1 s spike from a poll-vs-event race
  in `runit-svc` (`ready-check-interval` 1 s → 100 ms).

- **Sunlight OS integration proven** — slinit runs PID 1 on
  Sunlight's live ISO + installed disks with slpkgs-native
  packaging (`slinit`, `slinit-openrc-shims`, `sunlight-slinit-
  services`), booting into a full graphical session (any of the
  DEs above) with lightdm/gdm as slinit-managed child services.
  100-boot QEMU soak with zero failed-start events.

### Compat

- Wire protocol: unchanged from 2.2.x (CPVersion=7,
  MinCompatVersion=1). `slinitctl` 2.2.x clients continue to
  work against a 2.3.0 daemon; a 2.3.0 `slinitctl` continues to
  work against a 2.2.x daemon.
- Config surface: `condition-file-value` is a new opt-in
  directive; a 2.2.x parser will simply not recognise it (silent
  skip). Existing service files are unchanged.
- Cmdline: `splash` and `slinit.quiet` are new opt-in triggers;
  absent, behaviour is unchanged.
- Package manifests: no rename or removal on the `cmd/` list; no
  binary was retired since 2.2.10.

## [2.2.12] — 2026-09-13

Cinematic-boot polish + one small feature. Three commits, no
behaviour change on stock installs (all three trigger only on
opt-in cmdline args or opt-in service directives), no wire
protocol change, no config surface removal.

### Added

- `condition-file-value = PATH:VALUE` — new native start
  predicate that reads a small file (4 KB cap so a bad path
  cannot stall boot on a growing log), trims trailing whitespace
  including CR/LF, and string-compares the content to the
  operator-declared value. Combined with the existing
  leading-`!` negation (`Predicate.Negate`), covers both
  "content equals X" and "content does NOT equal X" without
  the `pre-start-command = /bin/sh -c '...'` fork+exec that was
  the only prior workaround. Sub-microsecond vs 5-120 ms with
  high variance on cache-cold systems. Distinct from
  `condition-path-exists` (sysfs entries exist unconditionally
  for phantom slots), `condition-file-not-empty` (the string
  "0" is a non-empty file), and `condition-kernel-command-line`
  (different source). Typical use: gate a service on a sysfs
  enum/bool like `/sys/class/tty/ttyS0/type` (0 = phantom ISA
  slot, nonzero = real UART), `/sys/class/backlight/*/actual_
  brightness`, or `/sys/class/thermal/thermal_zone*/mode`.

  Measured on ceres (identical 50-iter soak, kernel 7.2.3):
  ```
  Before (shell pre-start): userspace p90 = 403 ms, slow-tail 34 %
  After  (native predicate): userspace p90 = 404 ms, slow-tail  2 %
  ```
  Median unchanged; the win is on the tail where the shell
  fork used to spike.

### Changed

- Cmdline `splash` and `slinit.quiet` now auto-flip slinit
  into quiet mode (`Quiet` in `pkg/bootmode`; suppressed
  `bootConsole`, `logger.SetLevel(LevelError)`,
  `PrintBootBanner` no-op). Rationale: any operator setting
  `splash` on the kernel cmdline has already told the system
  "I want a graphical boot"; the `[OK]/[FAIL]` cascade
  slinit was still writing to `/dev/console` fought Plymouth
  for the framebuffer and lost, and the `slinit booting...`
  banner did the same flash. Two clean triggers, either
  sufficient. Backward-compatible: absence of both leaves
  every existing setup at the verbose console it had.
  `slinit.debug` still wins when both are set — an operator
  debugging boot gets the verbose stream regardless of the
  splash marker.

  Removes the need for the wrapper-script pattern
  (`init=/usr/local/sbin/slinit-quiet` → `exec /usr/bin/slinit
  -q "$@"`) that operators had to install manually to get a
  clean splash. Now `init=/usr/bin/slinit quiet splash` on the
  GRUB cmdline is the whole story.

## [2.2.11] — 2026-09-12

Single-fix patch release: `slinit-journalctl -f` hanging after
~30s of stream time. Not a regression from v2.2.10 — the bug has
been latent since v2.1.10 landed the follow-mode dispatcher; it
just surfaced now because the debug session sat on `-f` long
enough to trip the deadline. No behaviour change beyond making
follow actually follow.

### Fixed

- `pkg/control`: `slinit-journalctl -f` orphaning its
  server-side handler after exactly 30s. The dispatch loop in
  `(*Connection).serve` stamps a 30-second read deadline before
  every `ReadPacket` so it can re-check `ctx.Done` on a wedged
  connection — that deadline is correct for the
  request/response commands the dispatch loop was written for,
  but it leaked into `handleJournalSubscribe`. Follow sessions
  are one-way (the client sends nothing after the initial
  `CmdJournalSubscribe` payload), and the handler starts an
  `io.Copy(io.Discard, c.conn)` goroutine to detect client
  disconnect via read EOF. With the deadline armed, that Read
  tripped after 30s with a timeout error, closed the internal
  `done` channel, the for-select in the handler hit `<-done`
  and returned nil, and the connection went orphan server-side:
  handler gone, socket still open, no more `RplyJournalEntry`
  packets ever sent. The client sat forever on `ReadPacket`
  waiting for events that would never come and the CLI
  appeared to hang. Fix (~20 lines in
  `pkg/control/journal.go`): clear the read deadline at the
  top of `handleJournalSubscribe`
  (`SetReadDeadline(time.Time{})`) so `io.Copy` blocks
  indefinitely until the client actually closes its end. The
  serve loop re-arms the deadline on its next iteration, which
  subscribe never reaches — the handler is terminal for the
  connection. Diagnosed via `/debug/pprof/goroutine` on a
  `-tags pprof` slinit build, which showed
  `handleJournalSubscribe` had already exited at the moment the
  client stall was visible.

  Verified live on ceres (kernel-cmdline spamming
  `/dev/kmsg` every 200ms):

  ```
  Before:  t=30s lines=4301 last=kmsg-145
           t=45s lines=4301 last=kmsg-145   ← stalled
  After:   t=30s lines=4307 last=kmsg-150
           t=45s lines=4387 last=kmsg-...   ← still growing
  ```

## [2.2.10] — 2026-09-11

Finit-parity finalisation + boot-console UX polish + one
pre-existing regression closed. The Finit 5.0-rc1 feature
comparison now stands at **22 of 23 items shipped**; the two
that remain (finit's `org.finit` D-Bus control API + dlopen
plugin ABI) are deliberate non-goals with a documented
"revisit-if-adoption-demands" note in README, not gaps waiting
for effort.

Interactive-boot UX rework: the catch-all logger's console tee
was quietly making the login prompt fight for the serial line
on any host with chatty stdout services (demo VM's 34-service
tree exposed it hard); a post-boot mute plus a shutdown-time
un-mute keep boot progress + STOPPD cascade visible while
removing the runtime spam that races bash's typing echo.

A `log-forward-udp` bug that had been latent since the LogRotator
guard landed 2026-02-25 finally surfaced through functional test
96 — a service declaring `log-forward-udp` without any of the
LogRotator-triggering directives (log-type, log-file, …) never
built a SyslogForwarder, so UDP forwarding was silently dead.
Fixed alongside a related "PRI = -2" wire error when no
`log-forward-facility` was set.

### Added

- **`cmd/slinit-getty` — minimal built-in login-prompt binary.**
  Closes the last partial GAP from the Finit inventory (#15).
  Byte-for-byte argument compat with finit's `getty` tool
  (`slinit-getty [-p] TTY [BAUD [TERM]]`) so existing tty
  service entries transfer cleanly. Flow matches finit's
  src/getty.c: setsid → open TTY → TIOCSCTTY (force=1) →
  termios canonical + ECHO + ONLCR + ICRNL + 8N1 → render
  `/etc/issue` with the classic `\d \l \m \n \o \r \s \t \u
  \v` escapes (unknown escapes passed through so ANSI
  survives) → prompt → read username → execve `/bin/login
  [-p] -- USER`. Fallback chain if `/bin/login` is missing:
  `/sbin/login → /usr/bin/login → /sbin/sulogin → /bin/sulogin
  → /bin/sh` — an operator without a proper login binary
  still gets an interactive shell instead of a boot-time
  hang. Reduces util-linux dependency on embedded / BusyBox
  images. 404 LOC + 145 LOC tests + 147 LOC man page.

- **`cmd/slinit-watchdogd` — runtime hardware watchdog petting
  daemon.** Closes the last partial GAP from the Finit
  inventory (#16 / #22). Opens `/dev/watchdog`, sets the
  reset countdown via `WDIOC_SETTIMEOUT`, and calls
  `WDIOC_KEEPALIVE` at half the timeout interval. Complements
  `pkg/shutdown`'s existing `slinit.reboot-watchdog` (which
  arms the WDT at shutdown for a hardware reset): together
  they cover the full runtime-plus-shutdown WDT lifecycle a
  real embedded deployment needs.

  Signals:
  - `SIGTERM` / `SIGINT`: write `V` magic-close byte + close
    → graceful disarm (WDT does NOT fire).
  - `SIGPWR`: close without magic byte → WDT stays armed for
    a successor daemon to inherit (finit-parity handover).
  - `SIGHUP`: re-arm at current timeout without restart.

  Defaults: 60 s timeout, timeout/2 interval, clamped to
  `[5s, timeout-1s]` so the WDT sees ≥ 2 pets per window
  minimum. Verbose (`-v`) logs every pet at Info; quiet by
  default. 224 LOC + 87 LOC tests (ioctl constants locked
  against `linux/watchdog.h` encoding) + 156 LOC man page.

### Fixed

- **`pkg/service`: `log-forward-udp` works standalone (no
  `log-file` requirement).** Pre-existing regression from
  2026-02-25 (commit `a8bf4456`) — the SyslogForwarder was
  constructed only inside the LogRotator branch, which
  itself required `logType == LogToFile && logFile != ""`.
  A service declaring only `log-forward-udp` (no log-type,
  no log-file) fell through every dispatch case with
  `outputPipe = nil`; the child inherited slinit's stdout
  and no UDP datagram was ever emitted. Functional test 96
  silently SKIP'd for months because BusyBox nc dropped UDP;
  a newer Alpine image accepted UDP and exposed the bug.

  New dispatch branch in `pkg/service/process.go`
  (`else if s.logForwardUDP != ""`) creates a fresh pipe +
  SyslogForwarder + line-reader goroutine that ships every
  stdout+stderr line via `fw.Send`. Zero disk cost. Post-fork
  closes parent's copy of the pipe write end; goroutine sees
  EOF once the child exits. Lifecycle managed via new
  `syslogForwarderOnly *SyslogForwarder` field with cleanup
  in `stopLoggerCommands` + error-path teardown.

- **`pkg/config`: `SyslogFacilityCode("")` defaults to
  LOG_USER instead of returning `-1`.** With no explicit
  `log-forward-facility` directive, `desc.LogForwardFacility`
  is empty; the code returned `-1` for "not found in map",
  callers computed `pri = -1*8 + severity = -2`, wire output
  was `<-2>UDPFWD_MARK` — RFC 3164 rejects PRI outside [0,
  191], no conformant syslog receiver accepts a negative
  value. Empty facility now returns `1` (LOG_USER, standard
  general-userspace default); observed PRI is `<14>` for
  default facility + info severity (1*8 + 6).

- **`pkg/eventloop`: `OnShutdownAnnounce` hook — un-mute
  catch-all before shutdown WARN.** Follow-up to the
  post-boot catch-all mute below (which correctly silences
  runtime service echoes but incorrectly also hid the
  operator-visible `Shutting down slinit (kind)...` WARN
  line + subsequent `[STOPPD]` cascade because the WARN
  fires inside `initiateShutdown` BEFORE any `OnPreShutdown`
  callback runs). New callback at the top of
  `initiateShutdown` gives cmd/slinit main a seam to call
  `SetConsoleMuted(false)` before anything logs. Symmetric
  console-mute lifecycle: boot phase = mute OFF ("[ OK ]
  name" visible); OnBootReady = mute ON (runtime silent);
  OnShutdownAnnounce = mute OFF ("Shutting down..." +
  "[STOPPD] cascade" visible); reboot syscall = dead.

- **`tests/functional/cases/96-log-forward-udp.sh`: respawn nc
  between self-test and real assertions.** BusyBox nc `-u -l`
  (UDP listen) implicitly connects to the source of the first
  datagram it receives; the self-test probe's ephemeral
  source port isn't slinit's forwarder source port, so
  subsequent datagrams get silently dropped. Test harness
  now kills + respawns nc after a passing self-test, giving
  slinit's forwarder a fresh listener to bind against. No
  slinit-side change — the standalone log-forward-udp path
  was correct; the harness was hostile to it.

- **`demo/services/runit-svc`: `ready-check-interval` 1s →
  100ms — cold-boot bimodal spike gone.** The demo cold-boot
  benchmark showed a 3-of-10 iterations spike at ~+1000 ms
  (median 2780 ms, p95 3790 ms). Root cause: runit-svc
  sleeps 2 s in its command before creating
  `/run/runit-svc.ready`; slinit's poll fires every 1 s.
  Classic poll-vs-event boundary — if the poll happened
  before `touch`, the file was caught on the NEXT poll a
  full 1 s later. Reduced interval to 100 ms — median
  unchanged (2 s app-warmup is intentional), p95 tightened
  to 2810 ms (30 ms above median, distribution collapsed
  to a 60 ms window across all iterations). Not a slinit
  runtime bug; a demo-service configuration choice.

### Changed

- **`pkg/logging`: catch-all console tee muted post-boot.**
  Prior behaviour teed every captured stdout+stderr line to
  both `/run/slinit/catch-all.log` AND the original console.
  On demo boots with 40+ services running echo-loops, that
  became a continuous stream of console writes racing bash's
  line-echo for the ttyS0 serial line — interactive typing
  felt laggy because the kernel serial buffer was
  perpetually flushing service output.

  New `CatchAllLogger.SetConsoleMuted(bool)` toggle backed
  by `sync/atomic`. cmd/slinit main flips it on inside the
  OnBootReady wrapper: boot phase keeps its console mirror
  (operator sees `[ OK ] name` stream), runtime goes silent
  on console but file still receives everything for
  post-hoc grep via `slinitctl catlog` / `slinit-journalctl`.
  See the OnShutdownAnnounce fix above for the symmetric
  un-mute at shutdown.

- **`tests/performance/demo`: cold-boot harness dumps
  per-service timing on spike iterations.** `perf_write_
  collector` now embeds a `BOOT-TIME-BEGIN..END` block with
  `slinitctl boot-time` output; `cold-boot.sh` auto-prints
  it for iterations exceeding `COLD_BOOT_SPIKE_MS` (default
  3000 ms) or when `VERBOSE=1`. Landed the runit-svc fix
  above; instrumentation stays for future perf
  investigations.

- **`README.md`: finit bullet expanded to full 22-item
  inventory + deferred-by-design note.** Prior version
  listed 4 items (switch-root, reboot-watchdog, @console,
  boot-cond) missing 8 subsequent additions. Now enumerates
  every shipped finit-parity feature plus a paragraph naming
  the two deliberate deferrals: `org.finit` D-Bus API
  (positioning stays Unix-socket-first; a D-Bus-driven admin
  tool can shell to `slinitctl` via a small wrapper) and
  dlopen plugin ABI (Go's static-linking model makes a
  stable C-ABI surface expensive; existing hooks.d + env-
  generator cover most operator customisation without the
  maintenance burden). Neither closes the door — both are
  "revisit if adoption demands" (concrete external ask
  reopens the conversation).

## [2.2.9] — 2026-09-10

Finit-parity release. A fresh look at [finit](https://github.com/troglobit/finit)
5.0-rc1 as a seventh upstream surfaced nine actionable items;
eight ship here (one — the `conflicts:` directive — deliberately
skipped: no user demand, no equivalent in dinit / runit / OpenRC,
and a real implementation costs 3-5× the audit's estimate once
state-machine integration is priced in). The batch pulls in
several long-missing ergonomics: initramfs → real-root
switch-root, boot-mode selection via kernel cmdline, legacy
`/etc/rc.local` + Debian-style `/etc/network/interfaces`
integration, and a small pkg/hooks framework that gives operators
a scriptable extension point at every lifecycle boundary. Also
folds in one fuzz-found `makeslice` panic (Xeon 40-thread run)
and closes a dinit-migrant UX seam.

### Added

- **`slinitctl switch-root NEWROOT [INIT]`** — new pkg/switchroot
  package + control opcode `CmdSwitchRoot = 64`. Enables slinit
  as an initramfs init: the initramfs does the platform-specific
  pre-mount work (decrypt LUKS, assemble LVM, wait for NBD /
  iSCSI), then hands off to slinit-in-newroot via a control-
  socket call. Precheck validates the request cleanly before
  the point of no return (PID 1, newroot exists + is a real
  mount point, init file exists / executable / regular).
  Actual switch stops services, kills processes, moves /dev, /
  proc, /sys, /run into the new root via `MS_MOVE`, deletes the
  initramfs contents when `/` is ramfs / tmpfs, chroots, and
  `execve`s the new init with PID 1 preserved. finit-parity for
  `initctl switch_root`.

- **`condition-boot-cond = <name>`** service directive +
  `slinit.cond=foo,bar` kernel-cmdline selector. Enables
  factory / upgrade / provisioning boot modes without editing
  service files. `slinit.cond=factory` sets one tag,
  `slinit.cond=a,b,c` sets three; multiple `slinit.cond=` tokens
  are merged. `finit.cond=` also honoured as a parity shim for
  operators with an unchanged finit boot cmdline. Reuses the
  existing predicate framework — 8 tests, all safe for CI.

- **`slinit.reboot-watchdog` kernel-cmdline** — arms `/dev/
  watchdog` with a short timeout (10 s default, clamped [1, 300]
  s) before `reboot(2)` on ShutdownReboot. For embedded boards
  whose SoC reboot syscall is unreliable (bootrom quirks,
  partial GPIO state) but whose WDT peripheral always produces a
  clean reset. Uses raw `syscall.Open` + `WDIOC_SETTIMEOUT`
  ioctl; fd stays open (no "V" magic close) so drivers without
  `CONFIG_WATCHDOG_NOWAYOUT` don't disarm on close. Falls
  through to `reboot(2)` if open or ioctl fails.

- **`slinit.reboot-delay=<N>` kernel-cmdline** — inserts an
  N-second pause between the shutdown-hook and the `reboot(2)`
  syscall. Clamped to [0, 60]. For boards whose reset path
  needs quiescent-bus time or external hardware needs to see
  the "shutdown initiated" signal before taking over.

- **`slinitctl suspend [STATE]`** — new opcode `CmdSuspend = 65`
  + CLI subcommand. Writes STATE (default "mem") to
  `/sys/power/state`; validates against the kernel's own
  {freeze, standby, mem, disk} whitelist AND against the
  runtime supported-list before the write, so unsupported
  targets produce a clear error instead of an opaque `EINVAL`.
  Blocks the client until wake (freeze / standby / mem).
  finit-parity for `initctl suspend`.

- **`slinitctl edit NAME`** — client-only helper (no new
  opcode). Resolves the on-disk service description via
  `CmdQueryServiceDscDir` + `CmdLoadService`, opens it in
  `$VISUAL` / `$EDITOR` / `vi` (systemctl edit precedence),
  triggers a reload on successful editor exit. Non-zero editor
  exit aborts without touching the daemon — safer than the
  shell idiom `vi FILE && slinitctl reload NAME` which fires
  reload on any zero exit including `:q!` saves. finit-parity
  for `initctl edit NAME`.

- **`tty-path = @console` sentinel** — resolves at service-
  start time to the last entry in
  `/sys/class/tty/console/active` (the tty `/dev/console`
  redirects to). One service definition boots the right getty
  across VGA and serial installs of the same image. Fails
  loudly when sysfs is unmounted or the file is empty — no
  silent fallback to the wrong device.

- **`pkg/hooks` — operator-hook scripts at
  `/etc/slinit/hooks.d/<point>/*`**. Executable files in the
  per-point subdirectory run in name-sorted order, one at a
  time, 30 s per-script timeout. Non-executable files are
  skipped silently. Failures are logged but non-fatal (hooks
  are best-effort augmentation, not gates). Points fired:
  **system-up** when the boot service reaches STARTED,
  **system-down** at the top of shutdown before teardown,
  **switch-root** at the top of the initramfs transition.
  Script output routed through slinit's Info-level logger so
  it doesn't race the console with the interactive tty.
  `SLINIT_HOOK_POINT` exposed in the child env so a shared
  script can branch on invocation path.

- **`/etc/rc.local` + `/etc/rc.local.d/*` (finit-parity
  runparts)**. Zero-config end-of-boot escape hatch for legacy
  SysV / Debian / Alpine / Slackware operators. If executable,
  run once at end-of-boot right after the `system-up` hook
  point. `/etc/rc.local.d/*` drop-ins fire first (matching
  Debian rc-local.service convention), then the monolithic
  script. 5-minute per-script timeout, `SLINIT_HOOK_POINT=
  rc-local` in the env.

- **Debian / BusyBox `/etc/network/interfaces` integration** —
  new `pkg/network` with two functions: `BringUpLoopback()`
  (idempotent `SIOCSIFFLAGS` ioctl on `lo`, brought up at
  very early boot so daemons binding to `127.0.0.1` don't
  wait for an operator-declared network service) and
  `RunIfup(up, logger)` (fork+exec `ifup -a` at boot end,
  `ifdown -a --force` / `-a -f` at shutdown, honouring
  `ifquery` presence to distinguish Debian ifupdown from
  BusyBox). Silent no-op when either prerequisite is missing
  — hosts using networkd / dhcpcd / NetworkManager / manual
  services aren't touched. 90 s per-invocation timeout.
  finit-parity for `void networking(int updown)` in finit's
  `src/helpers.c`.

- **`no-boot-marker = yes` directive** — suppresses the
  `[ OK ] name` boot-console line for milestone-style services
  whose completion is implied by the tree underneath (a
  `depends-on: tty` milestone reached STARTED after bash
  spawned a login prompt would otherwise print its marker
  after the prompt, cluttering the console). Main log still
  records the transition.

- **Server-side shutdown announcement on `/dev/console`**. On
  every shutdown path (control socket, slinit-shutdown binary,
  SIGINT/SIGTERM relay, `reboot(2)`-syscall trigger), slinit
  now emits `[HH:MM:SS] WARN: Shutting down slinit (kind)...`
  before the `[STOPPD]` cascade begins. Level is Warn so it
  clears the boot-console filter that `cmd/slinit` sets to
  LevelWarn in systemMode — Notice would be silently dropped
  there, defeating the point of an operator-visible
  announcement.

- **`pkg/shutdown` shutdown-hook fallback for dinit
  migrants.** Slinit's shutdown-hook lookup now also checks
  `/etc/dinit/shutdown-hook` and `/lib/dinit/shutdown-hook`
  after its own paths, mirroring the `/etc/dinit/environment`
  fallback already wired into `cmd/slinit/main.go`. A
  dinit → slinit migration keeps a legacy hook working
  silently. Slinit-native paths still win when both exist.

- **README lists finit as a seventh upstream** alongside
  dinit, runit, s6-linux-init, OpenRC, upstart, systemd.
  Per-upstream section names the concrete features slinit
  carried over.

- **Demo integrations**: three new artefacts under `demo/` so a
  fresh QEMU boot exercises the new surfaces without editing
  anything:
  - `services/factory-mode-demo` — boot-cond gate, STOPPED
    unless the operator boots with `slinit.cond=factory`.
  - `services/tty-autoconsole` — @console sentinel demo,
    manual so it doesn't fight the interactive tty.
  - `hooks.d/{system-up,system-down}/50-*` — two
    echo-marker scripts.
  - `/etc/rc.local` marker script installed by `build.sh`.

### Fixed

- **`pkg/journalbin`: DATA/ENTRY object size bounds checked
  before `makeslice`.** Fuzz found a crash in
  `readDataPayloadAt` after 82 s / 1.8 M execs on a 40-thread
  Xeon: a hostile item pointer directing at a DATA header with
  `Size` approaching `uint64.Max` made `payloadLen = oh.Size -
  dataFixed` remain huge, and `make([]byte, payloadLen)`
  tripped Go's `makeslice: len out of range` panic — process
  termination, kernel panic if PID 1. Iter already had an
  overflow-safe check for its top-level walk (v2.2.6); this
  extends the same pattern to `readDataPayloadAt` (called via
  ENTRY item pointers that Iter doesn't validate individually)
  and `ReadEntryAt` (public path, raw caller-supplied offset).
  Reader now caches file size at Open + a shared
  `checkBounds(off, size)` helper enforces overflow-safe
  bounds. Regression tests reproduce the crash shape (DATA
  header with `Size = 1<<62`) + the past-EOF path.

- **`slinit-journald` service teardown honours
  `slinit.reboot-watchdog`** — the WDT-arm path is guarded by
  `rebootType == ShutdownReboot` so poweroff / halt /
  softreboot / kexec fall through untouched.

### Changed

- **Boot-console UX: login prompt now lands on its own line.**
  Prior demo boot output showed hook / rc.local / ifup
  wrapper output interleaving character-by-character with
  bash's prompt on `/dev/console`. Three layers of change
  land the fix:
  1. Hook / rc.local / ifup stdout+stderr are captured
     through slinit's Info-level logger instead of raw
     `os.Stdout`. Info is below the boot-console filter
     threshold (Warn), so script markers land in the journal
     — `slinitctl catlog` and `slinit-journalctl` surface
     them post-hoc — but no longer race the console.
  2. Child process groups (`Setpgid = true` + `cmd.Cancel =
     kill(-pid, SIGKILL)` + 2 s WaitDelay) — orphaned
     grandchildren holding the stdout pipe past deadline
     can't wedge cleanup. Cost: three extra lines per exec
     site; benefit: `dhclient` / `network-restart` scripts
     that background subshells no longer hang the boot.
  3. `pkg/hooks` and `pkg/network` tolerate `ECHILD` on
     `cmd.Wait()`: slinit-as-PID-1 generic-reaps every
     zombie, and pipe-drain-then-Wait widens the race window
     where the reaper wins. Under the best-effort hook
     contract, ECHILD is treated as success. Exit status is
     lost, but hook failures never gated boot anyway.

- **`shutdown.Execute` gains an operator-visible
  `Shutting down slinit (kind)...` line** at Warn level
  ahead of the `[STOPPD]` cascade — served by
  `initiateShutdown` in `pkg/eventloop`.

- **`slinit-journalctl` + Reader tolerate `ECHILD`** — no
  spurious "no child processes" warnings on hook / rc.local
  / ifup child completion in PID-1 mode.

## [2.2.8] — 2026-09-08

Documentation + upstream-parity pass. Closes the two loose ends
surfaced during the v2.2.7 sign-off: nine slinit binaries under
`cmd/` had shipped without man pages, and three of the five new
dinit upstream state-machine commits (`24fb3d8..bf63b44`) needed
porting. No user-facing regressions or new capabilities; the
state-machine ports harden consistency corners that were latent
in v2.2.7 rather than observably broken. Ship-worthy on the
strength of the doc completeness alone.

### Added

- **Nine new man pages closing the binary → doc gap.** Every
  binary under `cmd/` now has a source `.md` in `doc/man/`:

  - `slinit-supports.8` — self-introspection CLI, source of
    truth for `doc/features.md`.
  - `slinit-journalctl.8` — 65-flag systemd-parity journal CLI
    (441 lines, biggest single page; 16 flag groups from Event
    selection through FSS + Catalog + Machine target).
  - `slinit-journald.8` — persistent journal daemon documenting
    both Phase B binary and Phase C JSONL formats.
  - `slinit-journal-migrate.8` — one-shot JSONL → binary
    migrator.
  - `slinit-machinectl.8` — nspawn container registry query /
    CRUD (`/run/slinit/machines/` file format documented).
  - `slinit-nspawn.8` — nspawn container runtime, contrasted
    explicitly with `systemd-nspawn(1)`.
  - `slinit-openrc-convert.8` — `init.d` → `slinit-service(5)`
    converter.
  - `slinit-runit-convert.8` — runit svdir →
    `slinit-service(5)` converter.
  - `slinit-systemd-convert.8` — systemd `.service` →
    `slinit-service(5)` converter (other unit types documented
    as out of scope).

  `doc/man/Makefile` `PAGES_8` list extended with the nine new
  targets; all pages render cleanly via `make -C doc/man` (`go
  tool github.com/cpuguy83/go-md2man/v2`) and install under
  `$(MANDIR)/man8/`. +1377 lines. `slinit-hostnamectl` /
  `slinit-timedatectl` remain covered by the existing
  `hostnamectl.1` / `timedatectl.1` pages via install-time
  symlinks.

### Fixed

- **`pkg/service`: `queueForConsole` guards against
  double-enqueue (dinit `a000e76`).** Prior code unconditionally
  set `waitingForConsole = true` and appended `self` to the
  console queue. If `allDepsStarted` re-entered while the record
  was still waiting for the console (a dep transition firing the
  readiness check twice before `AcquiredConsole` ran), the same
  `ServiceRecord` landed on the console queue twice — the second
  `PullConsoleQueue` would then dispatch a service that had
  already released the console. Fix skips the append when the
  flag is already set. Latent in v2.2.7; ported defensively.

- **`pkg/service`: `startCheckDependencies` requires
  `waitingForDeps` before flagging a dependent as `WaitingOn`
  (dinit `5fe1081`).** The dependents loop marked
  `dept.WaitingOn = true` whenever the dependent was
  `StateStarting`; without the extra `waitingForDeps` check, a
  dependent that had already resolved its deps but was in the
  console-acquisition branch picked up a stale WaitingOn flag
  pointing at a dependency that just finished starting. No
  observable misbehaviour in v2.2.7, but state now stays
  authoritative for outside observers.

- **`pkg/service`: `ExecuteTransition` short-circuits when
  `waitingForDeps` is already clear + `allDepsStarted` clears
  the flag before the console-queue branch (dinit `d24e6f9`).**
  Two linked changes that close the loop on the fix above: once
  a record has reached `allDepsStarted`, `waitingForDeps`
  becomes authoritative and re-entries don't have to walk every
  dep to reach the same conclusion. Clearing the flag before the
  `queueForConsole` branch (instead of after) means the
  ordering-only-dependent check from `5fe1081` sees the correct
  post-resolution state instead of a stale `true` for services
  that took the console-queue path.

  The remaining two upstream commits (`bf63b44` `interrupt_start`
  rename + `76a50f6` C++ header comment fix) are N/A: slinit
  already uses the target names (`InterruptStart` /
  `CanInterruptStart`), and the sole caller of `CanInterruptStart`
  at `record.go:3061` already guards with `!waitingForDeps &&
  !waitingForConsole`.

  All 29 `pkg/*` test packages pass under `-race -count=1` before
  and after both ports.

### Changed

- **Docs currency pass across 50+ `.md` files.** Test-count
  headers refreshed everywhere they appeared (unit
  `1956 → 2033`, `_test.go` files `273 → 291`, Go dirs
  `69 → 65`, acceptance `218 → 219`, fuzz targets `21 → 27`) in
  `README.md`, `CLAUDE.md`, `CONTRIBUTING.md`. `SECURITY.md`
  "Supported Versions" table refreshed (`>=2.2.0` supported;
  `2.0.x`/`2.1.x` best-effort; `<2.0.0` unsupported).
  `doc/features.md` header pins the exact regeneration command
  (`slinit-supports --list-directives --group-by=source`).
  Fuzz corpus size line updated ("54 files as of v2.2.7").
  `tests/performance/README.md` + `tests/performance/ssh/
  README.md` dropped the "not yet populated" stubs and now
  reflect the shipped v2.2.7 harness (4 demo harnesses + 93 SSH
  cases; first ceres measurement in v2.2.7).
  `demo/README.md` service table gained the
  `persist-journal-mount` row.

- **`.github/pull_request_template.md`**: expanded testing
  checklist (unit + functional + acceptance rows), dinit-parity
  item, DCO reminder, `CHANGELOG.md`-update reminder.
  **`.github/ISSUE_TEMPLATE/feature_request.md`**: added an
  "Upstream Parity" section so requesters name any
  dinit / systemd / runit / s6 / OpenRC equivalent up front.
  **`.github/ISSUE_TEMPLATE/bug_report.md`**: version example
  bumped `v2.0.0 → v2.2.7`.

## [2.2.7] — 2026-09-06

Critical PID-1 fix + optional pprof diagnostic endpoint + massive
perf-test expansion. The fix stops slinit from kernel-panicking
the host when multiple control-socket clients concurrently load
distinct services — a class of bug that only surfaces under
stress but is fatal when it does. The pprof endpoint (build-tag
gated so stock builds pay zero cost) plugs slinit into the
standard Go profiling toolchain for future leak / hotspot
investigations. The perf work extends `tests/performance/ssh/`
from 14 to 93 SSH-driven cases and produces the first
comprehensive coverage of slinit's control-surface hot path.

### Fixed

- **`pkg/config`: DirLoader now serialises concurrent
  LoadService calls.** Root cause of a kernel panic surfaced
  by stress testing on ceres (2026-09-05):
  `DirLoader.loading map[string]bool` + `DirLoader.curDepth int`
  were mutated by `loadServiceImpl` (`loader.go:671/677/678`
  pre-fix) without any mutex. Two goroutines each servicing a
  control-socket LoadService request race on the map. Go's
  runtime detects concurrent map read+write and terminates the
  process with `fatal error: concurrent map read and map write`
  — unrecoverable. When slinit is PID 1, kernel panics.

  Reproduces in 9 ms with 32 goroutines calling LoadService on
  distinct services (regression test
  `TestDirLoader_ConcurrentLoadService`); reproduces on the
  live VM within one iteration of
  `tests/performance/ssh/cases/580-parallel-lifecycle-4.sh`.

  Fix: `sync.Mutex` on `DirLoader`, taken by the public
  `LoadService` and `ReloadService` entry points; internal
  recursion through `loadDependencies` migrated from
  `dl.LoadService` to a new `loadServiceLocked` bypass so a
  single goroutine holds the lock through the entire dep-tree
  load without self-deadlocking. Four recursive callers
  updated (two in loadDependencies + producer + logger
  lookups). LoadService is not on a hot path — full mutex
  serialisation adds no measurable overhead but rules out
  the whole class of concurrent-map bugs in the loader.

### Added

- **Optional `net/http/pprof` endpoint on `/run/slinit/pprof.sock`,
  guarded by the `pprof` build tag.** Stock builds compile a no-op
  stub (`cmd/slinit/pprof_stub.go`, 7.7 MB binary, zero
  runtime surface). Diagnostic builds with `-tags pprof`
  compile the real handler (`cmd/slinit/pprof.go`, +5 MB
  binary for the net/http + pprof surface, socket chmod 0600
  root-only). Two-file layout means the diagnostic can be
  resurrected any time by rebuilding with the tag — no code
  changes required.

  Rebuild + hot-patch flow (~2 minutes):

  ```
  go build -tags 'paniconce pprof' -ldflags='-s -w' \
      -o /tmp/slinit ./cmd/slinit
  scp /tmp/slinit target:/usr/bin/slinit.new
  ssh target 'mv /usr/bin/slinit.new /usr/bin/slinit && \
              slinitctl shutdown softreboot now'
  # PID 1 picks up new binary; socket at /run/slinit/pprof.sock
  ssh target 'curl --unix-socket /run/slinit/pprof.sock \
      http://x/debug/pprof/heap' > before.pprof
  # ... induce load ...
  go tool pprof -diff_base before.pprof after.pprof
  ```

  First use of this endpoint closed the RSS-growth observation
  from perf case `141`: live heap unchanged at 4661 kB across
  12500-op load window, goroutine count constant at 37 —
  confirmed the observed +2.7 MB RSS delta is Go runtime heap
  arena, not a leak.

- **`tests/performance/ssh/` expanded from 14 to 93 cases.**
  Comprehensive coverage of slinit's control-surface hot path:
  all slinitctl read + write ops, journal read/write/filter
  variants, concurrent client scaling (1→128), lifecycle
  scaling curve (1/2/4/8/16/20-way), long-tail latency,
  reader-writer racing, cross-service concurrency, negative
  paths, OpenRC compat shims, specialised directives (PSI /
  cgroup / fd-store), parser stress (50-directive svc, error
  path), and dep-tree scaling (10-node + 100-node chains).

  Two disruptive cases (`580`, `600`) stay in-tree
  behind `SLINIT_ALLOW_DISRUPTIVE=1` — they exist to validate
  the DirLoader fix and would kernel-panic slinit again if
  the mutex is ever removed. One case (`810`
  socket-activation-on-demand) is a documented SKIP pending
  socket-activation semantics review.

  Publishable findings (numbers on ceres real hardware, kernel
  7.2.3-lowlatency-sunlight1, Go 1.26.8):

  - Slinit is CLI-fork/exec-bound, not IPC-bound: baseline
    slinitctl call = 1.06 ms; every socket op is within
    20-700 μs of the baseline.
  - Concurrent client scaling is FLAT to 128 clients (0.165
    ms/client at 128, matching 0.177 ms/client at 32) — no
    mutex contention.
  - Journal filter push-down implemented correctly: `-t tag`
    is 26% FASTER than unfiltered, `-p err` is 50% faster.
  - Bulk ops dramatically cheaper than N × individual: `reload-
    all` = 1.30 ms (10x cheaper than 13 sequential reloads);
    `restart` (1.29 ms) = HALF of `start && stop` (2.69 ms).
  - Fair scheduling verified: light `status` p99 under
    sustained heavy `-n 5000` reads = 1.94 ms, essentially
    identical to isolated baseline (1.98 ms).
  - Dep-walk on 100-deep chain = 1.94 ms (~8 μs/node) — linear
    but tiny.
  - Path-activation e2e (touch → observed STARTED) = 1.305 ms —
    inotify essentially real-time.
  - Full svc lifecycle (write file → start → stop → unload → rm)
    = 3.89 ms serial; 4.90 ms at 4-way concurrency (post-fix).

- **`tests/performance/ssh/run.sh` forwards
  `SLINIT_ALLOW_DISRUPTIVE`** through the SSH invocation so
  disruptive-gated cases run when the operator explicitly
  opts in. Previously only `ITERS` was passed to the remote
  shell — disruptive cases always saw the env var unset and
  always skipped.

## [2.2.6] — 2026-09-05

Journal-recovery hardening pass + enable/disable workflow polish +
first real cold-boot performance harnesses. The journal fixes are
motivated by the same class of crash-tolerance bug: a hard reboot
mid-write leaves the tail of a `.journal` file in one of several
truncated shapes, and prior code panicked or crash-looped on each.
This release absorbs every truncation shape observed while shaking
down the demo's `--persist` flag. The demo/UX pass closes the last
gap where `slinitctl enable X` / `disable X` didn't round-trip
symmetrically against `all-services.d/`. The perf-benchmark harnesses
give slinit its first published cold-boot numbers so it can be
plotted alongside dinit / systemd / runit in comparison literature.

### Added

- **`tests/performance/demo/` — four QEMU cold-boot harnesses.**
  `cold-boot.sh` boots the full 34-service demo, `minimal-boot.sh`
  strips to a single service for parity comparison, `fork-exec-
  throughput.sh` generates N `type=scripted, command=/bin/true`
  mock services to isolate per-service fork+exec+wait cost, and
  `pid1-footprint.sh` measures steady-state RSS after an idle
  wait (Go GC settle). All four share `_lib.sh`: a
  `perf_write_collector` that emits the measurement service
  inline (parameterised depends-on + optional pre-dump sleep),
  `perf_extract_block` that strips ANSI colour + the `\r`
  `/dev/console` tacks on, and `perf_median` / `perf_p95` /
  `perf_summary` for the benchstat-compatible output tables.
  Each harness owns only its own service-tree wiring; driver
  loop is identical.
- **`tests/performance/` tiered into `runtime/`, `demo/`, `ssh/`.**
  Existing Go micro-benchmarks moved to `runtime/` (package
  renamed to `perfruntime` since Go's stdlib owns `runtime`).
  `demo/` holds the QEMU-driven harnesses above; `ssh/` reserved
  for planned SSH-driven end-to-end latency benchmarks
  (`ctl-latency`, `journalctl-throughput`, `enable-disable`).
  README at each tier explains what belongs where.

### Fixed

- **`pkg/journalbin` writer: chain recovery tolerates truncated
  ENTRY_ARRAY tail.** Prior `recoverEntryArrayTailLocked`
  returned EOF as-is when the last written entry-array header
  extended past end-of-file, which crash-looped the demo's
  `journal-demo` service after every unclean shutdown. Now
  treats truncation as "scan boundary reached, chain valid up
  to here" — the reader clamps at the last complete entry-array
  and future writes append cleanly.
- **`pkg/journalbin` writer: FSS recovery tolerates truncated
  tail.** `recoverFSSStateLocked` had the same class of bug in
  the sealed-tag scan path. Extended `isTruncationErr` to
  recognise `io.EOF`, `io.ErrUnexpectedEOF`, and their
  `fmt.Errorf %w` wraps as end-of-usable-data signals rather
  than fatal errors.
- **`pkg/journalbin`: "expected ENTRY_ARRAY got X" treated as
  truncation.** When the tail region has been zero-filled by a
  crash mid-fallocate, the object type at the recovery cursor
  reads as UNUSED (or any other non-ENTRY_ARRAY value) instead
  of returning EOF. Previously fatal; now treated as
  "recovered as much as possible, stop scanning".
- **`pkg/journalbin`: FSS recovery treats `size < HeaderSize` as
  scan boundary.** A partially-written object header with a
  size field smaller than the header size itself is another
  truncation shape — same fix applies.
- **`pkg/journalbin` Iter: overflow-safe bounds + forward-
  progress guard.** Fuzzing surfaced an integer-overflow path
  where `Iter` would loop indefinitely on a hostile file
  (`ObjectHeader.Size` wraparound + `AlignUp` overflow). Bounds
  now use overflow-safe arithmetic, and a forward-progress
  guard aborts if the cursor doesn't advance between iterations.
- **`cmd/slinit-journalctl`: `isTruncationErr` classifies zero-
  region shapes too.** `--list-boots` walk hit the same trap as
  the writer: reading past the end of a truncated file returned
  errors that weren't in the original `isTruncationErr`
  predicate, aborting the multi-file scan mid-walk. Extended
  the classifier to match the writer's set.
- **`demo/services/all-services` uses `waits-for.d =
  all-services.d/`.** Previously listed every workload with an
  explicit `waits-for:` line, so `slinitctl enable X` /
  `disable X` couldn't manipulate the boot bundle without
  editing the file. Now enumerates via a symlink directory
  operators toggle — the OpenRC `/etc/rc.conf`-alike UX slinit
  was missing.
- **`waits-for.d` directive takes `:` operator, not `=`.**
  Config parser accepts both forms for value directives but
  dependency directives (including `waits-for.d`) require `:`.
  Fixed in the demo service file that hit this first.
- **`pkg/control` persistEnable/Disable respect the service's
  `waits-for.d` directive.** `slinitctl enable X` / `disable X`
  had hardcoded `waits-for.d/` as the symlink target directory,
  so services declaring a non-default `waits-for.d` name (like
  `all-services.d`) wouldn't round-trip. Now looks up the
  actual directory from the service's config via a new
  `WaitsForDirs()` accessor and `enableDirFor()` helper.
- **`demo/services/*` @meta enable-via all-services.** Adds
  `@meta enable-via all-services` to every workload that
  should be togglable via `slinitctl enable/disable`, so the
  CLI resolves the right from-service instead of failing on
  ambiguity. 34 services touched.

## [2.2.5] — 2026-09-04

Journal multi-boot pass. `journalctl --list-boots` now surfaces
every boot the on-disk journal covers (not just the current
process's ring buffer), `-b -N` relative indexing resolves via
the same aggregator, and the QEMU demo gained a `--persist` flag
that wires a virtio disk through to `/var/log/slinit-journal` so
multiple hard-reboot cycles accumulate in `--list-boots` instead
of getting wiped by the initramfs tmpfs. Two PID-1 SIGCHLD reaper
race fixes shipped alongside — noticed while shaking down the
demo, applied under the "surfaces once, fix once" principle.

### Added

- **`journalctl --list-boots` walks on-disk journals**. Prior
  implementation queried only the control-socket ring buffer, so
  a host with a running `slinit-journald` still only saw the
  current boot. `runListBoots` now aggregates BootID→(first_ts,
  last_ts) from three sources: the ring buffer, every `.journal`
  binary Phase B file under `/var/log/slinit-journal/` +
  `/run/slinit-journal/` (via `pkg/journalbin.MultiReader.Iter`),
  and every `.jsonl` / `.jsonl.gz` Phase C file in the same
  dirs. Same-BootID entries across sources collapse into one row
  spanning the widest bounds seen.
- **`journalctl -b -N` relative boot indexing**. `-b -1` for
  "previous boot" was the workhorse of post-mortem debugging on
  systemd hosts and slinit previously rejected it with a
  helpful-but-noisy "use --list-boots to look up the ID". New
  `resolveBootSpec` walks the same aggregator and resolves `-N`
  to a concrete 32-hex boot-id, then routes the query through
  `runFromDirectory` (which reads `/var/log/slinit-journal/`)
  with a new `QueryFilter.BootID` field so events from other
  boots don't leak through. `-b <hex>` and `+N` shapes handled
  in the same code path. `-b -N -f` rejected — past boots don't
  emit new events.
- **`journalctl --list-boots` tolerates unclean-shutdown
  truncation**. A hard reboot mid-write leaves the tail
  ENTRY_ARRAY of the active `.journal` file pointing past
  end-of-file. New `isTruncationErr` classifier absorbs `io.EOF`
  / `io.ErrUnexpectedEOF` (and their `fmt.Errorf %w` wraps) as
  "reached end of usable data on this file, keep going" while
  still surfacing genuine unreadable-file errors (bad magic,
  permissions). Investigating "why did we hard-reboot last time"
  now returns useful results instead of erroring out on the
  corrupt-tail file.
- **`journalctl` accepts `.journal` files under `--directory`**.
  `journalFilesUnder` had `.jsonl / .jsonl.gz / .slj` but was
  missing `.journal` (binary Phase B extension), so
  `runFromDirectory` couldn't find binary files even though
  `--list-boots` could. Whitelist extended.
- **`demo/run.sh --persist` provisions a persistent virtio
  disk**. Creates `_output/journal.img` (256 MB sparse) on first
  use, attaches via `-drive file=…,format=raw,if=virtio`, and
  echoes the resulting flag on the startup line so the operator
  can confirm QEMU received it. Kernel modules (`virtio_blk`,
  `virtio_pci`, `fat`, `vfat`, `nls_cp437`, `nls_ascii`) now
  bundled into the initramfs from the Alpine linux-virt package.
- **`demo/services/persist-journal-mount`**: `scripted` service
  that mkfs-vfats `/dev/vda` on first use and mounts it at
  `/var/log/slinit-journal` with explicit `codepage=437,
  iocharset=ascii` (vfat mount rejects `EINVAL` without a loaded
  NLS charset). Idempotent — a `mountpoint -q` gate skips the
  setup on softreboot passthrough, and a `mount -o remount,rw`
  handles the softreboot "shutdown left it ro" case. Logs its
  mount-vs-tmpfs decision to `/run/persist-journal-mount.log`
  for post-boot inspection. Depends on `system-init`;
  `journal-demo` depends on it.
- **`demo/build.sh` caches the FSS key at `_cache/journal-key`**
  so it survives `rm -rf _build/rootfs` on every rebuild.
  Previously each `./build.sh` minted a fresh random key,
  invalidating the TAG chain in any journal file written by a
  previous `--persist` run — the next boot's `slinit-journald`
  crash-looped with exit 1. Delete `_cache/journal-key`
  intentionally to rotate.
- **`demo/README.md`**: new "Multi-boot journal listing" section
  documenting the `--persist` workflow, softreboot-preserves-
  boot-id caveat (systemd parity — must hard-reboot for a new
  entry), and reset instructions.

### Fixed

- **`waitid ECHILD` swallow in cron + finish-command**. slinit as
  PID 1 runs a global SIGCHLD reaper (`pkg/process/exitrouter.go`)
  that collects every child zombie. `CronRunner.executeCommand`
  and `ProcessService.execFinishCommand` both use vanilla
  `os/exec.CommandContext` — they compete with the reaper, and
  when the reaper wins `cmd.Run()` returns `waitid: no child
  processes`. The commands DID run and exit; only the exit code
  is unobservable. Absorb `ECHILD` via new `isECHILDErr` helper
  in `pkg/service/cron.go`; `finish-command` at
  `pkg/service/process.go:2628` reuses the same predicate.
  Regression-guarded so `*exec.ExitError` still surfaces
  correctly.

### Housekeeping

- `demo/services/*`: escaped bare `$VAR` / `$((…))` / `$(cmd)`
  as `$$` in 20 service files (`hello`, `ticker`, `app-one`,
  `app-two`, `cron-demo`, `hello-logged`, `vtty-svc`,
  `backoff-demo`, `logfile-demo`, `logger`, `shared-log`,
  `sandbox-demo`, `cgroup-demo`, `cgroup-worker`, `ssd-demo`,
  `extra-actions`, `healthcheck-demo`, `env-demo`, `socket-demo`,
  `runit-svc`). Slinit's `command =` parser pre-expands `$VAR`
  at load time (documented behaviour), so shell-side references
  need `$$` to reach the runtime shell. Fixed the visible
  "message  " (empty counter) noise the demo produced.

## [2.2.4] — 2026-09-03

Feature-heavy release: full `slinit-journalctl` systemd parity (flag
surface + short-form aliases + output formats), first-class nspawn-
style container integration (three-tier architecture + working demo),
and a correctness fix for a state-machine race that Tier 3 fuzz
surfaced. Every code fix that landed here originated in a test that
now guards it.

### Added

- **`pkg/machine` — flat-file container registry** (Tier 1). Files
  under `/run/slinit/machines/<name>` map operator-chosen names to
  the container's host-visible PID 1. No D-Bus, no management
  daemon — mirrors OpenRC/runit "flat files instead of a service
  manager for the service manager". 14 tests cover roundtrip, atomic
  overwrite, invalid-name/path-traversal/bogus-PID rejection,
  liveness probing, and journal-file enumeration under a container
  rootfs.
- **`slinit-machinectl`** (Tier 2): CLI over `pkg/machine` with
  `register / unregister / list / status / show` subcommands.
  Modelled on systemd's `machinectl` subset that fits slinit's
  runtime model.
- **`slinit-nspawn`** (Tier 3): namespaced container launcher.
  Creates PID / mount / UTS / IPC (+ optional NET) namespaces via
  self-reexec + `CLONE_NEW*`, pivot_root into the target rootfs,
  standard virtual FS bind mounts (`/proc`, `/sys`, `/dev/pts`,
  `/run`, `/tmp`), then execs `/sbin/slinit` (or `--init=PATH`) as
  PID 1 inside. Signal proxy forwards SIGTERM/SIGINT from the
  launcher to container PID 1; registry cleanup runs on child exit.
- **`slinit-journalctl -M CONTAINER`** now dispatches into the
  container's journal via `pkg/machine` + `/proc/PID/root/run/
  slinit.socket`, replacing the earlier WARN-shim. Explicit `--file/
  --directory/--root/--image` still win. Unknown or stale machines
  return a clean error identifying the registry path.
- **`slinit-journalctl` full 15/15 output-format parity** with
  systemd. 9 new modes: `short-precise`, `short-iso-precise`,
  `short-full`, `short-monotonic` (dmesg-style `[    S.uuuuuu]`
  bracket), `short-unix`, `with-unit` (multi-unit disambiguation),
  `json-pretty` (indented), `json-sse` (`data: JSON\n\n` for browser
  EventSource), `json-seq` (RFC 7464 `\x1e JSON \n` for `jq --seq`).
- **`slinit-journalctl` full 65/65 flag-surface parity** with
  systemd `journalctl`. Short-form aliases `-S/--since`, `-i/--file`,
  `-N/--fields`, `-W/--no-hostname`. New `-I` resolves to the latest
  invocation of `-u UNIT` at run time (requires `-u`, mutually
  exclusive with `--invocation=`). `--no-pager` accepted as a silent
  no-op for script portability.
- **`condition-cpu-feature` arch-prefix syntax** (`arm64.bti` ⇔
  bare `bti` on arm64, false everywhere else) — retroactive port of
  systemd `d518675741` (2026-07-10) missed in the July 14 v261 sweep.
- **`demo/alpine-nspawn/`**: end-to-end walkthrough with Alpine
  minirootfs, three sample services (ticker/httpd/shell all pure
  `/bin/sh` loops so no busybox-applet dependencies), fetch + setup
  + run + stop scripts, and README documenting the flow. Live-
  tested — `-M alpine-demo -f` streams container stdout in real time.

### Fixed

- **wedged-STOPPING state race** (surfaced by Tier 3 fuzz seed
  `[88 48 44 49]`). `svc.Record().PinStart()` enqueued
  `propPinDpt=true` but relied on the caller to drain — a racing
  `Stop(dep)` in the window between PinStart and ProcessQueues
  observed stale `deptPinnedStarted=false` and ran `doStop`,
  leaving the dep wedged in StateStopping forever. Fixed with new
  `ServiceSet.PinStartService` / `UnpinService` wrappers that hold
  `queueMu` + call `processQueuesLocked` atomically, mirroring
  dinit's control-layer `pin_start(); process_queues();`
  convention. All three production callers routed through the
  wrappers. `TestPinStartServiceWrapperDrainsPropagation` locks
  in the fix.
- **`readEntryArray` unbounded allocation** (fuzz-caught DoS): a
  hostile `ObjectHeader.Size` in a `.journal` file triggered a
  multi-EB `make([]byte, oh.Size-16)` and OOMed the reader. New
  `maxEntryArrayObjectSize` cap tied to the writer's
  `entryArrayMaxCap=4096`. Corpus `0e62be2bf96a4a88` guards the
  regression.
- **`ParseCPUAffinity` unbounded loop** (fuzz-caught DoS): input
  `0-79999999` allocated ~640 MB of `[]uint` + a same-size map.
  New `MaxCPUNumber=65535` cap (10× above any realistic CPU count)
  rejects with a clean error. Corpus `fdbd62cae53e1173` guards.
- **Wire-layer NUL rejection in `DecodeServiceName`** (fuzz-caught
  defense-in-depth) — see `pkg/control`.
- **`readZoneTab` filters NUL + `..` + `/`-prefixed entries**
  (fuzz-caught defense-in-depth) in `slinit-timedatectl` zoneinfo
  enumeration.
- **`115-protect-hostname` / `113-protect-clock` / `112-protect-
  kernel-logs` / `111-protect-kernel-modules`** — polled
  `/proc/PID/status` for Seccomp mode over 10×200 ms rather than
  a single-shot read after `sleep 0.5`. Same fix pattern as
  `116-lock-personality` shipped earlier; race is between slinit's
  post-fork `Started()` event and `slinit-runner`'s pre-exec
  `seccomp.Install()`.

### Tests

- **Fuzz suite: 21 targets → 34 targets** across 9 packages,
  in three focused passes:
  - **Tier 1 (depth)**: round-trip invariants on 8 control-protocol
    encode/decode pairs + `FuzzServiceNameSemantics` wire-vs-loader
    consistency check that immediately surfaced the NUL-in-
    DecodeServiceName gap.
  - **Tier 2 (breadth)**: 12 new targets across 8 packages
    (`FuzzFstabParse`, `FuzzJournalBinaryDecodeHeader`,
    `FuzzJournalBinaryOpenReader`, `FuzzDecodeValue`,
    `FuzzLoadMachineInfo`, `FuzzParseOSRelease`, `FuzzReadZoneTab`,
    `FuzzValidateZone`, `FuzzTmpfilesParseLine`,
    `FuzzSysusersParseLine`, `FuzzParseSystemdUnit`,
    `FuzzAnalyzeRunScript`, `FuzzParseChpst`,
    `FuzzParseOpenrcScript`, `FuzzParseDepend`).
  - **Tier 3 (state machine, in-package `pkg/service`)**: single
    `FuzzStateMachine` driving a 3-node dep chain through pseudo-
    random sequences of Start/Stop/Restart/ForceStop/PinStart/
    Unpin/ProcessQueues; surfaced the wedged-STOPPING bug fixed
    above.
- **Full-suite verified on 40-core hardware**: `for f in $(go test
  -list 'Fuzz.*'); do go test -fuzz=$f -fuzztime=5m; done` runs
  ~1–2 billion iterations across all 34 targets with zero new
  findings after this session's fixes.
- **Alpine-nspawn end-to-end** live-tested: `sudo ./run.sh` boots
  the container, `slinit-journalctl -M alpine-demo -u ticker -f`
  streams `TICK N` lines at 5 s cadence with correct hostname
  (`alpine-demo`) and container-local PID (12).

### Housekeeping

- `.gitignore` refactored to glob patterns (`/slinit-*`, `/rc-*`,
  `/slinitctl-*`) — every existing + future `cmd/` binary covered
  without another edit. `git check-ignore` verified `cmd/` source
  directories remain fully tracked.
- `demo/build.sh` now bundles `slinit-machinectl` + `slinit-nspawn`
  into the QEMU rootfs.
- `tests/fuzz/README.md` sequential-runner snippet anchors `-fuzz`
  regex with `^$` so a name that's a prefix of another target
  (`FuzzDecodeServiceStatus` vs `FuzzDecodeServiceStatus5`)
  doesn't fail with "matches more than one".

## [2.2.3] — 2026-08-31

Test-only point release on top of v2.2.2. No behaviour changes to
slinit itself.

### Test infrastructure

- **`116-lock-personality` — polls for seccomp filter install.**
  Under slow VMs the single-shot `/proc/PID/status` read in this
  test could catch the child between `slinit`'s post-fork
  `Started()` call and `slinit-runner`'s pre-exec `seccomp.Install()`
  — `Seccomp:` briefly reads 0, the test asserts 2, flake. Poll the
  field for up to 2s (10 × 200ms) so the runner has room to finish
  its hardening pipeline on any reasonable host; the fast-path
  break-out keeps normal runs at zero extra latency. Slinit itself
  is behaviourally correct: `STARTED == fork happened`, matching
  systemd `Type=simple` semantics.

## [2.2.2] — 2026-08-30

Point release on top of v2.2.1 — three state-machine bug fixes
targeting long-latent regressions in the restart / smooth-recovery
paths, plus one small dinit-parity port and a DMI detection
addition.

### Code fixing

- **`restart-delay` + `restart-delay-step` / `restart-delay-cap` now
  applied on non-smooth-recovery restarts.** Latent since the
  progressive-backoff feature landed. `nextRestartDelay()` was
  called only from `doSmoothRecovery`; services configured with
  plain `restart = on-failure` or `restart = yes` respawned as fast
  as the state machine could turn over, ignoring the entire delay
  machinery. A crash-looping service would burn every restart-limit
  slot in milliseconds before the backoff had a chance to slow it
  down. Fix routes `Stopped()`'s willRestart branch through a new
  `Service.ScheduleRestartWithBackoff()` hook — `ServiceRecord`'s
  default returns false (no delay) so unaffected service types
  keep their existing behaviour; `ProcessService` overrides to
  compute `nextRestartDelay()`, and if `time.Since(lastStartTime) <
  effectiveDelay`, arms a `time.AfterFunc` for the remainder and
  defers `initiateStart` until the timer fires. Uses a private
  `AfterFunc` timer rather than the shared `processTimer` because
  `monitorProcess` exits after `handleChildExit` returns, leaving
  the shared timer's monitor-loop listener dead. The callback
  re-checks `state == StateStopped && desired == StateStarted`
  before firing so an operator who runs `slinitctl stop` while the
  timer is pending doesn't get a surprise restart. Surfaced by
  functional test `53-restart-backoff` which had been failing
  silently (gap1=1s from `date +%s` second-boundary noise,
  gap2=0s).

- **Smooth-recovery readiness-pipe failure treated as termination.**
  Mirrors dinit upstream `991fceeb` (2026-08-30, "Better handling of
  smooth recovery failure"). A service with `notify` +
  `smooth-recovery` whose respawned process closed the readiness
  pipe without signalling (child crashes pre-notify, `dup2` moves
  fd 3 elsewhere) was silently ignored by
  `handleReadyNotification`'s early-return on `state !=
  StateStarting`, leaving the service wedged at `StateStarted`
  with no live PID while dependents believed it was up. Fix
  extends the state-check branch to detect `state == StateStarted
  + ready == false` and route through
  `handleUnexpectedTerminationLocked` so the state machine
  transitions out. Narrow combination (`notify` + smooth-recovery
  + child that crashes post-fork pre-notify), but silent wedging
  is the worst failure shape when it hits.

- **`slinit-hostnamectl` detects Alibaba Cloud ECS as KVM.** Mirrors
  systemd `abffa868a8`. The narrower `Alibaba Cloud ECS` match
  (rather than the bare `Alibaba Cloud` sys_vendor that can appear
  on non-VM hardware) tags actual ECS instances instead of falling
  through to the cpuinfo hypervisor-flag `unknown`. Coverage-locked
  by `TestDetectVM_DMIMatches` across eight vendors.

### Test infrastructure

- **`TestScriptedServiceNoStrayTimers`** — defense-in-depth
  regression lock for the class of bug dinit closed with
  `6ee41c74` (missed timer clear on scripted-service exit paths).
  Slinit is structurally safe (`cancelTimer()` unconditional at the
  top of every `handleStartExit` / `handleStopExit`), but this
  test guarantees a future refactor can't quietly move the cancel
  into a conditional branch without the CI catching it. Five
  subtests cover the representative exit paths (successful
  start+stop, start-command failure, exec failure, stop-command
  failure, no-commands immediate transitions).

## [2.2.1] — 2026-08-12

Point release on top of v2.2.0 — two new systemd-compat CLIs land as
first-class binaries, and the boot-failure rescue shell becomes
usable on serial consoles.

### New features

- **`slinit-hostnamectl`** — systemd `hostnamectl(1)` parity,
  D-Bus-free. Native Go implementation of `status` / `hostname [NAME]`
  / `icon-name` / `chassis` / `deployment` / `location`, with the
  scope flags `--transient` / `--static` / `--pretty` and JSON output
  (`--json=pretty|short|off`, `-j`). Reads and writes on-disk sources
  directly: `/etc/hostname` (kernel + static), `/etc/machine-info`
  (pretty / icon / chassis / deployment / location + hardware
  metadata), `/etc/machine-id`, `/proc/sys/kernel/random/boot_id`,
  `/etc/os-release`, `/sys/class/dmi/id/*`, `uname(2)`. Chassis
  auto-detects from SMBIOS chassis_type + container / VM heuristics
  (docker, podman, lxc, nspawn, kvm, qemu, vmware, virtualbox, xen,
  hyper-v, ec2). `-H/--host` and `-M/--machine` parse cleanly but
  return an error at runtime — no D-Bus, no nspawn integration.
  `hostnamectl` symlink onto `slinit-hostnamectl` for muscle memory.

- **`slinit-timedatectl`** — systemd `timedatectl(1)` parity,
  D-Bus-free. `status` / `show` (KEY=VALUE) / `set-time` (RFC3339,
  systemd form, `@epoch`, relative `+5min`/`-2h`/`+1d`, `now`) /
  `set-timezone` (atomic `/etc/localtime` symlink swap + zone
  validation via TZif magic, rejects `..` and absolute paths) /
  `list-timezones` (prefers `zone1970.tab`, falls back to `zone.tab`,
  then filesystem walk) / `set-local-rtc [--adjust-system-clock]`
  (writes `/etc/adjtime` line 3, optional `hwclock --systohc`
  passthrough) / `set-ntp` (probes `/etc/slinit.d/` for chronyd /
  systemd-timesyncd / ntpd / openntpd / sntp, then `slinitctl
  enable/disable` + `start/stop`). Reads `/dev/rtc` via
  `RTC_RD_TIME` and interprets it per `/etc/adjtime`. `-H/--host` /
  `-M/--machine` + timesyncd-specific subcommands
  (`timesync-status` / `show-timesync` / `ntp-servers` / `revert`)
  parse but return errors at runtime with pointed diagnostics.
  `timedatectl` symlink for muscle memory.

### Code fixing

- **Rescue shell usable on serial consoles.** The `[s]` drop-to-shell
  action after a boot failure produced a shell where the operator's
  input was half-eaten (typing `stty` yielded `ty`), empty
  `bash-5.3#` prompts multiplied, and busybox ash flooded the
  console with `[38;5R` cursor-position report replies. Five small
  patches close every failure mode: the boot debugger's console
  reader is stopped before the rescue menu opens (was racing with
  the shell for every byte); `TIOCSWINSZ` seeds a 24×80 winsize on
  serial ttys with no WINCH history (stops the line-editor fallback
  that queries cursor pos via `ESC[6n`); the tty input buffer is
  flushed at exec (drops stale terminal replies from the menu's
  rendering); `TERM=dumb` + `LINES=24` + `COLUMNS=80` are exported
  to the child so bash's readline skips ANSI entirely; and
  `/bin/bash` sits before `/bin/sh` in shell candidates (bash
  respects `TERM=dumb`, busybox ash doesn't for the query). Applied
  at every fork-shell site — rescue menu, boot debugger `[s]`,
  `--debug-shell` on tty9, `bootmode=rescue/emergency`. `demo/run.sh`
  gains a `--no-monitor` flag that swaps `-serial mon:stdio` for
  `-serial stdio -monitor none` — was a diagnostic detour, kept as
  a useful knob for similar console investigations.

- **Transient-hostname sentinel filter.** `hostnamectl status`
  hid the `Transient hostname` field when the kernel reports one of
  the "unset" sentinels — `(none)` (Linux placeholder before any
  `sethostname(2)` call) or `localhost` / `localhost.localdomain`
  (distro-default before real config lands). Matches systemd-hostnamed's
  same filter and stops the field from showing meaningless text on
  fresh installs.

- **Decoded wait status in stop-command failure log.** The rare
  "stop command failed" error line printed the raw 16-bit wait(2)
  status word (`status: 1280`) instead of the decoded exit code
  or signal. Now emits `exit code N` for normal exits, `killed by
  signal N (name)` for signal deaths, or a labeled raw form for
  the stopped/continued edge case.

- **`restart-limit-count = 0` now honored as "unlimited".** The
  runtime already treated `maxRestartCount == 0` as "no restart
  rate limit" (matching what an operator writing 0 in a service
  file expects), but the loader was silently dropping explicit
  zeros: the four `if desc.RestartInterval > 0 ||
  desc.RestartLimitCount > 0` gates couldn't distinguish an
  unset int field from an explicit zero, so the built-in default
  (3 restarts / 10s) kept applying. Added a `RestartLimitCountSet
  bool` companion field so the parser can record intent; loader
  gates now key off it. Negative values are rejected at parse
  time. The demo's `tty` service now uses this (`command =
  /bin/bash --login -o ignoreeof` + `restart-limit-count = 0`)
  so an operator can `logout` or Ctrl-D as many times as they
  like without cascading the boot into a BOOT COLLAPSE — matches
  what `agetty` on `tty1..N` does.

## [2.2.0] — 2026-08-09

**Stable-release milestone.** Rolls up the entire v2.1.x line
(v2.1.0 → v2.1.14) into a minor-version bump so downstream
packagers, distros, and image builders can pin against a single
stable tag before the v2.2.x lane opens next week. No code
changes on top of v2.1.14 — the git-tree contents are
byte-identical to `v2.1.14`; the tag exists purely as a stable
anchor.

### What v2.1.x delivered (recap)

- **Journal pipeline — 65/65 systemd `journalctl` flag parity**
  (v2.1.0 → v2.1.12). Full query surface (`-t/-T/-g` with case
  heuristic, `-b/--boot/--this-boot`, `-c/--cursor/--after-cursor/
  --cursor-file`, `--since/--until` with human-time forms),
  display (`--utc/--no-hostname/--truncate-newline/--no-full/
  --output-fields`, 6 `-o` formats), introspection (`--fields/
  --header/--disk-usage/-F/--list-boots`), maintenance
  (`--sync/--rotate/--vacuum-*` + `--flush/--relinquish-var/
  --smart-relinquish-var` via UNIX DGRAM admin socket), FSS
  sealing (`--setup-keys/--force/--verify/--verify-key/
  --interval`), message catalog (`-x/--dump/--list/--update`),
  invocation tracking (per-start `SLINIT_INVOCATION_ID` +
  `--invocation` + `--list-invocations`), journal namespaces
  (per-daemon `--namespace=NS` with auto-suffixed paths +
  filter + `--list-namespaces`), disk-image dissection
  (`--image` + `--image-policy` via losetup+mount). Backing
  daemon writes both JSONL (Phase C, gzip-rotated) and binary
  (Phase B, SLJRNL01 with FSS TAG chain via HKDF-SHA256 +
  HMAC-SHA256).
- **Migration converters** (v2.1.4-5): scripted migration path
  from runit, OpenRC, and systemd via `slinit-runit-convert` /
  `slinit-openrc-convert` / `slinit-systemd-convert`. Runit
  converter validated 46/46 lint-clean against real void
  `/etc/sv/*` including `log/run` companion pairing with
  `log-type = pipe` + `consumer-of`; auto-emits `waits-for:
  DEP` from `sv check DEP` in run scripts; recognises the
  runit 2025-08 `chpst -A` alarm flag (WARN, no slinit
  runtime-alarm primitive).
- **`slinit-supports`** self-introspection CLI (v2.1.0) —
  `--list-directives` / `--list-opcodes` / `--list-all` and
  name lookup so package managers can query slinit's
  capability set without parsing source.
- **`slinitctl analyze`** subcommand dispatcher (v2.1.2) —
  `time`, `blame`, `critical-chain`, `dot`, plus a `plot`
  stub. Replaces the removed `slinit-analyze` binary.
- **Recovery + boot-debugger subsystem (`pkg/recovery` +
  `pkg/bootmode`)** — the largest v2.1.x land after journalctl.
  Two new packages plus ~22 recovery commits across v2.1.1 →
  v2.1.2 bring slinit to systemd-analyze parity on the boot-
  failure UX axis.
    - **v2.1.1 — Interactive boot debugger** (`pkg/recovery`):
      Ctrl-B trigger during boot opens a rescue menu (cbreak
      tty mode so keypresses fire without Enter, tcflush of
      pending tty input before menu reads, EOF from canonical-
      mode maps to `ActionRetry` for Ctrl-D UX). Force-fail
      target filters aggregate services (they can't be force-
      failed meaningfully). Boot debugger detaches from the
      console BEFORE a console-owning service exec so it never
      clobbers the child's terminal.
    - **v2.1.2 Phase 1 — Structured kernel-cmdline parser**
      (`pkg/bootmode`): typed `Options` struct with `Mode`
      enum (Default/Emergency/Rescue), plus `DebugShell`,
      `ConfirmSpawn`, `CrashShell`, `LogLevel`, `Debug`.
      `Parse(string)` and `ParseFromProc()`. Wires
      `slinit.log-level=` straight into `logger.SetLevel`.
    - **v2.1.2 Phase 2+3 — Emergency vs Rescue split + tty9
      debug-shell**: Emergency drops to `sulogin` before
      services start; Rescue keeps the control socket +
      eventloop alive so operators can `slinitctl` the box
      while debugging; tty9 debug-shell runs in a respawn
      loop when `slinit.debug-shell` is on the cmdline.
    - **v2.1.2 Phase 4 — `slinit-analyze` replaced by
      `slinitctl analyze`** subcommand dispatcher: `time /
      blame / critical-chain / dot / plot`; the standalone
      `slinit-analyze` binary was removed as a duplicate.
    - **v2.1.2 Phase 5 — Confirm-spawn + crash-shell**
      (systemd parity): `confirm-spawn` gates every service at
      `allDepsStarted` so all 5 service types prompt (process /
      scripted / bgprocess / internal / triggered), single-
      keypress cbreak dispatch. `crash-shell` drops into a
      shell on PID 1 goroutine panic, with `SetCrashPause`
      freezing every subsequent `callBringUp` while the shell
      runs so a bounce-loop doesn't kill the debugging session.
      `defer shutdown.CrashRecovery` wraps every long-lived
      goroutine (rescue/debug-shell/test-hook) since Go's
      main-goroutine `defer recover` doesn't catch other-
      goroutine panics.
    - **v2.1.2 Phase 6 — Recovery-pkg cleanup + unified UX**:
      shared menu-box primitives (`menuBoxBar`,
      `writeBoxHeader/Blank/Line/Footer`); `Debugger.Stop`
      waits on `menuMu` before restoring termios so a live
      menu doesn't get its state pulled out from under it;
      `readByteWithTimeout` uses `time.After` per iteration +
      `clearPrompt` for a clean redraw. `pkg/logging` gains
      `PauseBootConsole`/`ResumeBootConsole` (via
      `bootConsolePaused atomic.Bool`) so the boot banner
      doesn't inter-print with a live menu.
    - Follow-up UX polish: five menu fixes (a56be20), end-to-
      end crash-shell validation + service-freeze during
      drop (24c4f20), signal-driven exit-noise swallowed on
      `runRescueShell` (929830f), demo fstab uses `noauto` so
      Rescue's `mount -a` exits clean (5ae8802).
- **Dinit-parity sweep** (v2.1.0): `DINIT_SERVICE` /
  `DINIT_CS_FD` / `DINIT_SOCKET_PATH` env-var aliases,
  `/etc/slinit/environment` auto-load, `XDG_CONFIG_HOME` +
  `$HOME/.config` dedup, dual-wire disable (`CmdDisableServiceV7=62`
  atomic default; `--dinit-compat` routes through
  `CmdRmDepV7=30` for real-dinit interop).
- **Test-suite catch-up** (v2.1.13): 39 new cases total (22
  acceptance, 17 functional) closing runtime-testable coverage
  for the v2.1.x arc.
- **Dev tooling** (v2.1.14): `tools/stats/` binary walks the
  repo for LOC / test / structure / feature-surface / doc
  counts (text / `--json` / `--markdown`). Excluded from the
  slpkgs template — dev-only.

### Verified surface

- **35 binaries** under `cmd/`
- **29 packages** under `pkg/`
- **2,413 test cases** total: 1,956 unit + 21 fuzz + 218
  functional (QEMU) + 218 acceptance (SSH); all green on the
  v2.1.14 CI run (`go vet` clean, race-detector clean, cross-
  compile clean for every command).
- **317 config directives + 106 wire opcodes** discoverable
  via `slinit-supports --list-directives` / `--list-opcodes`.

### Next lane

The v2.2.x line opens for the next batch of features / fixes.
Per per-version CHANGELOG detail below, this cut is the anchor
for downstream packagers that want a stable tag between the
v2.1.x rapid-iteration lane and whatever v2.2.x brings.

## [2.1.14] — 2026-08-08

Small triage cut: one upstream-parity fix in the runit converter,
one dev-only stats binary, and a big documentation refresh so the
README + CONTRIBUTING + man page + test-suite READMEs all match
the v2.1.0 → v2.1.12 surface. No changes to runtime behaviour.

### Fixed

- `slinit-runit-convert`: recognise runit 2025-08's new
  `chpst -A seconds` flag (SIGALRM timer, upstream commit
  `45b7fde`). Before this, `chpst -A 30 daemon` was silently
  parsed as an unknown flag + `command = "30 daemon"`. The
  converter now consumes the `-A` value + emits a WARN naming
  the missing slinit primitive (there's no runtime-alarm
  equivalent; `stop-timeout` is documented as the closest but
  different-semantic alternative). Regression guard:
  `TestParseChpstAlarmDoesNotEatCommand`. Landed as `bc986f0`.

### Added

- `tools/stats/` — dev-only project statistics binary. Walks
  the repo and reports LOC by language (Go / Shell / Markdown /
  YAML / XML / JSON / Makefile with code/comment/blank split),
  test counts (unit / fuzz / functional / acceptance — the two
  shell-driven suites surface both files-on-disk and real-cases
  counts), structural shape (packages, binaries, demo services,
  man pages), the feature surface (config directives + wire
  opcodes grepped straight from source so no built binary is
  required), and doc size (CHANGELOG versions + line counts).
  Text default, `--json` for CI, `--markdown` for README embed.
  Excluded from the slpkgs template on purpose — dev tooling,
  not something that ships to an operator's rootfs. Landed as
  `2ac5212`.

### Docs

- README.md — full refresh (`0421dc9`, +307/-17 LOC). Journal
  pipeline + journalctl 65/65 parity moved out of "deliberately
  out of scope" into the Features list, with the full flag
  inventory. New Features bullets for self-introspection,
  migration converters, `slinitctl analyze`, and boot recovery
  UX. Building section lists 8 new binaries. Companion Tools
  gains 7 new sections (journalctl / journald / journal-migrate
  / supports / three converters) with concrete example
  commands. Project structure enumerates the 6 new `cmd/` dirs
  + 8 new `pkg/` dirs. Roadmap adds Phases 41-54 covering
  v2.1.0 → v2.1.12.
- doc/man/slinit.8.md — description block lists upstart +
  systemd as additional feature sources; explicit journalctl +
  FSS-sealing callout; explicit out-of-scope list; new
  paragraph naming the three migration converters.
- CONTRIBUTING.md — test counts refreshed (218 / 218 / 1956);
  `pkg/` + `cmd/` enumerations bumped to today's 29 packages +
  35 binaries with pointers to `ls` for the live list.
- CLAUDE.md — verification-command comment refreshed to the
  actual test counts.
- tests/functional/README.md — 202-218 case rows added; count
  bumped 201 → 218.
- tests/acceptance/ssh/README.md — case-count phrasing bumped
  to 218 real cases (219 files on disk with `999-cleanup`).

## [2.1.13] — 2026-08-08

Test-suite catch-up. Closes the SSH-acceptance + QEMU-functional
coverage gap for every feature landed between v2.0.0 and v2.1.12
that can be exercised at runtime. No code changes; assertion tests
only.

### Added — tests/acceptance/ssh (197 → 219 cases)

22 new cases (198-219) covering:
- Converters (v2.1.4-5): runit basic + log companion (v2.1.5
  headline), openrc simple + wrapped, systemd Type/Restart/deps
  with suffix stripping.
- Journalctl group A-B (v2.1.6/7/10): identifier `-t/-T` with
  the v2.1.7 small-limit fix, `--vacuum-*` with current-day
  preservation + missing-dir tolerance.
- Journalctl C-D-E (v2.1.8-9): invocation tracking +
  `--list-invocations`, catalog round-trip via `--root`,
  `--setup-keys` + `--force` safety.
- Journalctl Sprints 3-4 (v2.1.11-12): `--namespace` + tag +
  `--list-namespaces`, `--image` + `--image-policy=strict`.
- v2.1.0-2 baseline: `slinit-supports`, `-b` shortcut, `-k`
  kernel events + render rules, `slinitctl analyze`
  (time/blame/critical-chain/dot/plot stub), journalctl symlink,
  verbose+export formats, `slinitctl disable` dual-wire,
  bracket target-PID rule.
- Deep dinit + FSS (v2.1.0): env-var compat
  (SLINIT_SERVICENAME + DINIT_SOCKET_PATH), FSS binary
  `--verify` clean + tamper detection, backlog replay banner.

Also lands a chmod-only sweep marking cases 170-197 executable
so an operator running `./cases/NN-…sh` directly does the right
thing (previously only mattered because run.sh invokes them via
`sh $file`).

### Added — tests/functional (201 → 218 cases)

17 new cases (202-218) covering the same feature surface from
the fresh-PID-1-boot side. Groups roughly mirror the acceptance
batch:
- 202 `--list-boots` + `-b` shortcut.
- 203 kernel events + render rules (gates on kmsg presence so a
  silent QEMU boot doesn't false-fail).
- 204 `slinit-supports` introspection.
- 205 `slinitctl analyze` subcommands + `plot` stub.
- 206 runit converter + log companion.
- 207 openrc converter (variable-only + wrapped paths).
- 208 systemd converter (Type/Restart/User+Group, line
  continuation, forking→bgprocess, oneshot restart default).
- 209 invocation tracking (fresh-boot version — exact count
  assertions).
- 210 catalog round-trip via `--root` prefix.
- 211 FSS `--setup-keys` + `--force` safety gate.
- 212 FSS binary `--verify` full tamper-detection round-trip.
- 213 dinit env-var compat.
- 214 `slinitctl disable` dual-wire (tolerant symlink probe;
  layout differs between guest and ceres).
- 215 journalctl verbose + export formats.
- 216 Group A bundle (`--fields` / `--header` / `--disk-usage`
  / `-F` / `--utc` / `--no-hostname` / `--output-fields` /
  `-g`).
- 217 vacuum + flush (direct file vacuum + spawned daemon for
  `--flush` / `--relinquish-var` via admin socket).
- 218 namespace daemon + `--list-namespaces` + filter (synthetic
  JSONL for the tag assertion since the QEMU minimal boot may
  not produce enough backlog events for the namespaced daemon
  to persist bytes in time).

`build-vm.sh` extended to install six additional binaries in the
guest so the new cases have something to exercise: `slinit-
supports`, `slinit-journalctl`, `slinit-journald`, and the three
converters. Also adds a `journalctl → slinit-journalctl` symlink
matching the slpkgs `post_install` convention.

### Not covered — reserved for manual QA / future harness work

- Boot debugger Ctrl-B (v2.1.1) — interactive tty.
- Rescue menu / Emergency-Rescue split / tty9 debug-shell /
  confirm-spawn / crash-shell (v2.1.1-2) — interactive tty +
  fatal-boot simulation.
- Bootmode kernel-cmdline parser (v2.1.2) — needs per-test
  kernel-args injection at VM boot.
- `--image` / `--image-policy` in the QEMU harness (v2.1.12) —
  needs `mkfs.ext4` in the Alpine minirootfs; acceptance case
  208 covers it against ceres.

## [2.1.12] — 2026-08-08

**Systemd journalctl parity project complete: 65 of 65 flags.**
Sprint 4 lands `--image` + `--image-policy` — the last two flags
in systemd's surface. Coverage 63/65 → **65/65 (100%)**.

### Added

- `--image=PATH` — attach a disk image via `losetup(8)` (read-only
  with `--partscan`), mount the first filesystem containing a
  recognised journal directory
  (`var/log/slinit-journal` / `run/slinit-journal` /
  `var/log/journal`), query it, detach on exit.
- `--image-policy=POLICY` — accepts slinit shorthand
  (`loose` / `strict` / `""`) and systemd's full colon-separated
  per-partition form
  (`root=verity+encrypted+signed:usr=verity:home=encrypted`).
  `strict` refuses LUKS / LVM / verity partitions upfront via
  `lsblk` FSTYPE probe. Full-form tokens are parsed and stored on
  the `Policy.PerPartition` map, reserved for future LUKS-aware
  slinit versions.

### Notes

Pragmatic implementation: rather than porting systemd's ~5kloc
`libblkid` + LUKS + LVM stack, `pkg/dissect` shells out to
util-linux (`losetup`, `mount`, `lsblk`) — universally available on
Linux. Trade-off: no native handling of encrypted / verity / LVM
partitions. The 95% common case (raw + GPT/MBR partitioned images
with ext4/xfs/vfat filesystems) works fully.

Detach always runs via `defer` — even on error paths — so a broken
image never leaks a loop device.

### Coverage summary — the 4-sprint parity arc

- v2.1.9 (Sprint 1, 2 flags): `--force` + `--synchronize-on-exit`
- v2.1.10 (Sprint 2, 3 flags): `--flush` + `--relinquish-var` +
  `--smart-relinquish-var` via a UNIX DGRAM control socket
- v2.1.11 (Sprint 3, 2 flags): `--namespace` + `--list-namespaces`
- v2.1.12 (Sprint 4, 2 flags): `--image` + `--image-policy`

Total from v2.1.8: 58/65 → 65/65. Every flag accepted; five carry
slinit-specific semantics (documented in --help):
- `--force`: always-overwrite for `--setup-keys`.
- `--synchronize-on-exit`: always-on (sinks fsync on Close).
- `--sync`: SIGUSR1 to journald PID (systemd uses dbus).
- `--merge`: no-op on single-source setups.
- `--pager-end`: no-op (no pager wired).

## [2.1.11] — 2026-08-08

Sprint 3 of the systemd journalctl parity follow-up: journal
namespaces. Coverage 61/65 → **63/65 (~97%)**.

### Added

- `--namespace=NS` — filter events by the new `Event.Namespace`
  field (systemd `LogNamespace=` equivalent). Uses the same
  server-side push-down + client-side re-filter pattern the rest
  of the Group A filters use; small `-n` limits stay correct.
- `--list-namespaces` — enumerate namespaces detected via
  `/var/log/slinit-journal.*` and `/run/slinit-journal.*`
  directories. The default (unnamed) namespace is implicit and
  not listed.
- `slinit-journald --namespace=NS` — when set, any default path
  flag still at its compiled-in value gets a `.NS` suffix so two
  daemons with different namespaces never fight over the same
  files. Explicit path overrides always win. `guardedSink.namespace`
  tags incoming events so downstream storage + queries can filter
  uniformly.

### Wire changes

- `journal.Event` gains `Namespace string` (zero-value = default
  namespace).
- `control.JournalQueryRequest`, `journal.QueryFilter`,
  `QueryFilter.isEmpty`, and `Match` all gain the field.
  `wireLimitFor` bypasses server `-n` when the new filter is set.

### Notes

Services still emit through slinit's default event bus + ring
buffer without a namespace tag. Namespaces are a journald-side
concept — the operator wants isolation on the storage side, not
on slinit's in-memory ring. Adding `log-namespace =` as a
per-service config directive is a natural follow-up but not
shipped here to keep this cut focused on the client surface.

Remaining 2 systemd flags need substantial infrastructure and land
in Sprint 4:
- `--image` / `--image-policy` — disk dissection library port
  (LUKS + LVM + GPT + FS mounting via loop devices).

## [2.1.10] — 2026-08-08

Sprint 2 of the systemd journalctl parity follow-up: three flags
for volatile ⇄ persistent switching operators need before umount
/var. Coverage 58/65 → **61/65 (~94%)**.

### Added

- `--flush` — asks slinit-journald to migrate any journal files
  from the volatile fallback dir (typically `/run/slinit-journal`)
  to the persistent primary (typically `/var/log/slinit-journal`)
  and switch the active sink over. No-op when the daemon is already
  writing to the primary.
- `--relinquish-var` — closes the persistent sink and reopens at
  the volatile fallback. Call before umount /var so nothing pins
  the persistent filesystem.
- `--smart-relinquish-var` — probe `/proc/self/mountinfo` for a
  `/var` mount line first; only relinquish if `/var` is on a
  distinct filesystem. On single-fs systems this becomes a
  documented no-op.

### Wire changes

- **pkg/journald/flush.go** (new) — `Migrate(src, dst)` moves the
  journal artefact set with a same-fs Rename fast path + cross-fs
  copy+remove fallback. `ProbeWritable(dir)` MkdirAll + write-then-
  remove probe.
- **cmd/slinit-journald** — `guardedSink` wraps the active sink
  with a mutex + factory closure that knows how to reopen at any
  directory; `FlushVolatile` / `RelinquishVar` swap the inner sink
  under the lock so the Receiver's Handle loop never races the
  swap. `--admin-socket` flag (default `/run/slinit-journald.ctl`)
  plus a `runAdminSocket` goroutine that reads
  `flush` / `relinquish-var` / `smart-relinquish` datagrams and
  dispatches to the guarded sink.
- **cmd/slinit-journalctl** — the three flags dial the admin socket
  and send a single command word (fire-and-forget, same semantics
  as SIGUSR1 / SIGUSR2 but doesn't hit Go's os/signal SIGRTMIN
  delivery bug that made the original signal-based design fail).

### Notes

The three flags were originally planned as SIGRTMIN+0 / +1
handlers, but a live smoke on ceres showed Go's `signal.Notify`
doesn't deliver signals in the SIGRTMIN..SIGRTMAX range on Linux —
the process terminates with the default action even when Notify
was called for that signal. A minimal reproducer confirmed the
issue is Go-runtime, not our wiring. The DGRAM control socket
approach is both more robust and cleaner for future admin
extensions.

Remaining 4 systemd flags need substantial infrastructure and land
in Sprints 3-4:
- `--namespace` / `--list-namespaces` — journal namespace concept
  (Sprint 3).
- `--image` / `--image-policy` — disk dissection library port
  (Sprint 4).

## [2.1.9] — 2026-08-08

Sprint 1 of the follow-up systemd parity push. Two more flags at
minimal cost:

### Added

- `--force` — safety gate for `--setup-keys`. Previously we always
  overwrote an existing FSS key file, silently invalidating every
  TAG chain sealed with the old key. Now refuse without `--force`
  and print a hint that names the flag.
- `--synchronize-on-exit[=BOOL]` — accepted for parity. Slinit's
  sinks always `fsync` on `Close` (`FileSink.Close` /
  `BinarySink.Close`), so this is effectively always-on and there's
  nothing to configure. Documented as such in `--help`; kept
  parseable so scripts written for systemd don't fall over.

Coverage: 56/65 → **58/65 (~89%)**. Remaining 7 are:
- `--flush` / `--relinquish-var` / `--smart-relinquish-var` —
  volatile-persistent switching machinery.
- `--namespace` / `--list-namespaces` — journal namespace concept.
- `--image` / `--image-policy` — disk dissection library.

## [2.1.8] — 2026-08-08

Closes the systemd journalctl parity project. Nine additional flags
land across the remaining implementable groups; coverage climbs from
47/65 (v2.1.7) to **56/65 (~86%)**. The nine outstanding flags are
all systemd-specific concepts that don't map onto slinit's model
and stay unimplemented by design:

- `--image=PATH` / `--image-policy=POLICY` — need systemd's disk
  dissection library (LUKS + LVM + partitioning walk).
- `--namespace=NS` / `--list-namespaces` — slinit has one journal
  per socket, one daemon; no namespace concept.
- `--flush` / `--relinquish-var` / `--smart-relinquish-var` —
  volatile-to-persistent switching machinery that slinit's fallback
  sink doesn't need (writes straight to `/var/log/slinit-journal`
  or, if unwritable, degrades to tmpfs on startup — no runtime
  handoff).
- `--synchronize-on-exit` — libsystemd `sd_journal_close`
  configuration knob; N/A for CLI-only slinit-journalctl.
- `--force` — modifier for `--setup-keys`; slinit's `--setup-keys`
  already overwrites unconditionally (see the `SaveFSSKey` docstring
  on why one call is enough).

### Added — Group C (FSS operator surface, 3 flags)

- `--setup-keys` — mint a fresh FSS sealing key via
  `journalbin.NewFSSKey`, save to `--fss-key` path (default
  `/etc/slinit/journal-key`), print the base64 verification token
  for out-of-band sharing.
- `--verify-key=TOKEN` — inline verification token, alternative to
  the `--fss-key` file path (verifier host doesn't need a disk
  copy).
- `--interval=DUR` — epoch duration for `--setup-keys` (default 15m,
  matching systemd).

### Added — Group D (message catalog, 4 flags + new pkg/catalog)

New `pkg/catalog` implements a systemd-compatible catalog file
parser (`-- MESSAGE_ID` header + RFC 822 body). ID normalisation
strips dashes and lowercases; header keys title-case per RFC.
Compiled cache is gob-encoded to
`/var/lib/slinit/catalog/catalog.compiled` for O(1) `--dump` on
large catalogs.

- `-x` / `--catalog` — augment MESSAGE output with matching catalog
  body under the short-format line, indented two spaces.
- `--dump-catalog` — print every entry, sorted by ID.
- `--list-catalog` — print just the IDs, sorted.
- `--update-catalog` — rescan source dirs
  (`/usr/share/slinit-catalog`, `/usr/lib/slinit/catalog`,
  `/usr/lib/systemd/catalog` — with `--root` prefix), rebuild the
  cache.

### Added — Group E (invocation tracking, 2 flags + pkg/service emit)

`pkg/service` mints a 128-bit hex invocation ID
(`crypto/rand` → hex) at each `initiateStart`, stored on the
`ServiceRecord` and attached as `SLINIT_INVOCATION_ID` to every
journal event emitted during the invocation's lifecycle (Starting →
Started → Stopping → Stopped and any Failed variants).

- `--invocation=UUID` — filter events by exact
  `SLINIT_INVOCATION_ID` match. Wired through the wire filter (new
  `InvocationID` field on `QueryFilter` +
  `JournalQueryRequest`) with the same server-side push-down +
  client-fallback pattern Group A introduced.
- `--list-invocations` — requires `-u UNIT`; projects events to
  `(id, first_ts, last_ts)`, sorts by first-seen, prints one row
  per invocation. Under a daemon vintage that doesn't emit the
  field, a friendly no-invocations message points the operator at
  the emitter-side requirement.

### Wire changes

- `QueryFilter`, `JournalQueryRequest`, and `QueryFilter.isEmpty`
  gain `InvocationID`.
- Client-side `wireLimitFor` bypasses server `-n` when the new
  filter is populated (same rationale as the v2.1.7 fix).

## [2.1.7] — 2026-08-07

Patch release. Fixes a correctness regression in the v2.1.6 Group A
landing surfaced by live smoke on ceres.

### Fixed

- `journalctl`: `-t IDENT`, `-T IDENT`, and `-g PATTERN` returned an
  empty result set when combined with a small `-n` limit (e.g.
  `-t getty-tty1 -n 1` on a buffer known to contain the entry). Two
  causes, both closed in `68cafa1`:
  - `QueryFilter.isEmpty()` in `pkg/journal/buffer.go` didn't know
    about the Group A dimensions (`Identifiers`,
    `ExcludeIdentifiers`, `GrepPattern`), so a query with only
    those set took the server-side fast path — return the whole
    snapshot, trim to `Limit` — and dropped the matching events on
    the floor before the client could see them.
  - Even with the server-side fix in place, an older daemon
    vintage that predates Group A would still ignore the new JSON
    keys and apply its own `-n` trim first, reproducing the same
    symptom. The client now sends `Limit=0` to the daemon
    whenever any Group A filter is populated and applies `-n`
    locally after `clientSideFilter`, so filtering works against
    any daemon version at the cost of one extra pass over the
    returned event set.

## [2.1.6] — 2026-08-07

Systemd journalctl parity push. Slinit-journalctl started at 21 flags
against systemd's 65 (~32%); this cut brings us to 51/65 (~78%) in
two batched groups. Group A landed the client-side query + display
surface; Group B closed the maintenance ops that need daemon +
filesystem coordination. Remaining gap is Groups C (FSS, 3), D
(catalog, 4), E (invocation, 2) plus 9 systemd-specific concepts
that don't map onto slinit's model (image dissection, journal
namespaces, persistent/volatile switching).

### Added — Group A (25 flags, 950b15f)

Display modifiers: `--no-hostname`, `--utc`, `--truncate-newline`,
`--no-full`, `-l/--full`, `-a/--all`, `--no-tail`, `-e/--pager-end`,
`-q/--quiet`, `--output-fields=A,B,C`, `-m/--merge`.

Filtering: `-t/--identifier=I` (SYSLOG_IDENTIFIER include),
`-T/--exclude-identifier=I` (inverse), `--facility=NAME|N` (parsed +
warned — slinit's Event schema doesn't record facility yet),
`-g/--grep=REGEX` (RE2 on MESSAGE), `--case-sensitive[=BOOL]`
(overrides systemd's all-lowercase auto-heuristic), `--this-boot`
(alias for `--boot=0`), `-U/--user-unit=NAME` (user-scope + forces
`--user`).

Cursor / source: `--after-cursor=TOKEN` (strictly-after semantics;
`-c` becomes inclusive-at per systemd), `--cursor-file=FILE` (load +
atomic tmp+rename persist), `-D/--directory=DIR` (glob every
`*.jsonl` / `*.jsonl.gz` / `*.slj` under DIR), `--root=PATH`
(filesystem-root prefix for `--directory`, `--disk-usage` default).

Introspection (short-circuit — no event stream):
`-F/--field=NAME` (distinct values), `--fields` (list of known field
names), `--header` (metadata: file header for `--file`, buffer
summary otherwise), `--disk-usage` (bytes on disk).

Wire additions: `JournalQueryRequest` gains `Identifiers`,
`ExcludeIdentifiers`, `GrepPattern`, `GrepInsensitive` (all
`omitempty` — older daemons ignore cleanly). Client-side re-runs the
filter locally after receiving events, so `-t/-T/-g` work against
any daemon vintage — server-side pushdown is an optimization, not a
correctness dependency.

### Added — Group B (5 flags + PID file signalling, 5c63160)

Maintenance ops that need daemon coordination:

- `--sync` — force fsync of the active sink via SIGUSR1 to
  slinit-journald. Falls back to walking the journal dir + `fsync`
  per file when no daemon is running, so shutdown scripts on fresh
  systems don't hard-fail.
- `--rotate` — close current file, rename with nanosecond suffix,
  open a new one (SIGUSR2). Daemon-only — file-level rename would
  race live writes.
- `--vacuum-size=SIZE` / `--vacuum-files=N` / `--vacuum-time=TIME` —
  in-process `journald.Vacuum` with the current dated file excluded
  from deletion so a live daemon never sees its writer disappear.
  Works with or without a running daemon.
- `--pid-file=PATH` — override the default
  `/run/slinit-journald.pid` lookup path.

Wire additions:
- `journald.FileSink` / `BinarySink` gain public `Rotate()`;
  `BinarySink` gains public `Flush()` (`FileSink` already had one).
  Both extracted into a shared `rotateLocked` helper.
- `cmd/slinit-journald` writes `/run/slinit-journald.pid` at startup
  (removed on clean shutdown) and installs SIGUSR1/SIGUSR2 handlers
  via type assertion — `StdoutSink` and future sinks without
  Flush/Rotate methods remain valid without carrying no-ops.

Size / duration parsers accept systemd forms (`100M`, `2GiB`, `30d`,
`6M`, `1y`) alongside Go-native (`1h30m`, `250ms`).

Missing journal directory is a benign no-op for `--sync` and
`--vacuum-*` rather than a hard error.

### Fixed

- `--cursor` semantics now match systemd (inclusive-at); the previous
  strictly-after behavior moved to `--after-cursor` where it belongs.

## [2.1.5] — 2026-08-07

Follow-up to the v2.1.4 converter cut. Real-world validation on ceres
(46 void services under `/etc/sv/*`) showed `slinit-runit-convert`
needed operator hand-editing for the log/finish/check/down auxiliaries
and dropped `sv check DEP` on the floor. Close the gaps so every runit
sv dir round-trips through `slinit-check` cleanly with no manual
review pass. Before: 46 outputs, 25 failed lint. After: 46/46 clean.

### Fixed

- **`slinit-runit-convert`: 1:1 conversion, no manual review needed.**
  - `sv check DEP` in run script now auto-emits `waits-for: DEP`
    (previously a NOTE with "safer to review" hedge, and — before the
    intra-session /bin/sh wrap fix — a silently-dropped runtime
    dependency that let elogind start before dbus was ready).
  - `./finish` auto-wires as `finish-command = /bin/sh <path>`.
    slinit's `execFinishCommand` appends exitCode + signalNum after
    the configured argv, so the wrapped script receives runit-
    compatible `$1` / `$2`.
  - `./check` auto-wires as `ready-check-command = /bin/sh <path>`.
  - `./down` file → `manual = yes`.
  - `./log/run` recursively converts into a `<name>-log` companion
    service with `consumer-of = <name>`; primary gains
    `log-type = pipe` so slinit's consumer-attach validator accepts
    the pairing. Log companion inherits the same aux-file semantics
    (finish/check/conf on the log/ subdir all handled).
  - Default `working-dir = <svdir>` matches `runsv`'s pre-exec chdir
    — required for agetty finish's `${PWD##*-}` idiom and for
    wrapped run scripts that source `./conf` relatively.
  - `env-file` only emitted when the file actually exists on disk.
    void guards `. ./conf` with `[ -r conf ]`, so a missing conf is
    legal at runtime; slinit's env-file directive is unconditional
    and would warn under `slinit-check` on the same input.
  - Extracted bare commands now go through `exec.LookPath`, so
    `chpst -u nobody nanoklogd` becomes
    `command = /usr/bin/nanoklogd`. slinit's execve path does no
    PATH search, so a bare name would ENOENT at start.
  - Regression tests cover aux-file detection, log companion +
    `log-type = pipe` pairing, env-file existence gating, PATH
    resolution, and `sv check` → `waits-for` extraction.
  - Landed as `d7e12eb`.

## [2.1.3]/[2.1.4] — 2026-08-06

Migration acceleration cut. Three new converters land under `cmd/`
so operators can port existing service files onto slinit without
hand-editing everything. All three follow the same pattern: parse
the source format's grammar, extract into `slinitConfig`, emit a
dinit-compatible service file, WARN on anything without a 1:1
mapping so review is auditable.

### Added

- **`slinit-runit-convert`** — reads a runit service directory
  (`/etc/sv/<name>/`) and emits a slinit service file. Handles
  the void-linux convention (sourced `conf` file) and all 25
  chpst flags. Simple `run` scripts get their daemon extracted
  directly (`exec chpst -u nobody daemon` → `run-as = nobody`,
  `command = daemon`); anything with shell metachars, setup
  logic, or complex substitution falls back to
  `command = /bin/sh <sv-dir>/run` so the original stays
  authoritative. `finish`, `conf`, `down`, `log/run`, `check`,
  `control/*` all auto-detected with appropriate WARN/NOTE.
  `--enable-map` scans `/var/service/<name>` symlinks and prints
  suggested `slinitctl enable` commands. Validated against real
  void `run` scripts (3proxy, FreeRADIUS, cronie,
  GCP-Guest-Initialization).

- **`slinit-openrc-convert`** — reads an OpenRC `init.d` script
  and emits a slinit service file. Two paths: (1) variable-only
  scripts (`command=`, `pidfile=`, `depend()`, no custom
  `start()`/`stop()`) get a self-contained slinit file with no
  runtime openrc-run dependency — 5/63 scripts in the OpenRC
  tree fit this shape. (2) Scripts with custom shell functions
  (58/63, the common case) get wrapped as
  `command = /usr/sbin/openrc-run <script> start`, preserving
  every ebegin/einfo/start-stop-daemon call. `--wrapper=` swaps
  the invocation for slinit-openrc-shim variants.
  `depend()` verbs map: `need` → `depends-on:`, `use`/`after` →
  `waits-for:`; `before` warns (invert on the target),
  `provide` and `keyword` note the semantic gap. Auto-detects
  `/etc/conf.d/<name>` as env-file. `--enable-map` scans
  `/etc/runlevels/*/<name>`.

- **`slinit-systemd-convert`** — reads a `.service` unit and
  emits a slinit service file. Section-aware INI parser handles
  `\`-line-continuation. About 40 [Unit] + [Service] + [Install]
  directives mapped, everything else warned so the operator sees
  what's unrepresented. Type= maps as
  simple/exec→process, forking→bgprocess, oneshot→scripted,
  notify/notify-reload→process (with a note about notify-fd).
  ExecStart prefix chars (`-+!:@`) stripped with a NOTE per
  prefix; multiple ExecStartPre/Post lines warn (slinit takes
  one). Restart= collapses systemd's 5 values into slinit's 3
  (no/yes/on-failure) with ambiguous cases warned.
  User+Group merge into `run-as = user:group`. Hardening
  directives (Private*, Protect*, Restrict*, SystemCall*)
  produce NOTEs naming the equivalent slinit directive so the
  operator can add them by hand. Dep names normalise: strips
  `.service`, `.target`, `.socket`, `.path`, `.mount`, `.timer`,
  `.swap`, `.device` so slinit sees bare names. Rejects timer /
  socket / path / mount / target units at the guard — those need
  slinit-native equivalents, not mechanical translation.
  Template units (`@` in the name) also rejected — instantiate
  first.

All three tools:
  * Are single-file cmds (~350–500 LOC each) plus table-driven
    tests (5–10 test funcs, 30–80 assertions each);
  * Share a `--dry-run` / `--verbose` / `--output-dir=DIR` flag
    surface for muscle-memory consistency (runit and openrc add
    `--enable-map` for their respective enable markers);
  * Emit a `# Converted from <path>` provenance comment at the
    top of every output so downstream review has a clear source.

## [2.1.2] — 2026-08-04

Recovery + boot refactor: brings slinit's kernel-cmdline surface,
rescue/emergency semantics, and boot-timing tooling to systemd-analyze
parity (four of five subcommands, per-svc self-time annotated) while
keeping slinit's unique interactive UX (Ctrl-B live debugger, boxed
rescue menus, boot-collapse dialog). Ten features shipped across six
planned phases + a dozen follow-up UX fixes from live QEMU testing.

### Added

- **`pkg/bootmode` — structured kernel-cmdline boot-mode parser**
  (Phase 1). Centralises what were scattered `kcmdlineHasFlag` calls
  in `cmd/slinit/main.go` into a single `bootmode.Options` struct
  with typed fields for the full slinit + systemd operator surface:
  `Mode` (Normal / Emergency / Rescue), `DebugShell`, `ConfirmSpawn`,
  `CrashShell`, `LogLevel`, and legacy `Debug`. Recognized tokens:

  - Bare: `single`, `s`, `1` → Rescue (sysvinit runlevel 1 compat);
    `emergency` → Emergency; `rescue` → Rescue;
    `slinit.emergency`, `slinit.rescue`, `slinit.debug-shell`,
    `slinit.confirm-spawn`, `slinit.crash-shell`, `slinit.debug`.
  - Key=value: `slinit.log-level=<lvl>`.

  Last-mode-wins on conflicts (`emergency rescue` → Rescue), matching
  systemd precedence. KEY=VALUE forms of bare-token selectors are
  ignored so `single=1` cannot accidentally trip Rescue. 34-case
  test table exercises the full grammar.

- **Emergency vs Rescue split** (Phase 2, systemd rescue.target /
  emergency.target parity). Rescue runs `mount -a` first so
  `/etc/fstab` is honoured (operator has `/home`, `/var`, `/tmp`
  before the sulogin). Emergency stays filesystem-agnostic so it
  works even when fstab is broken or a critical mount hangs. New
  `mountLocalFsBestEffort`: 30s context timeout guards a hanging
  NFS/iSCSI mount, best-effort semantics keep the shell reachable
  regardless of exit, silent-skip when `mount(8)` is absent.

- **Persistent debug shell on /dev/tty9** (Phase 3, systemd
  `debug-shell.service` parity). Enabled by `slinit.debug-shell`
  on the kernel cmdline. An always-on root shell on a dedicated VT
  that never competes with getty on `/dev/console`. Solves the
  post-boot debug-access problem architecturally — previously
  planned via SIGUSR1 + `slinitctl debug` (Phase 2 of the old
  debugger TODO), which needed pty interposition or a getty shim.
  Respawn loop with getty-style crash-loop guard.

- **`slinit.confirm-spawn`** (Phase 5, systemd `confirm_spawn`
  parity). Kernel cmdline installs a `ServiceSet.OnConfirmSpawn`
  hook that prompts `start service X? [Y/n]` on `/dev/console`
  before every service activation. Gated at `ServiceRecord.callBringUp`
  (the single call site every service type flows through — not just
  ProcessService's `startProcess`) so InternalService,
  TriggeredService, BGProcessService, and ScriptedService all
  prompt too. Cbreak mode: one keypress dispatches (no Enter).
  Mutually exclusive with the boot debugger — both need exclusive
  read on `/dev/console`.

- **`slinit.crash-shell`** (Phase 5, systemd `crash_shell` parity).
  Drops into sulogin on `/dev/console` when PID 1 panics, BEFORE
  the existing kill-all + emergency-reboot path fires. Best-effort:
  no sulogin found or `/dev/console` un-openable falls through to
  the normal emergency reboot. New package-level
  `pkg/shutdown.CrashPauseFn` wired to `serviceSet.SetCrashPause`
  freezes the state machine (gated at both `callBringUp` and
  `startProcess` to catch the smooth-recovery path too) so a
  restart=yes tty svc cannot respawn its shell while sulogin holds
  the tty. Existing tty owners get `SIGKILL` before the reopen —
  `SIGHUP` was tried first but bash on Alpine (through some
  interaction with Go runtime signal masking) refused to die.
  Goroutine panics inside slinit (event loop, control server,
  rescue-shell, debug-shell respawn) each wrap themselves with
  `defer shutdown.CrashRecovery` — a bare goroutine panic in Go
  crashes the whole process, main's own defer never sees it.

- **`slinitctl analyze` subcommand dispatcher** — extends the
  historical `slinitctl boot-time` (still an alias) with
  systemd-analyze-style sub-commands:

  - `analyze time` / `blame` — the existing kernel+userspace
    summary + per-svc blame output (backwards-compatible default).
  - `analyze critical-chain [SVC]` — walks the dep graph from the
    boot service backwards (memoized DFS), showing the longest
    chain with per-node inclusive duration + self time. Self-time
    is `parent_dur - max_child_dur`, the operator's answer to
    "who actually did work?" vs "who waited?". Live demo boot
    surfaces `chain-a` as the real bottleneck (+2.079s self out
    of 2.112s inclusive).
  - `analyze dot` — reuses existing `cmdGraph` (Graphviz DOT).
  - `analyze plot` — stub with a helpful error message. SVG
    timeline layout needs per-svc start timestamps but the
    BootTime protocol only exposes StartupNs durations; extending
    the protocol is a follow-up.

  New helper `fetchDepGraph` replays cmdGraph's list + FindService
  + QueryDependencies rounds and returns an adjacency map for
  programmatic walking. `slinitctl boot-time` untouched.

- **Test hook for crash-shell validation** (`-tags paniconce` build).
  New `cmd/slinit/panictest_on.go` (active only with the tag) arms
  a goroutine that panics after N seconds when
  `slinit.panic-after=N` is on the kernel cmdline. Never compiled
  into production slpkgs builds; the demo `build.sh` sets the tag
  so `./demo/run.sh --panic-after=5 --crash-shell` validates the
  panic → crash-shell → sulogin → emergency-reboot end-to-end.

- **Demo bootmode selector flags in `demo/run.sh`**: `--rescue`,
  `--emergency`, `--confirm-spawn`, `--crash-shell`, `--debug-shell`,
  `--debug`, `--log-level=X`, `--panic-after=N`. Composable; base
  cmdline unchanged so bare `./run.sh` behaves as before.
  `demo/build.sh` also picks up three binaries that had shipped
  in the slpkgs template but were missing from the demo initramfs:
  `slinit-logouthookd`, `slinit-sysusers`, `slinit-tmpfiles`.

### Changed

- **Rescue / emergency now keep the control socket + event loop
  alive** (systemd rescue.target parity). The initial cut bypassed
  slinit's infrastructure entirely — control socket unopened, event
  loop never started — so `slinitctl` commands from inside the
  rescue shell failed with "no such file or directory". Refactored:
  the rescue-mode gate short-circuits boot-services load + debugger
  + confirm-spawn (all irrelevant to a bare-shell boot) but still
  runs through `ctrlServer.Start` and `loop.Run`. Rescue shell is
  spawned in a goroutine that, on exit, calls
  `loop.InitiateShutdown(reboot)`. `slinitctl shutdown` from inside
  the shell now routes through the same shutdown path a normal boot
  uses.

  `pkg/eventloop.initiateShutdown` gained an empty-set fast path:
  after `StopAllServices` returns, if `CountActiveServices() == 0`
  the loop pokes `forceExitCh` immediately instead of waiting for
  the 90s emergency timer. Live QEMU: `slinitctl shutdown` from
  rescue now reboots in ~19s vs the ~107s the old timer-wait took.

- **Recovery menu rendering unified through shared box primitives**
  (Phase 6). `pkg/recovery/menu.go` now exposes `writeBoxHeader /
  writeBoxBlank / writeBoxLine / writeBoxFooter` plus the
  `menuBoxBar` constant; `Present`, `PresentCollapse`, and
  `Debugger` all render through them so box style (width, bar
  character, prompt) lands in one place. `renderServiceBlock` and
  `renderErrorBlock` in the debugger use the new primitives too.
  Behavioural output identical.

- **Boot debugger menu — five UX fixes from live QEMU testing:**

  1. `Logger.PauseBootConsole` / `ResumeBootConsole` silence the
     compact `[ OK ] name` renderer while the debugger menu is
     open, so services finishing in parallel don't shatter the
     boxed layout.
  2. Countdown-line verb is now caller-configurable — was hardcoded
     "Auto-reboot" but the debugger footer says "Auto-continue",
     the two contradicted each other.
  3. Countdown redraw switched from `time.Ticker` (which fired
     once then stopped on the demo serial console — never
     root-caused) to `time.After` per iteration; visibly ticks
     down every second now.
  4. `Debugger.Stop` waits on `menuMu` before touching the tty so
     boot completing in the background doesn't rip the menu out
     from under an operator mid-interaction.
  5. `clearPrompt` closure wipes the countdown line on every read
     return so downstream `[ OK ] tty` / dispatch logs land on a
     clean row, not stamped over `Auto-continue in Xs …`.

- **`runRescueShell` label + signal-aware exit handling.** The
  helper hardcoded a `slinit.rescue:` prefix even when called from
  Emergency mode; now takes a `label` parameter that main passes
  as `bootmode=<mode>`. SIGTERM/SIGKILL/SIGHUP exits (how
  `slinitctl shutdown` / `poweroff` from inside the shell reach us)
  downgrade from ERROR to Info — the shell being signaled during
  shutdown is normal, not an error.

- **`slinit.log-level=<lvl>` now actually applied.** The Phase 1
  parser captured the field but nothing wired it into
  `logger.SetLevel`. Fixed. Debug still wins on precedence
  (comprehensive: verbose + boot console off); LogLevel is the
  finer knob (level threshold only, boot console preserved).

- **Demo fstab uses `noauto` on `/dev/vda`/`/dev/vdb`** so
  `mount -a` from Rescue mode exits cleanly when the demo VM is
  launched without `-drive` (the default). `nofail` was tried
  first but Alpine's busybox `mount(8)` doesn't honour it
  (systemd/util-linux only); `noauto` is universal.

### Removed

- **`cmd/slinit-analyze`** — briefly landed as a standalone binary,
  then deleted the same session after a live QEMU comparison
  showed it duplicated the existing `slinitctl boot-time` (and
  `slinitctl analyze` alias) with a strictly inferior metric
  (cumulative delta from boot start vs the existing per-svc
  activation duration). The `slinitctl analyze` subcommand
  dispatcher added under **Added** above delivers the same
  systemd-analyze surface without a redundant binary.
## [2.1.1] — 2026-08-03

Point release focused on the boot-time operator UX. Third boot-failure
menu (live debugger on Ctrl-B) lands and rounds out the trio started
in [2.1.0]. Two follow-up fixes surfaced from live QEMU testing:

- **Boot debugger detach moved before console-owning service exec.**
  The initial cut stopped the debugger from `boot` EventStarted, which
  ran *after* `bash --login` had already opened `/dev/console` and
  captured slinit's raw termios as its "original" — so echo worked for
  the first command and then vanished. `ServiceSet.OnConsoleAcquire`
  now fires from `ProcessService.BringUp` right before `StartProcess`
  when `params.OnConsole` is true, giving the debugger a chance to
  release termios before the child inherits the fd. Reader loop also
  switched from a blocking `bufio.ReadByte` to `unix.Poll` with a
  200ms timeout because Linux does not unblock a pending tty read on
  `Close()` — the previous `Stop` hung waiting for a keystroke.
  Restore-termios in `Stop` re-opens `/dev/console` for the ioctl
  since the reader fd is closed by that point (per-tty state, not
  per-fd).

- **Force-fail filters aggregate services out of its target set.**
  The `[f]` action force-fails `snap.InProgress[0]`. Aggregate services
  (`boot`, `all-services` — no command, just dep bundles) show as
  STARTING until the whole tree resolves; if `[f]` hit one of those
  the cascade would take the whole dep graph down and trigger
  `BOOT COLLAPSE` — the opposite of what an operator hitting force-fail
  on a stuck child wants. Split by PID in main's `StatusFn`: process
  svcs go to In-progress (targetable), aggregates go to Waiting on deps
  (visible but not targetable). Verified end-to-end in QEMU: `[f]` on
  a stuck child no longer nukes the tree.

### Added

- **Interactive rescue menu on fatal boot failure** (`pkg/recovery`).
  When PID 1 fails to load any boot service (typo in a service file,
  missing dependency, unreadable /etc/slinit.d), the previous
  behaviour was `sleep 10 && reboot` — a reboot-loop trap that hid
  the diagnosis and gave no in-console path to fix the config
  without an install USB. Now: print a boxed menu on /dev/console
  with the collected load errors, wait up to 60s for operator
  input, then execute one of:
  - `r` — reboot now
  - `p` — power off
  - `s` (or Ctrl-B) — drop to shell (sulogin first, then /bin/sh);
    on shell exit, the menu re-appears so the operator can fix a
    typo and press `c` to retry without a real reboot
  - `c` (or Ctrl-D) — retry loading boot services from scratch
  - no input → auto-reboot after timeout (headless-safety net)

  The Ctrl-B / Ctrl-D shortcuts align with muscle-memory from
  common boot debuggers. Truncates over-long error lines so the
  menu box stays visually intact on 80-col serial consoles.
  Bypasses cleanly when `/dev/console` isn't openable (truly
  headless with no console → straight to auto-reboot).

- **Post-boot-collapse rescue menu unified with `pkg/recovery`**
  (`recovery.PresentCollapse`). The old `confirmRestartBoot` prompt
  fired from `cmd/slinit/main.go` when all services stopped without
  an explicit shutdown was a plain "Choose: (r)eboot, r(e)covery,
  re(s)tart boot sequence, (p)ower off?" line with no timeout, no
  Ctrl-B/Ctrl-D shortcuts, and no stale-input flush. Replaced with a
  boxed menu that reuses the same cbreak + tcflush + single-keypress
  + 60s auto-reboot machinery as the load-fail rescue menu:
  - `r` — reboot now
  - `p` — power off
  - `s` (or Ctrl-D) — restart boot sequence (retry all boot
    services; Ctrl-D matches "continue booting" muscle memory)
  - `e` (or Ctrl-B) — start `recovery` service (Ctrl-B matches
    "escape hatch" muscle memory)
  - no input → auto-reboot after 60s (headless-safety net; previously
    would block forever on `f.Read` waiting for a key)

  Same visual language as the load-fail menu so the two boot-failure
  prompts feel like siblings, and the tcflush guarantees stray input
  buffered at collapse time (kernel messages on serial, operator's
  Enter-presses, QEMU chatter) can't auto-dismiss the menu before
  the operator sees it.

- **Interactive boot debugger** (`recovery.Debugger`). A raw-mode
  reader on `/dev/console` that pops a live-status menu on Ctrl-B
  during boot. Third sibling of the two boot-failure menus, sharing
  the same visual language and single-keypress + Ctrl-B/Ctrl-D
  conventions. Wired in `cmd/slinit/main.go` right before the boot
  service loop; auto-detaches when the boot service reaches STARTED
  (login prompts are up → getty owns `/dev/console` → further reads
  from us would compete with login input). Menu content:
  - Live snapshot: in-progress services with PIDs, and any waiting
    ones — recomputed each time the menu opens
  - `[c]` / Ctrl-D — continue (dismiss, resume listening)
  - `[s]` / Ctrl-B — drop to shell (canonical mode restored around
    the fork; re-arms raw on shell exit, then re-presents the menu)
  - `[f]` — force-fail the first in-progress service (invokes
    `ServiceSet.ForceStopService`; useful for skipping a stuck dep
    without a full reboot)
  - `[r]` — reboot / `[p]` — poweroff
  - Auto-continue after 60s (menu doesn't strand a headless system)

  Honest scope: the debugger does NOT freeze slinit's event loop —
  that would deadlock the watchdog feeder + control-socket accept +
  signal handling. What it does is present a LIVE-STATUS view; the
  state machine keeps running underneath while the menu is open.
  Force-fail is the only action that mutates state.

  Phase 1 scope is boot-time (physical Ctrl-B on `/dev/console` up
  to getty-start). Post-boot access via `slinitctl debug` + SIGUSR1
  is a Phase 2 follow-up — physical Ctrl-B post-boot would require
  pty interposition (~800 LOC) or a getty-shim binary and risks
  breaking the login flow, so the signal-based path is the cleaner
  answer for "listens always" semantics after boot.

## [2.1.0] — 2026-08-01

Second release under the v2.x line. Themes of this cut:

- **Full journal pipeline.** slinit ships an operator-grade journal
  subsystem alongside the existing per-service logfile/catlog
  surface. Coexisting formats via `slinit-journald --format=`:
  Phase C JSONL text (debuggable, greppable, `zcat | jq`-friendly)
  and Phase B binary (structurally isomorphic to systemd-journald
  with 7 object types, jenkins lookup3 hashing, entry-array time
  index, FSS sealing via HKDF-SHA256 + HMAC-SHA256). New
  `slinit-journalctl` CLI covers the operator daily workflow
  (short/short-iso/cat/json/verbose/export formatters, `-u`, `-p`,
  `--since/--until`, `-r`, `-f`, `-k`, `--list-boots`, `-b/--boot`,
  `-c/--cursor`, `--show-cursor`, `--file`, `--verify`), reads both
  formats via magic-sniff, follows via CmdJournalSubscribe.
  Rotation (128 MiB / 24h), vacuum (100 files / 4 GiB / 30 days),
  gzip-on-rotate for JSONL, volatile /run fallback when /var is
  unwritable. Backlog replay at daemon start so events emitted
  before `journal-demo` binds still land on disk. Migrator
  (`slinit-journal-migrate`) converts JSONL history into the
  binary format. `sd_journal`-semantic Go API (`pkg/journalbin/sd`
  — 15 methods, no cgo, no libsystemd link). Demo VM ships
  everything wired with FSS key minted at initramfs-build time.

- **100% dinit-parity closure.** Deep audit against dinit
  `2b25539` confirmed protocol opcodes 0..30, all 22 dinitctl
  subcommands, every `dinit-service.5` directive, `@meta` +
  `@include*` all match. Five silent-surprise gaps in the env-var
  and bootstrap-path layer were closed: `DINIT_SERVICE`,
  `DINIT_CS_FD`, `DINIT_SOCKET_PATH` alias, auto-load
  `/etc/slinit/environment` (with `/etc/dinit/environment`
  fallback), user-mode `$XDG_CONFIG_HOME` + `$HOME/.config` dedup.
  Two new V7 opcodes for race-free wait-for-stop:
  `CmdRmDepV7 = 30` (dinit-compat, mirrors dinit
  `REM_DEP_V7`) and `CmdDisableServiceV7 = 62` (slinit-native
  atomic disable). `slinitctl disable --dinit-compat` speaks the
  A-wire path (CmdRmDepV7 + client-side symlink cleanup via new
  `CmdQueryServiceLoadDir = 63`) for interop with real dinit
  daemons.

- **Self-introspection: `slinit-supports` CLI + `doc/features.md`.**
  Distinctive — neither systemd nor dinit ship an equivalent.
  Answers "does slinit support X?" for X = directive / opcode /
  option, and where the feature originated (dinit / systemd /
  runit / s6 / OpenRC / Upstart / slinit-native). Hybrid design:
  the canonical list is auto-discovered from `pkg/config/parser.go`
  and `pkg/control/protocol.go` via `go/ast`, so drift between
  "docs claim" and "code accepts" is structurally impossible.
  Provenance annotations hand-curated in `pkg/features/provenance.go`.
  CI test fails on orphans (annotated names removed from code),
  warn-only on unannotated (accumulation acceptable — enrichment
  is incremental). `slinit-supports NAME` / `--list-{directives,
  opcodes,options,all}` / `--group-by=source|category|kind` /
  `--format=text|json|markdown`. `doc/features.md` is the
  regenerable canonical feature reference committed under source.

- **Journal UX polish.** `SLINIT_TARGET_PID` field so short-format
  renderers display the SUBJECT service's PID in `unit[PID]:`
  brackets instead of slinit's own PID=1 (the emitter). No
  bracket at all for internal services / already-exited scripted
  services rather than the misleading `[1]`. Kernel events
  correctly show `kernel:` (not `unknown[1]:`) with no user-space
  identity leak. `journalctl` symlink to `slinit-journalctl` in
  the demo for muscle-memory. `-b` systemd shortcut for `--boot`
  (accepts `0`, hex ID, deferred `-N` relative). Priority keyword
  auto-recognition — `INFO:` / `ERROR:` / `WARN:` prefixes map to
  syslog severities without requiring RFC 5424 `<N>` framing.

- **Shutdown console: getty prompt no longer collides with the
  first [STOPPD] line.** Cursor-reset + clear-line + newline
  sequence on the transition into shutdown mode.

Zero behavioural breakage from v2.0.0; the bump reflects the
substantial new feature surface (journal pipeline + self-introspection)
rather than any incompatibility. Everything under [2.0.0]'s known
limitations still holds.

### Added

- **`SLINIT_TARGET_PID` for short-format `unit[PID]:` display.**
  State-transition events are emitted by slinit itself (PID 1) but
  the operator wants `system-init[478]: STARTED` — the bracket
  should show the SUBJECT service's PID, not the emitter's.
  `emitJournalStateEvent` now stashes the target service's PID via
  ServiceSet lookup; `emitJournalLogLine` stashes it via a new
  `GetPID` callback on `LogRotatorConfig` (wired from ProcessService).
  slinit-journalctl short/short-iso renderers prefer the target PID
  when present, falling back to `_PID` (the emitter) otherwise.
  Internal services (system-init, boot, all-services) and pre-start
  events with PID ≤ 0 skip the field so no misleading `[0]` /
  `[-1]` brackets. Kernel events (Transport=kernel) untouched.

- **Slinit-native disable atomic + dinit-compat wire:
  `CmdDisableServiceV7 = 62` + `CmdQueryServiceLoadDir = 63` +
  `slinitctl disable --dinit-compat` flag.** Two wires on the
  server for slinit's disable — the slinit-native atomic path
  (`CmdDisableServiceV7`, single round-trip: rm-dep +
  waits-for.d symlink cleanup + StopService + inline status) and
  the dinit-compat path (`CmdRmDepV7` from the prior commit + a
  new `CmdQueryServiceLoadDir` opcode so clients can locate the
  per-service load directory to remove waits-for.d/target
  symlinks client-side). `slinitctl disable` defaults to the
  atomic slinit path (V7 when peer ≥ 7, plain otherwise); the
  new `--dinit-compat` flag switches to the client-side symlink
  cleanup flow, wire-compatible with real dinit daemons that
  don't know slinit's atomic opcode. Falls back to `boot` as the
  "from" service when `--from` isn't given (matches slinit's
  server-side default). Remote-friendly: the atomic path needs no
  filesystem access at the client; the dinit-compat path warns
  and continues when the symlink can't be reached (runtime
  removal already succeeded).

- **`slinit-supports` — self-introspection CLI + `doc/features.md`.**
  Answers "does slinit accept X?" for X = directive, opcode, or
  option — and where the feature originated (dinit / systemd / runit
  / s6 / OpenRC / Upstart / slinit-native). Hybrid design: the
  canonical list is auto-discovered from source via `go/ast` (walks
  `applySetting`'s switch dispatcher in `pkg/config/parser.go` and
  the `Cmd*` const block in `pkg/control/protocol.go`), so drift
  between "docs claim we support this" and "code actually accepts
  this" is structurally impossible. Provenance annotations
  (source/category/notes) hand-curated in `pkg/features/provenance.go`;
  a CI test fails on orphans (annotated names removed from code
  without cleanup). Unannotated discovered names get TODO
  placeholders — enrichment is incremental. Commands:
  `slinit-supports NAME` (yes/no + provenance), `--list-directives`
  / `--list-opcodes` / `--list-options` / `--list-all` (enumerate,
  optionally `--group-by=source|category|kind`), `--format=text|
  json|markdown`. `doc/features.md` is the markdown output committed
  under source control — regenerate with
  `slinit-supports --format=markdown --list-all --group-by=source
  > doc/features.md`. Distinctive: neither systemd nor dinit ships
  an equivalent self-introspection tool.

- **Full dinit-parity sweep: env-var + bootstrap-path gaps closed.**
  A deep audit of dinit's protocol, dinitctl subcommands, service
  directives, and bootstrap surface (against dinit 2b25539) surfaced
  five silent-surprise gaps for operators porting a dinit setup —
  all in the environment/env-file bootstrap layer, not opcodes or
  config grammar (which stayed at 100% parity). Fixed here as a
  single sweep so the audit's punch-list closes cleanly:
  - `DINIT_SERVICE` env var now exported alongside `DINIT_SERVICENAME`
    under `load-options: export-service-name`. Ported scripts using
    `case "$DINIT_SERVICE" in …` work unchanged.
  - `DINIT_CS_FD` exported alongside `SLINIT_CS_FD` under
    `options: pass-cs-fd`, so a dinit-native child inheriting the
    control-socket fd finds it under the documented name.
  - `slinitctl` honours `DINIT_SOCKET_PATH` (and `SLINIT_SOCKET_PATH`
    as native alias) as a pre-mode fallback when `--socket-path` is
    absent. DINIT_ wins on collision to match dinit's behaviour
    exactly.
  - slinit auto-loads `/etc/slinit/environment` (and
    `/etc/dinit/environment` as second-choice fallback) when
    `--env-file` isn't given. Missing-file is silently skipped;
    explicit `--env-file` keeps the existing loud-error semantics.
  - User-mode service-dir search list now includes BOTH
    `$XDG_CONFIG_HOME/slinit.d` AND `$HOME/.config/slinit.d` when
    they differ, deduped when identical. Users with
    non-default XDG_CONFIG_HOME no longer lose their `~/.config`
    overrides.

- **Dinit upstream sync: `CmdRmDepV7 = 30`** (matches dinit
  `2b25539`). Server-side handler mirrors the ENABLE_SERVICE_V7
  wire — reply is `[RplyServiceStatus][dep_exists(1B)][status_v6(22B)]`
  instead of a bare RplyACK — so a client learns the target's
  post-removal state on the same round-trip. `slinitctl rm-dep`
  uses V7 automatically when the peer advertises CPVersion ≥ 7,
  falling back to the plain CmdRmDep + ACK path on older daemons
  so mixed-version pairs keep working. Closes the tiny race where a
  follow-up status query could catch the target mid-transition.
  Rendered in slinitctl output as `(target now STOPPED)` /
  `STARTING` / etc.

- **`slinit-journalctl -o export`** — systemd export format
  (`KEY=value` lines, blank line between events). Piped to
  systemd-journal-remote-alikes or custom parsers for cross-host
  log forwarding without JSON overhead. Empty fields skipped for
  readability (matches renderVerbose convention). Binary payloads
  not supported in v1 — slinit's Event schema never emits binary
  values anywhere, so the length-prefixed escape systemd uses is
  deferred until actually needed.

- **Vacuum for binary journals.** `pkg/journald.VacuumOptions` gains
  a `Suffixes` field (default keeps `.jsonl` back-compat); binary
  callers pass `[".journal"]` and prune the same way JSONL already
  did. `slinit-journald --format=binary` wires
  `VacuumingHook(..., Suffixes=[".journal"])` through its RotatedHook
  so binary-mode operators get identical retention behaviour to the
  JSONL sink. `removeJournalFile` now also cleans up `.gz` and
  `.idx` companions in one go.

- **Journal Phase B — binary format + FSS sealing.** Adds an
  on-disk binary journal (`pkg/journalbin`) structurally isomorphic
  to systemd-journald's format (7 object types: DATA, FIELD,
  ENTRY, DATA_HASH_TABLE, FIELD_HASH_TABLE, ENTRY_ARRAY, TAG; 240-B
  header; jenkins lookup3 hashing; entry-array chain for time-bisect;
  little-endian throughout) but with a distinct magic (`SLJRNL01`)
  so `journalctl` from systemd cannot open slinit files by mistake.
  DATA dedup via hash table saves storage on high-cardinality workloads.
  Forward Secure Sealing (FSS) via HKDF-SHA256 per-epoch key + HMAC-SHA256
  tag chain; `slinit-journalctl --file X --verify --fss-key /path`
  walks the chain and reports first tamper point. Coexists with the
  Phase C JSONL sink — `slinit-journald --format=binary|jsonl`,
  default binary; JSONL stays available for debug workflows that want
  greppable text logs. `slinit-journal-migrate --from DIR --to DIR`
  converts existing JSONL history into the binary format. New
  sd_journal-semantic Go API at `pkg/journalbin/sd` (Open, Next,
  Previous, GetData, GetRealtimeUsec, GetCursor, TestCursor,
  SeekRealtimeUsec, SeekCursor, SeekHead, SeekTail, AddMatch,
  FlushMatches) — semantic-compat with libsystemd-journal, not ABI-
  compat (no cgo, no C linking). Demo QEMU image wires
  journal-demo with binary format + FSS out-of-the-box; key minted
  at initramfs-build time so sealing works on first boot.


- **Journal pipeline Phase 2 — `slinit-journalctl` query CLI.**
  systemd-journalctl-equivalent operator surface on top of the Phase
  1 event bus. Wire path: `slinit-journalctl → CmdJournalQuery /
  CmdJournalSubscribe → journal.GlobalBuffer().Query / GlobalSubscribe
  → RplyJournalEntry stream`. Flags for v2: `-n/--lines`, `-o/--output`
  (short / short-iso / cat / json / verbose), `-u/--unit` (repeatable),
  `-p/--priority` (numeric + symbolic), `--since/--until` (RFC3339,
  `now/today/yesterday`, relative `-Nh/-Nd`), `-r/--reverse`,
  `-f/--follow`, `-k/--dmesg`, `--list-boots`, `--boot [ID]`,
  `-c/--cursor`, `--show-cursor`, `--file=PATH` (JSONL offline reader
  incl. transparent `.gz`), `--socket-path`, `--system/--user`.
  Kmsg reader wired into slinit itself so `-k` populates on
  system-mode boots.
- **Journal pipeline Phase 3 — `slinit-journald` persistent daemon.**
  Binds `/run/slinit/events.sock` with SO_PASSCRED, snapshots
  `/proc/PID/{comm,exe,cmdline}` for trusted metadata on external
  clients. Persists JSONL to `/var/log/slinit-journal/YYYY-MM-DD.jsonl`
  with `.idx` bisect companion (16-byte tuples `(realtime_usec_le64,
  byte_offset_le64)`). Rotation defaults 128 MiB / 24h; vacuum defaults
  100 files / 4 GiB / 30 days. Whole-file gzip compression on rotate
  (chosen over LZ4 to avoid a new external dependency; readers open
  `.jsonl.gz` transparently). Volatile fallback to `/run/slinit-journal/`
  when `/var/log/slinit-journal/` is unwritable (missing partition,
  container without persistent mount). Daemon is optional — slinit
  keeps working with or without it.

### Changed

- **`extractSyslogLevel` now recognizes uppercase keyword prefixes**
  (`EMERG:`, `ALERT:`, `CRIT:`, `ERR:`/`ERROR:`, `WARN:`/`WARNING:`,
  `NOTICE:`, `INFO:`, `DEBUG:`) in addition to the RFC 5424 `<N>`
  form. Priority-based filters (`log-level-max`, `alert-level`) and
  the new journal pipeline (`slinit-journalctl -p err`) now behave
  the way an operator expects when apps use stdlib-style level tags
  instead of syslog priorities. RFC 5424 keeps precedence; a line
  with neither still defaults to info. Case-sensitive uppercase +
  colon terminator only, so plain prose containing "info" or the
  word "error" is unaffected.

### Fixed

- **`slinit-journald`: pre-daemon events reach the persistent
  journal.** Before this change, service state transitions and log
  captures emitted by slinit BEFORE `journal-demo` bound
  `/run/slinit/events.sock` were only in the in-proc ring buffer
  (queryable via `slinit-journalctl` sans `--file`) — the binary/
  JSONL file on disk only picked up events from daemon-start onwards.
  slinit-journald now queries slinit's control socket at startup
  (`--control-socket=/run/slinit.socket`, empty disables) via
  `CmdJournalQuery{}` and persists every returned backlog event
  through the configured sink. Small race window (~<10ms between
  query completion and `events.sock` bind) is documented and
  accepted; a seq-based dedup would need protocol additions we can
  add later if operators hit the race in practice.

- **Shutdown console: getty prompt no longer collides with the first
  [STOPPD] line.** On systems where a getty is still active on the
  same tty slinit uses as console (typically tty1 on bare metal),
  the login prompt "sunlight login: " previously ran into slinit's
  first shutdown status line ("sunlight login: [STOPPD] boot"). The
  boot-console renderer now emits a cursor-reset + clear-line +
  newline sequence on the transition into shutdown mode, so the
  first [STOPPD] line always starts on a fresh row. No behavioural
  change to the [STOPPD] cascade itself.

## [2.0.0] — 2026-07-26

First release under the v2.x line. Marks the production-maturity
milestone for slinit: the feature surface converged, docs align 1:1
with code, and both test suites are green end-to-end on live hardware.

No behavioural breakage from v1.10.55 — the bump signals the
stable-feature-branch commitment rather than an API change. Everything
that ships in v1.10.55 works identically in v2.0.0; the difference is
the release policy (see the header of this file for the three v2.x
lanes: new features, security features, code fixing).

## [1.10.55] — 2026-07-26

Terminal release of the v1.x line. Every directive documented in
[`slinit-service(5)`](doc/man/slinit-service.5.md), every binary has a
man page, and every operator-visible subcommand has a live-VM
acceptance case.

### Coverage
- Unit: ~1640 tests across ~40 packages (227 `_test.go` files)
- Functional (QEMU): **201** tests
- Acceptance (SSH-driven, live VM): **197** cases
- Fuzz: 21 targets
- Directives: 299 (all documented)
- Control protocol: v7 (min-compat v1)

### Highlights since v1.10.41

**Test coverage — closed all real gaps.**
- Functional batch 167-201 (35 tests): pre/post-start hooks,
  reload-signal, TTY cluster, restrict-*, D-Bus optional integration,
  PSI cpu/io pressure, kill/timeout clusters, cgroup expanded set,
  service-directory modes+quotas, standard-input text/data,
  exec-condition, import-credential, LSM fail-closed, Bucket B legacy,
  seccomp arch+log+MDWE, options flag clusters.
- Acceptance batch 170-197 (28 tests): freeze/thaw, reset-failed,
  transient `slinitctl run`, profile triad, add/rm-dep runtime,
  wake/release, untrigger, query cluster, is-newer/older-than,
  scheduled shutdown, reload round-trip, signal end-to-end, action
  end-to-end, global env persistence, starts-on-console arbiter,
  shares-console interplay, service-template lifecycle, dbus-name
  auto-wire, apparmor-real load, slinit-check --online, slinit-monitor
  end-to-end, pass-cs-fd, per-svc env round-trip, metadata render,
  cron-persistent+jitter.

**Systemd parity — Buckets A/B/C/D/E across ~250 directives.**
- Hardening: `restrict-*` arg-checking BPF (realtime / namespaces /
  suidsgid / file-systems / address-families), `memory-deny-write-execute`,
  full `protect-*` cluster (kernel-tunables / -modules / -logs /
  -clock / -control-groups / -hostname), `lock-personality`.
- PSI pressure watches: `{memory,cpu,io}-pressure-{watch,threshold}`
  with SvcEvent codes.
- Credentials pipeline: `load-credential`, `set-credential`,
  `import-credential` on tmpfs-ro at `$CREDENTIALS_DIRECTORY`.
- TTY cluster: `tty-path` + `tty-columns/rows/vhangup/vt-disallocate/reset`.
- D-Bus **optional** integration: `bus-name` / `bus-policy` /
  `bus-name-scope` auto-wire a ready-check via `dbus-send` when the
  binary is present; slinit itself ships zero D-Bus dependency.
- Start predicates (~35): `condition-*` / `assert-*`,
  `exec-condition`, `condition-fraction`, `condition-path-is-socket`,
  `condition-security=measured-os`.
- Restart cluster: `restart-randomized-delay`, `restart-max-delay`,
  `restart-force-exit-status`, `restart-mode`, `restart-kill-signal`,
  `start-limit-action`.
- Timeout cluster: `timeout-sec`, `timeout-abort-sec`,
  `timeout-{start,stop}-failure-mode`, `job-timeout-sec`.
- Kill semantics: `kill-mode`, `final-kill-signal`,
  `survive-final-kill-signal`, `watchdog-signal`.
- cgroup v2: full memory / cpu / io / pids / cpuset knob set plus
  `cpuset-partition`, `startup-allowed-cpus`, `startup-allowed-memory-nodes`,
  `cgroup-setting` (generic).
- `runtime-max-sec` + `runtime-randomized-extra`, `exit-type=main|cgroup`,
  `oom-policy`, `pre-start-command` / `post-start-command`.
- Env pipeline: `pass-environment`, `unset-environment`,
  `exec-search-path`, `env-generator`, `setenv`.
- `standard-input-text` / `standard-input-data`, `open-file`,
  `notify-access`, `guess-main-pid`, `dynamic-user`,
  `file-descriptor-store-max` + `-preserve`.
- Service directories: full auto-managed cluster
  (`runtime/state/cache/logs/configuration-directory` + `-mode` +
  `-quota` + `-accounting`).
- v261 catch-up: 7 items shipped (PSI, condition-fraction,
  condition-path-is-socket, condition-security=measured-os,
  `--minimum-uptime-sec`, `memory-thp`, `file-descriptor-store-preserve`).

**Runit / s6-linux-init / OpenRC / upstart parity — backlogs closed.**
- Runit ergonomics: `finish-command`, `ready-check-command`,
  `pre-stop-hook`, `env-dir`, `control-command-<SIGNAL>`, `chroot`,
  `new-session`, `lock-file`, `close-fds`, log rotation/filtering/
  processor, down-file marker, `once` command,
  `supplementary-groups`.
- s6-linux-init: catch-all logger, TAI64N / ISO-8601 / wallclock / none
  timestamps, scheduled shutdown + cancel + status, wall broadcasts,
  `/etc/shutdown.allow` access control, `--wait-fd` container-manager
  entrypoint sync, kernel-cmdline snapshot, `/run` tmpfs staging modes,
  `--rlimits` global limits, RT-signal container shutdown
  (SIGRTMIN+3..+6), UTMPX logout + wtmp RUN_LVL, `slinit-init-maker`,
  `slinit-nuke`, `slinit-logouthookd`, `bundle-of`, `log-select`,
  `--persist-intent`.
- OpenRC UX: `rc-service` / `rc-update` / `rc-status` argv shims,
  `/etc/rc.conf` + `/etc/conf.d/<name>` sourcing, named runlevel
  dispatch, init.d + LSB auto-detection. Companion binaries:
  `slinit-seedrng`, `slinit-start-stop-daemon`, `slinit-supervise-daemon`,
  `slinit-fstabinfo`, `slinit-mountinfo`, `slinit-einfo`,
  `slinit-shell-var`, `slinit-svc-value`.
- Upstart-derived: `manual`, `normal-exit`, `reload-signal`, `umask`,
  `apparmor-load` / `apparmor-switch`, `debug`, inline
  `script ... end script`, `start-on-path-*` activation, `.override`
  drop-ins, `slinitctl reset-env` / `reload-all`,
  `author` / `version` / `usage`.

**New standalone binaries.**
- `slinit-runner` — post-fork execve wrapper (LSM transitions, ambient
  caps, close-fds, arg-checking restrict-* seccomp).
- `slinit-cgtop` — top-like viewer for cgroup v2 (CPU/mem/tasks).
- `slinit-sysusers` / `slinit-tmpfiles` — declarative user + runtime
  path bootstrap.
- `slinit-binfmt` / `slinit-sysctl` — systemd-* companion tool clones.
- `slinit-resource` — OCF Pacemaker resource agent (shell) for
  slinit-managed services.

**Documentation.**
- Man-page sweep: every companion binary shipped ships with a
  pandoc-formatted man page (`% TITLE(N) slinit | Sunlight Linux`
  metadata block, `go tool md2man` toolchain, no external pandoc
  dependency).
- Cross-doc consistency pass: README, CLAUDE, CONTRIBUTING, SECURITY,
  EXAMPLES, demo/README, tests/**/README all aligned on the same
  counts and same protocol version.

### Known limitations preserved into v2.0

- `starts-on-console` is only exercisable end-to-end with a real
  console arbiter — the QEMU minimal fixture can't provide one;
  covered by acceptance case 187 on live hardware.
- Intel Meteor Lake × KVM `-cpu host` × PREEMPT-RT / lowlatency host
  kernels can produce guest kernel oopses; `-cpu kvm64` sidesteps
  the issue. Documented in `demo/README.md` and
  `tests/functional/README.md`.

## Pre-v1.10.55

Detailed history for the 1.x line lives in git; walk it with:

```
git log v1.10.55
```

Milestones worth naming (drawn from the Roadmap section of `README.md`):

- **Phases 1–5**: foundation (types, state machine, config parser,
  event loop), process services, full dependency graph, control
  protocol + `slinitctl` CLI, PID 1 mode + shutdown sequence.
- **Phases 6–12**: catlog, reload, ready-notification, socket
  activation, container mode, protocol v5, push notifications, full
  dinit parity closure.
- **Phases 13–19**: runit-inspired feature bundle, `/etc/init.d`
  auto-detect, shutdown-info escalation, multi-service shared logger,
  virtual TTY, s6-linux-init parity, OpenRC UX compat.
- **Phase 20**: telco-readiness — hardware watchdog kicker, OCF
  Pacemaker resource agent, operator-intent snapshot across
  soft-reboot.
- **Phases 21–26**: upstart-derived adaptations, path activation,
  `.override` drop-ins, `script ... end script`, AppArmor
  confinement, developer stop.
- **Phases 27–40**: systemd-adaptation series — auto-managed service
  directories, filesystem sandbox cluster, seccomp filter, hardening
  cluster, start predicates, appliance basics, pre/post-start hooks,
  log-pipeline filters, credentials framework, calendar timers,
  dynamic users, file-descriptor store, services-dir auto-watch.

Sunlight OS is the primary integration target.
