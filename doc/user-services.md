# User services

A user instance of slinit (`slinit --user`, or `-u`) supervises one
user's services, as `systemd --user` does: a desktop session's audio
server, its D-Bus session bus, a sync client, an agent. This guide is
the operator's view of it. The reference is *User instances* in
[slinit(8)](man/slinit.8.md), and [slinit-logind(8)](man/slinit-logind.8.md)
for how the instance is started per user.

## Starting the instance

Three ways, from most to least integrated:

1. **slinit-logind starts it**, as systemd-logind starts `user@UID.service`:
   for the user's first session, stopped `UserStopDelaySec` after the
   last, kept for a lingering user (who is a user to logind, listed by
   `loginctl list-users` as `lingering`, even when logged out; since
   4.15.0). It runs the system's `user-manager`
   service template as `user-manager@UID`. A template that gives the
   instance a delegated cgroup lets it make slices for its services, as
   systemd's user manager does:

   ```ini
   # /etc/slinit.d/user-manager
   type = process
   run-as = $1
   slice = user.slice
   delegate = memory pids cpu io
   command = /usr/bin/env XDG_RUNTIME_DIR=/run/user/$1 /usr/bin/slinit --user
   ```

   With `delegate`, slinit chowns the cgroup's `cgroup.procs`,
   `cgroup.subtree_control` and `cgroup.threads` to the user. The
   instance moves itself into an `init.scope` child (cgroup v2 forbids a
   cgroup holding processes from handing controllers to its children)
   and makes each service's `slice` under its own cgroup. Without a
   delegated cgroup it logs that once at start, ignores `slice`, and its
   services share its cgroup.

2. **A session manager starts it**: turnstile, or a session script that
   runs `slinit --user &` early.

3. **By hand**, for testing: `slinit --user -p /tmp/me.sock`, then
   `slinitctl -p /tmp/me.sock ...`.

The instance needs a `boot` service: the user's own in
`~/.config/slinit.d/boot`, or the system's in `/etc/slinit.d/user` or
`/usr/lib/slinit.d/user` (`type = internal` is enough). It exits when it
finds none.

## Where services come from

- Native descriptions: `~/.config/slinit.d`, `$XDG_RUNTIME_DIR/slinit.d`
  (what `slinitctl --user run` writes), `/etc/slinit.d/user`,
  `/usr/lib/slinit.d/user`, `/usr/local/lib/slinit.d/user`.
- systemd user units, when no native description has the name: the user
  unit search path, `~/.config/systemd/user` first and
  `/usr/lib/systemd/user` last, with their drop-ins and their `.socket`,
  `.timer` and `.path` units. Specifiers are the user's (`%t` is
  `$XDG_RUNTIME_DIR`, `%h` the home directory, `%S` `~/.local/state`),
  as are the roots of `RuntimeDirectory=`, `StateDirectory=` and the
  like. A user instance never resolves a system unit or an init.d script.
- An alias is its unit: `dbus.service`, a link to `dbus-broker.service`,
  loads and starts `dbus-broker`, and `Requires=dbus.service` reaches it.

Nothing is started just because it is installed. A unit runs once it is
named: by the `boot` service's graph, by a dependency, or by
`slinitctl --user start`. `slinitctl --user enable NAME` adds it to
`boot`, which is what `WantedBy=default.target` asks for.

## A worked example

On a machine whose packages ship PipeWire's user units:

```console
$ slinitctl --user start pipewire
Service 'pipewire' started.
$ slinitctl --user list
[[+]     ] boot
[[+]     ] pipewire (pid: 1420307)
[{+}     ] dbus-broker (pid: 1420300)
```

`pipewire.service` is read with `pipewire.socket` (its two sockets are
opened by slinit and passed in), its `Requires=dbus.service` loads
`dbus-broker` through the alias, with `dbus-broker.service.d`'s drop-in,
and `dbus-broker` reports ready with `sd_notify` before PipeWire starts.
`slinitctl --user enable pipewire` makes it start with the instance.

What does not carry over is reported when the unit loads, in the
instance's log and by `slinitctl --user cat NAME`: `Before=basic.target`
and other target orderings, for instance, since slinit has no targets.

`dbus.socket` publishes the bus with
`ExecStartPost=systemctl --user set-environment DBUS_SESSION_BUS_ADDRESS=...`,
and `gcr-ssh-agent.socket` its agent's `SSH_AUTH_SOCK` the same way.
slinit runs no `systemctl`; it reads that line as `socket-set-environment`
(since 4.14.0) and sets the variable in the instance itself when it opens
the socket, so the services started after it find the bus. Before
4.14.0 a session had to set it by hand
(`slinitctl --user set-environment DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus`).

## Variables for every service

`*.conf` files in `~/.config/environment.d`, `/etc/environment.d`,
`/run/environment.d`, `/usr/local/lib/environment.d` and
`/usr/lib/environment.d` set variables for all services of the instance, as
for `systemd --user` (since 4.23.0; slinit(8), FILES):

```ini
# ~/.config/environment.d/60-paths.conf
PATH=$HOME/.local/bin:$PATH
XDG_DATA_DIRS=/opt/foo/share:${XDG_DATA_DIRS:-/usr/local/share:/usr/share}
```

They are read when the instance starts.

## The session's environment

Graphical sessions hand their variables to the user instance before they
start their services, as they do with systemd:

```console
$ slinitctl --user import-environment DISPLAY WAYLAND_DISPLAY XDG_CURRENT_DESKTOP 'XDG_SESSION_*'
```

Names may be globs. Put the line in the session's startup, after the
variables are known.

`dbus-update-activation-environment --systemd`, gnome-session and
plasma call `org.freedesktop.systemd1.Manager.SetEnvironment` on the
session bus instead, which the instance does not serve itself. Since
4.14.0, `slinit-systemd1-env` (slinit-systemd1-env(8)) answers those
environment methods for it, and nothing else of systemd's interface. It
is opt-in, a service of the instance:

```ini
# ~/.config/slinit.d/systemd1-env
type = process
command = /usr/bin/slinit-systemd1-env
restart = yes
depends-on: dbus
```

with `waits-for: systemd1-env` added to the instance's `boot`.

Every service of the instance inherits its whole environment, imported
variables included. A user unit's `PassEnvironment=` is left out, with a
note, as systemd's user manager passes its whole environment whatever
the unit says; in the system instance it becomes `inherit-environment`.

## Looking at a service

```console
$ slinitctl --user status pipewire     # state, its processes, its last log lines
$ slinitctl --user status              # the instance: state, failed services, boot time
$ slinitctl --user catlog NAME         # a log-type = buffer service's output
$ slinitctl --user log-level debug     # the instance's own log, more verbose, now
$ slinitctl --user edit NAME          # its description, checked before it is installed
```

To change a packaged user unit, put a drop-in in
`~/.config/systemd/user/NAME.service.d/`: `edit` would replace the
packaged file, which a user cannot write, and `edit --overlay` refuses
a systemd unit. A native description's overlay (`edit --overlay`) is
the user's own: a user instance reads its overlays from
`$XDG_CONFIG_HOME/slinit.conf.d` (`~/.config/slinit.conf.d`), not the
system's `/etc/slinit.conf.d` (since 4.14.0).

A user can also look at the system's services:
`slinitctl --system list` (and `status` with no service) asks the
system manager's read-only socket and shows names and states, without
PIDs.

## Limits

- Sandboxing that needs mount namespaces (`ProtectSystem=`,
  `PrivateTmp=` ...) needs privileges an unprivileged instance does not
  have; systemd's user manager uses user namespaces for it. Such a unit
  may fail to start under a user instance.
- `SupplementaryGroups=`, `SocketUser=`/`SocketGroup=` are kept as
  written and fail at start when the user may not use them, as they can
  under systemd.
