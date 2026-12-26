# slinit operator's guide

For people who already run systems and now have to run this one. The
reference is the man pages — [slinit(8)](man/slinit.8.md) for the daemon,
[slinit-service(5)](man/slinit-service.5.md) for every directive,
[slinitctl(8)](man/slinitctl.8.md) for the CLI — with worked examples in
[configuration.md](configuration.md) and the generated feature surface in
[features.md](features.md). This is the other thing: what to type, what
maps to what, and which differences will bite you.

If you know systemd, start at [Coming from systemd](#coming-from-systemd).
If you just need a service running, start at
[Your first service](#your-first-service).

---

## Coming from systemd

### The five differences that actually matter

Everything else is naming. These change what you do.

**1. slinit has no targets.** There is no `multi-user.target`, no
`network.target`. Ordering is expressed by dependencies between services,
and the boot milestone is a service called `boot`. A unit's
`After=network.target` is dropped on conversion, with a note, because
turning it into a dependency on a service named `network` would make the
unit fail to load on any system that has no such service.

**2. `slinitctl reload` is not `systemctl reload`.** slinit's `reload`
re-reads the *service description* from disk — it is `systemctl
daemon-reload` for one service, and leaves the service configured exactly
as the file now says: a setting removed from it goes back to its default. Telling a running daemon to reload its own
config is `slinitctl reload-signal`, and it needs a `reload-signal =`
directive naming the signal to send.

**3. `slinitctl enable` starts the service.** It is `systemctl enable
--now`, not `systemctl enable`. If you want the dependency recorded
without starting anything, that is not what `enable` does.

**4. There is no `.socket` / `.timer` / `.path` unit.** Those capabilities
exist, but as directives on the service itself — socket activation,
`start-on-calendar` (a timer's `OnCalendar=`: the service is started at
those times, with its own sandbox) and the `cron-*` family (a command
run beside a service), path activation. One file per service, always.
(A systemd unit's own `foo.socket`, `foo.timer` and `foo.path` are read with
`foo.service`, and become its `socket-listen`, `start-on-calendar` and
`start-on-path-*`; see below.)

**5. A service can be running without being "enabled".** slinit
distinguishes *marked active* (something or someone asked for it
explicitly) from *running because a dependent needs it*. `slinitctl list`
shows the difference, and it decides whether a service survives its
dependents going away. See [Reading the state
column](#reading-the-state-column).

### Command cheat-sheet

| systemd | slinit | Notes |
|---|---|---|
| `systemctl start X` | `slinitctl start X` | blocks until the service settles; `slinitctl --no-wait start X` (or `start --no-wait X`) returns immediately |
| `systemctl stop X` | `slinitctl stop X` | blocks until it has stopped; `slinitctl --no-wait stop X` returns immediately; hard dependents stop too, and an `Also stopped: web` line names them |
| `systemctl restart X` | `slinitctl restart X` | dependents that were up come back too |
| `systemctl status X` | `slinitctl status X` | the processes (the cgroup's, or the main process's tree without one), the last journal or buffered lines (`-n N` for another count, 0 for none), and for a service that stopped badly a `Reason:` line; `--json` for scripts |
| `systemctl status` | `slinitctl status` | no service: the system's state, failed services, how many run, the boot's duration |
| `systemctl edit X` / `edit --full X` | `slinitctl edit --overlay X` / `edit X` | the edit is parsed before it is installed; `--overlay` writes `/etc/slinit.conf.d/X` on top of the description. A systemd unit takes no overlay: put the change in `X.service.d/override.conf` |
| `systemctl revert X` | `slinitctl revert X` | removes that overlay |
| `systemctl log-level [LEVEL]` | `slinitctl log-level [LEVEL]` | PID 1's level, changed without a reboot |
| `systemctl list-sockets` | `slinitctl list-sockets` | the `socket-listen` listeners and their services |
| `systemctl list-paths` | `slinitctl list-paths` | the `start-on-path-*` watches and their services |
| `systemctl whoami [PID]` | `slinitctl whoami [PID]` | the service a process belongs to |
| `systemctl --user import-environment VAR…` | `slinitctl --user import-environment VAR…` | names or globs; see [doc/user-services.md](user-services.md) |
| `systemctl cat X` | `slinitctl cat X` | the file, its overrides and drop-ins, and for a systemd unit what it reads as |
| `systemctl show X` | `slinitctl show X` | dumps effective config as `Key=Value`; `-p Key,Key`, `--value` and `-P Key` as systemctl's, for scripts |
| `systemctl clean X` | `slinitctl clean X` | `--what=` as systemd's; the service must be stopped |
| `systemctl list-units` | `slinitctl list` (`ls`, `list-units`) | a user's `slinitctl --system list` shows the system's services without PIDs; `--json` for scripts |
| `systemctl list-unit-files` | `slinitctl list-unit-files` | the descriptions on disk with enabled / disabled / masked |
| `systemctl --failed` | `slinitctl list --failed` | each with its stop reason |
| `systemctl is-active X…` | `slinitctl is-active X…` | prints systemctl's word per service (`active`, `activating`, `deactivating`, `failed`, `inactive`); exit 0 when one is active, 3 otherwise; `-q` prints nothing. `is-started` keeps slinit's own output |
| `systemctl is-failed X` | `slinitctl is-failed X` | |
| `systemctl is-enabled X` | `slinitctl is-enabled X` | reads the disk, needs no daemon; exit 0/1, 4 for no such service |
| `systemctl is-system-running [--wait]` | `slinitctl is-system-running [--wait]` | starting / running / degraded / stopping |
| `systemctl try-restart X…` | `slinitctl try-restart X…` (`condrestart`) | restarts only if started — what a package hook wants. This and the other systemctl verbs take several services, as systemctl does |
| `systemctl enable X` | `slinitctl enable X` | **also starts it** — see difference 3 |
| `systemctl disable X` | `slinitctl disable X` | removes the boot edge; stops it only if nothing else holds it up |
| `systemctl daemon-reload` | `slinitctl reload-all` | `slinitctl daemon-reload` is taken too |
| `systemctl reload-or-restart X` / `try-reload-or-restart X` | the same | reload when the service has a reload, else restart; `try-` only if started |
| `systemctl set-environment K=V` / `show-environment` | the same | `setenv-global` / `getallenv-global` |
| `systemctl reload X` | `slinitctl reload-signal X` | needs `reload-signal =` on the service; with `reload-notify = yes` (Type=notify-reload) it waits for the reload to finish |
| — | `slinitctl reload X` | re-read *this* service's description from disk |
| `systemctl kill -s SIG X` | `slinitctl signal SIG X` | `slinitctl kill -s SIG X` is taken too |
| `systemctl list-dependencies [--reverse] X` | `slinitctl list-dependencies [--reverse] X` | the same tree and state marks; `--depth N`; `slinitctl graph` for DOT output of everything |
| `systemctl preset X` / `preset-all` | `slinitctl preset X` / `preset-all` | reads the same `system-preset/*.preset` files; only the enable link changes (since 4.25.0) |
| `systemctl mask [--now] X` / `unmask X` | `slinitctl mask [--now] X` / `unmask X` | a `/dev/null` link in `/etc/slinit.d`, as systemd's; it shadows a description further down the search path (or `manual = yes` **+** `refuse-manual-start = yes` inside a description you own) |
| `journalctl -u X` | `slinit-journalctl -u X` | the package also symlinks it as `journalctl` |
| `journalctl _PID=N _COMM=X + _UID=U` | the same | `FIELD=VALUE` matches as journalctl's, on the fields `-o export` prints; `_SYSTEMD_UNIT=` and `_SYSTEMD_SESSION=` are not recorded, so they match nothing (`-u X` selects a unit) |
| `systemd-analyze` | `slinitctl boot-time` | |
| `systemd-analyze plot` | `slinitctl analyze plot` | SVG timeline on stdout; redirect it to a file |
| `systemd-analyze security` | `slinitctl analyze security` | from the files on disk; same checks and levels, see slinitctl(8) for where scores differ; `--threshold N` fails on an exposed service |
| `systemd-analyze calendar` / `timespan` | `slinitctl analyze calendar EXPR…` / `analyze timespan SPAN…` | the normalized form and the next elapses (`--iterations`, `--base-time`), with the parsers the daemon uses; no daemon needed |
| `systemd-analyze verify` | `slinit-check` | |
| `systemctl poweroff` / `reboot` | `slinitctl poweroff` / `reboot` | or `slinitctl shutdown <type>` |
| `systemctl set-property --runtime X MemoryMax=1G` | `slinitctl set-property X MemoryMax=1G` | runtime only, for a service with a slice or cgroup; put it in the description to keep it |
| `systemd-run -p MemoryMax=1G --unit=x CMD` | `slinitctl run -p MemoryMax=1G --unit=x -- CMD` | systemd's property names are mapped; slinit's own keys work too; `--working-directory`, `--same-dir`, `--uid`/`--gid` |
| `systemd-run --on-calendar=SPEC CMD` | `slinitctl run --on-calendar SPEC -- CMD` | loads a transient service that its `start-on-calendar` runs |
| `systemctl soft-reboot` | `slinitctl softreboot` | |
| `systemctl suspend` / `hibernate` / `hybrid-sleep` | the same | through slinit-logind when it runs, so inhibitors and `PrepareForSleep` apply; `-i` to ignore block inhibitors, as root needs for one held by someone else |
| `loginctl poweroff` / `reboot` / `suspend` | `slinit-loginctl` the same | the `slinit-loginctl` package links it as `loginctl` (it conflicts with elogind's); `--check-inhibitors=`, `--when=+10m` schedules a poweroff or reboot through PID 1 |
| `systemd-inhibit` | `slinit-inhibit` | `--mode=delay --signal` runs a job before sleep or shutdown, and lets go; `--list --json` lists the locks for a script |
| `coredumpctl list` / `info` / `dump` | `slinit-coredumpctl` the same | records written by `slinit-coredump`, the kernel's `core_pattern` helper |
| `systemd-tmpfiles --create` / `systemd-sysusers` | `slinit-tmpfiles` / `slinit-sysusers` the same | they take systemd-tmpfiles' and systemd-sysusers' command lines, which package install scripts use (under those names, linked by the distribution); globs, ACLs, xattrs and file capabilities included; `--create`, `--remove`, `--clean` (age-based) and together |
| `shutdown -r +10 "msg"` / `shutdown -c` | the same | a later time is scheduled, warned about on every terminal and refuses logins in its last five minutes; also `slinitctl shutdown reboot +10` |
| — | `slinitctl start-all` | start everything not already running; no systemd equivalent |

`slinitctl --help` is the authoritative list; this table is the subset you
reach for daily.

### Running your existing units

slinit reads `.service` files directly. A name with no native description
resolves to a unit under `/etc/systemd/system.control`,
`/run/systemd/system.control`, `/etc/systemd/system`, `/run/systemd/system`,
`/usr/local/lib/systemd/system`,
`/usr/lib/systemd/system` or `/lib/systemd/system`, in that order, and it
is translated in memory — nothing is written to disk.

```sh
slinitctl start nginx          # finds /etc/systemd/system/nginx.service
```

A user instance (`slinit -u`) resolves names against the user units
instead, as `systemd --user` does: `~/.config/systemd/user`,
`/etc/systemd/user`, `$XDG_RUNTIME_DIR/systemd/user`, `/run/systemd/user`,
`~/.local/share/systemd/user` and `/usr/lib/systemd/user` (since 4.14.0;
before, it found the system's units and never the user ones). There `%t`
is `$XDG_RUNTIME_DIR`, `%h` your home, `RuntimeDirectory=` lands under
`$XDG_RUNTIME_DIR` and `StateDirectory=` under `~/.local/state`, and a
`User=` naming someone else refuses the unit. See slinit(8), *User
instances*.

```sh
slinitctl --user start pipewire   # finds /usr/lib/systemd/user/pipewire.service
```

Both spellings work: `nginx` and `nginx.service`. A native description in
`/etc/slinit.d` always wins, so migrating one service at a time is safe.
Only `.service` loads; targets are not units slinit pretends to
understand. A service's timer unit (`fstrim.timer`) is read with it and
becomes its `start-on-calendar`; its path unit (`cups.path`) becomes its
`start-on-path-*`. A service's socket unit (`nginx.socket`, or what its
`Sockets=` names, or a socket of another name that its `Requires=`,
`BindsTo=` or `Wants=` names and whose `Service=` is this service) is read
with it: its listeners become `socket-listen`,
so a daemon expecting to be handed its sockets gets them. Drop-ins
(`nginx.service.d/*.conf`) apply as in systemd. A daemon using
`Type=notify` gets `$NOTIFY_SOCKET`, and a shell script under it can
use `slinit-notify --ready`.

To see what a unit becomes, and what did not survive:

```sh
slinit-systemd-convert -verbose /etc/systemd/system/nginx.service
```

It prints the slinit description on stdout and the notes on stderr. Read
the notes. The common ones:

- **`After=…​.target` dropped.** Add `depends-on:` or `waits-for:`
  naming a real service if the ordering matters. `After=` and `Before=`
  on a service become `after:` and `before:`, ordering only, as in
  systemd (through 4.0 `After=` was `waits-for:` and started the other
  service); `Wants=` is `waits-for:`, or `wants:` when the unit comes
  first. A unit loaded directly leaves out
  a reference to a unit that is not installed, as systemd does, and a
  start-order loop between units is broken at load with a warning
  naming it, as systemd breaks it.
- **`ExecReload`** becomes `reload-signal` for the
  `kill -HUP $MAINPID` form and `reload-command` for a command; both
  are what `slinitctl reload-signal` (systemd's `reload`) uses, and a
  reload-command gets `$MAINPID` in its environment.
- **`$VAR` in an `Exec` line** is expanded when the command runs, from
  the service's environment (`Environment=`, `EnvironmentFile=`), as
  systemd does: the command goes through `/bin/sh -c "exec ..."`.
- **`PrivateUsers`** is `private-users` since 4.21.0, except beside
  `ProtectProc`, `ProcSubset` and a few more, where it is left out with a
  warning, as it always was before.
- **A few others** have no slinit equivalent and are
  reported as warnings so you know the hardening is not there; so are
  the forms of the sandbox directives slinit cannot express (a `+` path,
  a `%` specifier other than `%%`, `%n`, `%N`, `%p`, `%i`, `%t`, `%S`,
  `%C`, `%L`, `%E`, `%v` and, since 4.21.0, `%P`, `%I`, `%j`, `%J`, `%f`, `%h`, `%s`, `%u`, `%U`, `%g`,
  `%G`, `%d`, `%D`, `%T`, `%V` and the host's `%H`, `%l`, `%q`, `%m`, `%b`,
  `%a`, `%o`, `%w`, `%W`, `%B`, `%M` and `%A`, which are expanded).
- **An empty `CapabilityBoundingSet=`** is `capability-bounding-set =
  none` since 4.15.0: every capability is dropped, as in systemd.
  Before, it refused the unit. (`PrivateDevices=yes` is slinit's
  `private-devices` since 4.1; the device filter systemd turns on with it
  needs `DevicePolicy=closed` in the unit, and a warning says so.)
- **`SuccessExitStatus=`** is `success-exit-status` since 4.15.0: a
  listed exit counts as a clean one wherever slinit asks, so
  `restart = on-failure` does not restart after it and `failure-action`
  does not fire. A unit loaded directly with it now acts as under
  systemd after such an exit (`Restart=on-success` restarts, `OnSuccess=`
  units start); a file converted before the upgrade keeps its
  `normal-exit` line and is unchanged.
- **`ListenNetlink=`, `ListenSpecial=`, `ListenFIFO=`, abstract
  (`@name`), datagram and sequenced-packet sockets** become
  `socket-listen` forms since 4.15.0, so a daemon like udevd or rpcbind is
  handed the descriptors it expects. Several `OnCalendar=` lines,
  `OnActiveSec=` and `OnUnitInactiveSec=` of a timer, a path unit's
  `MakeDirectory=`, and every `EnvironmentFile=` of a service are carried
  too.
- **`Accept=yes` socket: the connection is descriptor 3, as under
  systemd** (since 4.18.0). The conversion (and the loader) writes
  `socket-accept-fds = listen-fds`, and `slinit-inetd` hands each
  instance its connection as fd 3 with `LISTEN_FDS=1`. A template with
  a stream on the socket (`StandardInput=socket`, as for `sshd -i`)
  gets it on stdin, stdout and stderr instead, with no `LISTEN_FDS`,
  as systemd passes it then.

How the relations between units carry over:

| systemd | slinit | Notes |
|---|---|---|
| `Requires=`, `BindsTo=` | `depends-on:` | stops with the dependency, as `BindsTo=` does |
| `Wants=` | `waits-for:` | `wants:` when the unit is also `Before=` that service, or the other is `After=` this one |
| `After=`, `Before=` | `after:`, `before:` | ordering only; a loop between units is broken at load |
| `Requisite=` | `assert-service-started` | |
| `PartOf=` | `part-of:` | a stop or restart of the other reaches this one |
| `Conflicts=` | `conflicts:` | starting either stops the other |
| `OnFailure=` | `on-failure:` | started when this one ends failed, no restart to come |
| `Upholds=` | `upholds:` | the other is kept started while this one is up |
| `foo.socket` | `socket-listen` | read with `foo.service`; stream, datagram, sequenced-packet, abstract and netlink sockets, FIFOs and special files; `Accept=yes` with `foo@.service` is `socket-accept` |
| `foo@.service` | service `foo@bar` | an instance is read from the template, with `%i` as `bar` (since 4.22.0) |
| `foo.timer` | `start-on-calendar` | read with `foo.service`; every `OnCalendar=` line, `OnActiveSec=` (`start-on-active-sec`), `OnUnitInactiveSec=` (`start-on-unit-inactive-sec`), `Persistent=`; `manual = yes` unless `[Install]` wants it at boot |
| `foo.path` | `start-on-path-*` | read with `foo.service`; every path, any one starts it; a missing path is waited for, or made with `MakeDirectory=`; `manual = yes` as for a timer |

`part-of`, `conflicts`, `on-failure` and `upholds` link by name and add
no dependency: the other service need not be installed, and
`slinit-check` warns about a name that resolves to nothing.

Directives that *do* carry over include the `Protect*` / `Restrict*`
cluster, `PrivateTmp`, `PrivateDevices`, `DeviceAllow`/`DevicePolicy`
and `IPAddressAllow`/`IPAddressDeny`, `RestrictNetworkInterfaces` and
`BindNetworkInterface` (since 4.24.0) (the same eBPF filters on the
service's cgroup, so the unit gets `slice = system.slice` if it named
none), `ReadOnlyPaths` and the other sandbox paths,
`ProtectProc`, `PrivateNetwork` (with the namespace's loopback up, as
systemd does), `PrivateMounts`, `RestrictNamespaces` (a list of types
too), `CapabilityBoundingSet`,
`AmbientCapabilities`, `SystemCallFilter`, `RuntimeDirectory` and its
siblings, `Nice`, `OOMScoreAdjust`, `User`/`Group`, `Environment`, `EnvironmentFile`,
`PIDFile`, `Restart`, `KillMode=` (`process` and `mixed` signal the main
process alone, as systemd's do), and the timeouts.

When a unit is loaded live rather than converted, those same notes go to
the daemon log at warning level, so a dropped hardening directive is
something you can find rather than something that silently did not happen.

---

## Your first service

A service is one file in `/etc/slinit.d/`, named after the service. No
extension, no `[Section]` headers, one `key = value` per line.

```sh
cat > /etc/slinit.d/hello <<'EOF'
type = process
command = /usr/bin/myserver --port 8080
restart = on-failure
EOF
```

No dependency line on purpose. A dependency on a service that does not
exist is fatal — the description will not load at all, and that holds
for `waits-for:`, `after:` and `before:` as much as `depends-on:` — and
names like `network` exist on some systems and not others. Add
`depends-on: <name>` once you have checked that `<name>` is really there,
with `slinitctl list`. `:` is the dinit convention for dependency keys;
since 3.21.0 `=` works there too, as in dinit, and `:` on any other
setting.

Check it before you run it — the linter parses the file exactly as the
daemon would:

```sh
slinit-check -d /etc/slinit.d hello
```

Then start it, and have it start at boot:

```sh
slinitctl start hello        # now
slinitctl enable hello       # at boot, and now (enable starts it)
```

### Picking a type

| If the program… | `type =` | Also needs |
|---|---|---|
| runs in the foreground and stays there | `process` | — |
| forks and the parent exits | `bgprocess` | `pid-file =` |
| does a job and exits | `scripted` | optional `stop-command =` |
| is just a grouping name | `internal` | — |
| should wait for a manual signal | `triggered` | `slinitctl trigger` |

Most daemons with a `--foreground` or `--no-daemon` flag are happier as
`process`: slinit supervises the PID it forked, with no pidfile in the
middle. Reach for `bgprocess` when the program insists on backgrounding
itself.

### Logging

Nothing extra is needed — a service's output goes to the journal, and
`slinit-journalctl -u hello` reads it. `log-type = buffer` keeps a
per-service ring buffer that `slinitctl catlog hello` prints, which is
useful for something noisy you do not want in the journal; `log-type =
file` with `logfile = /var/log/hello.log` writes to a file instead.

---

## Scaling a hot port across workers

One process accepting on one socket is a ceiling. The usual answer is N
worker processes behind the same port, and slinit builds it out of pieces
it already has: a service template for the N, and `socket-reuseport` so
they may all bind the same address.

Write the worker once, as a template — a description whose name carries no
`@`:

```sh
cat > /etc/slinit.d/web <<'EOF'
type = process
command = /usr/bin/myserver --listen-fd 3
description = web worker $1
socket-listen = tcp:0.0.0.0:8080
socket-reuseport = yes
socket-activation = immediate
EOF
```

Then start as many as you want cores busy:

```sh
for i in 1 2 3 4; do slinitctl start "web@$i"; done
```

Each instance is an ordinary service: its own PID, its own `status`, its
own restart policy. slinit opens a listening socket per instance, all on
`0.0.0.0:8080`, and passes it as fd 3 under `LISTEN_FDS=1`. The kernel
hashes each incoming connection to one of them.

The reason to prefer this over one process handed a single shared fd is
what happens when a worker dies: only its own socket leaves the set, so
the remaining workers keep serving the port while slinit restarts that
one. A single shared listener dies with the process holding it.

Two constraints worth knowing before you build on it:

- **The program must accept on the inherited fd.** slinit binds and
  listens; it does not accept. A server that only knows how to bind its
  own port cannot be used this way — it needs `--listen-fd`-style support,
  or the systemd socket-activation convention (`LISTEN_FDS`, `LISTEN_PID`,
  and fd 3 upward).
- **`socket-reuseport` is for `tcp:` and `udp:` listeners.** On a Unix
  socket the kernel accepts the option and does nothing with it, so slinit
  does not set it there.

To see the listeners, `netstat -ltn` (or `ss -ltn`) shows one line per
instance on the shared port.

## Reading the state column

`slinitctl list` prints an eight-character indicator. The distinction that
matters is brackets versus braces:

```
[[+]     ] boot          started, marked active
[{+}     ] nginx         started, because something depends on it
[     {-}] worker        stopped
[{ }<<   ] slow-svc      starting
```

- `[+]` — **marked active.** Someone asked for this explicitly: an
  operator `start`, an `enable`, or the boot graph.
- `{+}` — **dependency only.** It is running because a dependent needs
  it. When that dependent stops, this may be released and stopped too.

This is why a freshly booted system and a system you have poked at by hand
do not look the same, even with everything running. It also explains a
service stopping "on its own" after you stop something else: it was never
marked active.

`slinitctl start-all` marks everything it starts as active. That is
convenient after a mess, but it is not the post-boot state — if you want
that exactly, `slinitctl shutdown softreboot` re-runs the boot.

---

## Troubleshooting

### A service will not start

```sh
slinitctl status X          # State, Target, Reason, Since
slinit-journalctl -u X      # what the daemon said
slinit-check -d /etc/slinit.d X   # is the description even valid
```

`Target:` is the field people miss. `Target: stop` means slinit does not
want this service running — it will not restart it no matter what
`restart =` says. `Target: start` with `State: STOPPED` means it tried and
failed. A service that did not stop normally has a `Reason:` line saying
how (`could not be run: executing command failed with ENOENT ...`,
`failed to start: exited with status 1`), and every service a `Since:`
line with when it entered its state. `slinitctl list --failed` gives the
same reasons for all failed services at once.

An option a command does not take is refused before the daemon is asked
(`slinitctl: status: unknown option -x (see slinitctl status --help)`,
exit 2); `slinitctl COMMAND --help` lists the command's own.

### "service description not found" for a dependency

A missing dependency is fatal, whatever its kind (`waits-for:` and
`after:` too): the dependent will not load at all, and `slinitctl start`
reports the *dependent* as not found. Most often this is a converted
unit whose `depends-on` names something
that does not exist on this machine. Check with
`slinit-check -d /etc/slinit.d X`, which resolves dependencies.

### `slinitctl start` seems to hang

`start` waits for the service to settle. For a `triggered` service that is
forever, because it is waiting for `slinitctl trigger`. Use
`slinitctl --no-wait start X`.

### A `bgprocess` fails to start with no obvious error

It is usually the pidfile. slinit runs `command`, waits for it to exit,
and then reads `pid-file` to learn the daemon's PID. Check that the
directory exists at the moment the daemon writes there — `/run` is a
tmpfs, so a directory you created by hand is gone after a reboot. Use
`runtime-directory = name` and slinit creates `/run/name` before the
service starts.

If the log says *refusing PID N: the file, or a directory above it, is
writable by another user than root, and the process neither runs as
that user nor is in the service's cgroup*, slinit read a PID it will
not trust. A pid file that a non-root user can write could name any
process — sshd, another service — and slinit would later send it the
stop signals, so such a PID is accepted only when the process runs as
that user or sits in the service's `cgroup =`. A root daemon writing
its pid file into its own user's directory (`/run/nginx`) is fine as
long as no symlink is on the path: point `pid-file` at the real
directory, not through `/var/run`, or give the service a `cgroup =`.

### slinit exits at start inside a container

Two causes, both fixed (see slinit(8), *Task limits* and *Machine ID
and hostname*); on an older slinit work around them:

- `runtime: failed to create new OS thread` in the container log: the
  container's pids limit (`docker run --pids-limit`, the kubelet's
  pod pids limit) left no room for the threads slinit makes at start.
  Raise the limit; slinit itself needs about ten tasks besides the
  services.
- A warning about `/etc/machine-id` (`malformed ID ""`) just before the
  exit: the image ships the file empty or with `uninitialized`, as
  images should, so that every container gets its own ID. Do not bake
  an ID into the image (every container would share it); remove the
  file instead, and slinit uses a transient ID for each start.

### `stop command failed (exit code 5)`

Exit 5 from `slinit-start-stop-daemon` or `slinit-supervise-daemon` means
*stale pidfile*: the file exists, the process it names does not. Usually
something killed the daemon behind slinit's back. For
`slinit-start-stop-daemon`, `--oknodo` turns this into success when you do
not care.

### Everything stopped when I stopped one thing

Look at the state column. Services showing `{+}` rather than `[+]` are
running only because something depends on them, and they are released when
that dependent goes away. `slinitctl start X` (not `wake`) marks a service
active so it stays up on its own.

### My laptop does nothing when I close the lid

By default that is correct: every lid and power-key handler ships as
`ignore`. Turning them on would have changed what the hardware does on
upgrade with nothing having asked for it, so it is opt-in.

On GNOME or XFCE you may not want them on at all — both read logind's
`HandleLidSwitch` property to decide whether logind already owns the key,
and `ignore` tells them to handle it themselves, which they do, with a UI
and a per-user setting. Configure slinit's side for a bare window
manager, or when the policy must hold with no session running.

Create `/etc/slinit/logind.conf`:

```ini
[Login]
HandleLidSwitch=suspend
HandleLidSwitchExternalPower=ignore
HandlePowerKey=poweroff
HoldoffTimeoutSec=30
```

Then tell the daemon: `slinitctl signal HUP logind` re-reads it (the
service is named `logind` in slinit-services; the binary is
`slinit-logind`), as does `slinitctl restart logind`. If a value does not parse it says so on stderr and
keeps the default, so check the log rather than assuming it took.

`slinit-loginctl show-session` with no session id (installed as
`loginctl`) reports the manager's properties, what it actually believes, which is the quickest way to tell a config that was
read from one that was not. Without it, ask the bus directly:
`dbus-send --system --print-reply --dest=org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.DBus.Properties.GetAll string:org.freedesktop.login1.Manager`. An
existing `/etc/elogind/logind.conf` is used when slinit's own file is
absent, so a machine migrating off elogind needs no copying.

Drop-ins work as under systemd: a `*.conf` in `/etc/slinit/logind.conf.d/`
(or `/run/…`, `/usr/local/lib/…`, `/usr/lib/…`, and the same under
`elogind/`) is applied after the main file, in file-name order, so a
package can ship `/usr/lib/slinit/logind.conf.d/50-vendor.conf` and an
administrator override it by writing the same name under `/etc`, or mask
it with a symlink to `/dev/null`. `slinit-logind --debug` logs which files
it read.

A laptop driving an external monitor counts as docked, as under systemd,
so with the file above closing its lid does nothing:
`HandleLidSwitchDocked=` (default `ignore`) applies instead. To have a
docking station count with nothing plugged into it, tag a device built
into it in a udev rule (since 4.22.0), here by its USB ids:

```
# /etc/udev/rules.d/90-dock.rules
ACTION!="remove", SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ATTR{idVendor}=="17ef", ATTR{idProduct}=="30a9", TAG+="docked"
```

A lid that is closed while a lid action is held back is not forgotten: one
closed inside the holdoff window (`HoldoffTimeoutSec=`, 30 s after
start-up and after each resume), while docked, or while another program's
`handle-lid-switch` lock was held is acted on when the holdoff ends, the
dock is unplugged or the lock goes. The handlers (`HandleLidSwitch=`,
`HandlePowerKey=` and the rest) also take `sleep`, `kexec` and
`soft-reboot`; `sleep` performs the first of `SleepOperation=` that
sleep.conf allows and the machine supports (the default is `suspend`).
`KEY_POWER2` counts as a power key. A `handle-*` lock only holds a key or
the lid back while its holder's session is in the foreground.

### The machine should suspend (or lock) when nobody uses it

That is `IdleAction=` in the same file:

```ini
[Login]
IdleAction=suspend
IdleActionSec=20min
```

"Nobody uses it" means every session that someone sits in front of is
idle: a desktop says so itself (GNOME, KDE and `xss-lock` report idleness
to logind), and a text console is idle `IdleActionSec` after its last
keystroke (or `StopIdleSessionSec`, if that is shorter; an ssh login is
judged by its leader's terminal the same way). Idle is worked out when it
is asked, so `IdleHint` of a text console is not stale even with
`IdleAction=` unset. A machine with nobody logged in counts as idle too. A video
player or a presentation tool holding a `block` lock on `idle` keeps it
from counting at all, and the action runs once per idle period, so a
laptop that wakes up still idle gets another full `IdleActionSec` first.
`loginctl list-sessions` shows each session's IDLE column.
`StopIdleSessionSec=` logs out a session idle that long instead.

### Hibernate is offered but does not work here

Take it off the menu in `/etc/slinit/sleep.conf` (elogind's
`/etc/elogind/sleep.conf` is read when it is absent), or in a drop-in
such as `/etc/slinit/sleep.conf.d/50-no-hibernate.conf`:

```ini
[Sleep]
AllowHibernation=no
```

`CanHibernate`, `CanHybridSleep` and `CanSuspendThenHibernate` then say
`na`, which is what desktops hide the button on, and the calls are
refused. `HibernateDelaySec=` sets how long suspend-then-hibernate stays
suspended before the RTC alarm wakes the machine to hibernate (two
hours by default).

### The screen does not lock when the machine suspends

The locker listens for logind's `PrepareForSleep` signal, so this means
either nothing is suspending through logind, or no locker is running.

`slinitctl suspend` goes through logind by default, so it does lock. The
exception is `slinitctl suspend --no-coordination`, which is the
low-level door straight to PID 1: the sleep hook still runs either side,
but no signal is emitted and no inhibitor is consulted, so nothing locks.
Use that one for testing a hook. `freeze` and `standby` always take the
direct path, because `org.freedesktop.login1` has no method for them —
the command tells you so on stderr.

To see whether the handshake is happening at all:

```sh
gdbus monitor --system --dest org.freedesktop.login1 | grep -i preparefor
```

Then suspend. Two lines, `true` then `false`, mean logind is announcing
it. None means the suspend went around it.

### Something is stopping the machine from suspending

```sh
loginctl list-inhibitors
# without loginctl:
slinit-inhibit --list
```

A `block` lock on `sleep` refuses a suspend outright, and the error names
the holder and its pid. A `delay` lock only buys time — up to
`InhibitDelayMaxSec`, five seconds by default — and then the sleep
proceeds whether the holder let go or not, deliberately: a locker that
crashed holding one must not keep a lid-shut laptop awake.

A lock lasts until the file descriptor its holder was given is closed.
There is no release command, so a stuck lock means a stuck process; kill
it and the lock goes with it. The locks survive a restart of
`slinit-logind` (they are FIFOs with state files in
`/run/slinit-logind/inhibitors`, and a restarted daemon takes back those
whose holder still has the descriptor), so a screen locker's delay lock
is still honoured after the supervisor restarts the daemon.

The devices a compositor holds survive it too if the daemon's service has
`file-descriptor-store-max = 256` (since 4.22.0). Set it: without it, a
session that was open when `slinit-logind` restarted keeps reading its
keyboards from the background.

Taking a lock asks polkitd (`org.freedesktop.login1.inhibit-*`), as
systemd-logind does, so a rule can refuse a user a `handle-power-key` lock;
with no polkitd on the bus the built-in defaults decide, and when polkitd
is there but fails or does not answer within 25 seconds the call is
refused rather than let through. The same holds for the power, sleep and
scheduled-shutdown calls.

### Boot got slower and I want to see where

`slinitctl analyze time` ranks services by how long each took, which
answers "what is slow". It cannot answer "what was everything else
waiting for" — for that, `slinitctl analyze plot > boot.svg` draws the
same data as a timeline, one lane per service, and open it in a browser.

Read it by where bars *start*, not by how wide they are. A wide bar is a
slow service. A bar that starts late is a service that was ready and
blocked, and the thing that ends just before it is usually what it was
blocked on. `slinitctl analyze critical-chain` then names that sequence
in text.

The bar covers the wait too: it runs from the moment slinit asked the
service to start, which is before its dependencies were satisfied. That
is deliberate and matches what `analyze time` reports as one number, so
a service that does nothing slowly still shows a wide bar when it spent
the time queued behind something else.

Only the boot window is drawn. Anything started after the boot target
came up is a restart or an operator action; it is counted in the header
rather than plotted, because a service restarted a week into uptime
would otherwise compress the whole boot into one pixel.

### The boot stopped at a box asking me to press a letter

That is one of three rescue prompts, and the title line says which:

| Title | What happened | What to press |
|---|---|---|
| `BOOT FAILURE — cannot continue` | No boot service could be loaded at all — usually a typo in a name, or a missing file | `s` for a shell to fix it, then `c` to retry without rebooting |
| `BOOT COLLAPSE — all services stopped` | Everything that was up has gone down | `s` to restart the boot sequence, `e` to start the recovery service |
| `BOOT DEBUGGER — Ctrl-B intercepted` | You pressed Ctrl-B during boot; nothing is wrong | `c` to carry on, `f` to force-fail whatever is stuck |

All three also take `r` to reboot and `p` to power off, act on a single
keypress with no Enter, and auto-act if you say nothing — the countdown
row says what and when, which is a reboot for the first two and
*continue* for the debugger. `Ctrl-D` is an alias for continue and
`Ctrl-B` for the shell, so the same fingers work as in a bootloader.

The errors are printed in red inside the box. If the console is showing
no colour, either `TERM=dumb` or `EINFO_COLOR=no` is set, or the output
is not going to a terminal at all.

The shell you get from `s` is `sulogin`, which asks for the root
password before handing over, because physical console access is not the
same thing as a trusted user. On an image without `sulogin` there is no
shell, unless `slinit.passwordless-shell` is on the kernel command line:
then it is the first of `bash` and `sh` that exists, with no password.
`bash` is preferred over `sh` because
busybox `ash`'s line editor sends cursor-position queries on a serial
console and the replies land on its own stdin as stray commands. It runs
on the console with the boot frozen behind it. Exit it and the
prompt comes back. This is the one place to fix a service description
without install media — the file you need is under `/etc/slinit.d/`, and
`slinit-check <name>` will tell you whether your fix parses before you
press `c`. It takes the service's name, not its path.

### Where did my service's output go?

`slinit-journalctl -u X`. If the service sets `log-type = buffer`, output
goes to a per-service ring buffer instead — `slinitctl catlog X`. With
`log-type = file` it goes to the path in `logfile =`.

A program that logs through syslog(3) — sudo, login, su, dhcpcd — is
found by its name instead: `slinit-journalctl -t sudo`. slinit serves
`/dev/log` itself when no syslog daemon does (`--syslog-socket`).

### What happened during the last shutdown?

`slinit-journalctl -b -1` shows the previous boot, and its last lines
are the shutdown. The log daemon should run with `options = stops-last`
(slinit-services sets it), so it records the other services going
down; what comes after it stops — its own dependencies, the final
SIGTERM sweep — slinit writes itself into a `shutdown-*.journal` file
in the same directory, which `-b -1` shows as the boot's last entries.
A shutdown that sat out the 90-second emergency timeout says which
services it was waiting for there.

---

## See also

- [README](../README.md) — what slinit is, how to install it, and the
  index to everything else.
- [slinit-service(5)](man/slinit-service.5.md) — the service
  description format, directive by directive, with `(since X.Y.Z)`
  markers.
- [slinitctl(8)](man/slinitctl.8.md) — every subcommand and its exact
  semantics.
- [slinit(8)](man/slinit.8.md) — PID 1 behaviour, kernel command line,
  foreign service formats.
- [slinit-systemd-convert(8)](man/slinit-systemd-convert.8.md) — the
  unit converter.
- [Moving from elogind](elogind-migration.md) — replacing elogind with
  slinit-logind on a running system.
- [configuration.md](configuration.md) and [tools.md](tools.md) —
  worked examples and the companion-tool index.
- [`demo/`](../demo/README.md) — a QEMU VM with more than 50 services covering most
  directives, including a stock nginx unit run straight from
  `/etc/systemd/system`.
