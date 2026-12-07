# Moving from elogind to slinit-logind

`slinit-logind` answers `org.freedesktop.login1`, the D-Bus interface
desktops, display managers, polkit and `loginctl` talk to, as elogind and
systemd-logind do. This page is for an administrator replacing elogind on
a running system: what carries over untouched, what has a slinit name,
and what behaves differently on purpose. The reference is
[slinit-logind(8)](man/slinit-logind.8.md).

## What carries over without editing

| elogind | slinit | Notes |
|---|---|---|
| `/etc/elogind/logind.conf` | read as is | `/etc/slinit/logind.conf`, when present, is read instead |
| `/etc/elogind/sleep.conf` | read as is | `/etc/slinit/sleep.conf` wins when present |
| `logind.conf.d/*.conf`, `sleep.conf.d/*.conf` under `/etc/elogind`, `/run/elogind`, `/usr/local/lib/elogind`, `/usr/lib/elogind` | read as is | merged with slinit's own `…/slinit/*.conf.d/`, systemd's precedence; `/etc` masks `/usr/lib` by file name |
| `/etc/elogind/system-sleep/*`, `/usr/libexec/elogind/system-sleep/*` (Void), `/usr/lib/elogind/system-sleep/*` | run by PID 1 around every sleep | `script pre\|post suspend\|hibernate\|hybrid-sleep`; also systemd's directories, and slinit's own `/etc/slinit/sleep-hook` |
| `/etc/elogind/system-shutdown/*`, `/usr/libexec/elogind/system-shutdown/*` (Void), `/usr/lib/elogind/system-shutdown/*` | run by PID 1 right before the reboot syscall | `script halt\|poweroff\|reboot\|kexec` |
| `/var/lib/elogind/linger/USER` | still honoured | new lingering goes to `/var/lib/systemd/linger`; `disable-linger` clears both |
| `pam_elogind.so` | works | `pam_slinit.so` from slpam is the native module |
| `libelogind.so` (`sd_login_*`) | works against the same `/run/systemd/{sessions,users,seats}` records | slpam's `libslinit-login` replaces it |
| polkit rules for `org.freedesktop.login1.*` | apply | the policy file declares systemd's action ids and defaults, the ten `inhibit-*` ones and `set-wall-message` included (since 4.15.0: `Inhibit` and `SetWallMessage` ask polkitd now) |
| — | `io.systemd.Login` over Varlink (since 4.11.0) | elogind has none; `pam_slinit.so` and systemd's `pam_systemd.so` register there first, without dbus-daemon in the path |
| — | `io.systemd.Shutdown` and `io.systemd.service` over Varlink (since 4.15.0) | elogind has none; the shutdown methods are root's only, as polkitd is asked about bus names, not Varlink peers (systemd lets polkit decide for anyone) |

Both daemons own the same bus name, so stop elogind before starting
`slinit-logind` (`slinitctl start logind` with slinit-services), and keep
elogind's D-Bus activation file out of the way, or the bus may start it
again on the first call.

## Tools with a slinit name

| elogind / systemd | slinit |
|---|---|
| `loginctl` | `slinit-loginctl` (usually installed as `loginctl`) |
| `elogind-inhibit` / `systemd-inhibit` | `slinit-inhibit` |
| `systemd-detect-virt` | `slinit-detect-virt` |
| `systemd-cat` | `slinit-cat` |
| `coredumpctl` | `slinit-coredumpctl` (with `slinit-coredump` as `kernel.core_pattern`) |
| `loginctl suspend` / `poweroff` / `reboot` ... (elogind) | the same verbs in `slinit-loginctl` (since 4.6.0), with `-i`, `--when`, `--firmware-setup` |
| `systemctl suspend` / `hibernate` / `hybrid-sleep` | `slinitctl suspend [mem\|disk\|hybrid]`, which goes through login1 |
| `shutdown +10` | the same; the schedule lives in PID 1 and `loginctl`/desktops see it as `ScheduledShutdown` |

## Differences on purpose

These are choices, each explained where the setting is documented.

- **Every key, lid and idle handler defaults to `ignore`.** systemd and
  elogind power off on the power key and suspend on lid close out of the
  box. Turning that on would change what the hardware does on upgrade;
  GNOME and KDE handle the keys themselves when logind says `ignore`. Set
  `HandlePowerKey=`, `HandleLidSwitch=`, `IdleAction=` to opt in.
- **`SleepOperation=` defaults to `suspend`** (since 4.15.0), not
  systemd's `suspend-then-hibernate suspend hibernate`: `Sleep` always
  suspended before, and a machine able to hibernate would otherwise
  start hibernating after `HibernateDelaySec=` on upgrade. Set it to
  systemd's list to get systemd's choice.
- **`RemoveIPC=` defaults to `no`.** On slinit a user's instance can
  outlive the session without lingering; removing its shared memory at
  logout would break it. `KillUserProcesses=` defaults to `no` as well.
- **`Session.SetBrightness` needs a local seat.** systemd lets a session
  without a seat (an ssh login) dim the console; slinit does not.
- **Scheduled shutdowns are PID 1's.** `ScheduleShutdown` hands the
  schedule to slinit's own scheduler, so `slinitctl shutdown --status`,
  the wall messages and `/run/nologin` are one mechanism. The `dry-*`
  types are refused; `slinitctl shutdown -k` only warns. slinit-logind
  still announces it: `PrepareForShutdown` and the wait for delay locks
  come `InhibitDelayMaxSec` before the time, so the shutdown itself
  happens at the time asked (systemd starts the handshake at it).
- **Block locks bind root too**, as in systemd 257 and later: a
  *block* inhibitor refuses a power-off, reboot or sleep asked of
  logind by anyone, unless the caller asks to skip inhibitors
  (`loginctl -i`). Older elogind let root through.
- **The user service manager is slinit's.** Since 4.8.0 `slinit-logind`
  starts the slinit service `user-manager@<uid>` at a user's first
  session, where the system provides the `user-manager` template, and
  stops it `UserStopDelaySec=` after the last logout unless the user
  lingers (a user's JSON record, `stopDelayUSec`, overrides the delay
  since 4.11.0). It still answers the `org.freedesktop.systemd1` calls
  desktops make at session start without starting units. (This page
  said, until 4.11.0, that there was no user service manager and that
  `UserStopDelaySec=` was not supported; both were out of date since
  4.8.0.)
- **Lingering does not exempt a user from `KillUserProcesses=yes`**, as
  in systemd. elogind exempts lingering users, so a tmux or screen that
  survived logout there is ended here; exempt the user with
  `KillExcludeUsers=`, or `"killProcesses": false` in their record.
- **A polkitd that fails refuses the call; only an absent one falls back
  to the built-in rule** (since 4.15.0), as in systemd. With polkitd on
  the bus, an error from it, or no answer in 25 seconds, is `AccessDenied`
  for the power, sleep, scheduled-shutdown, boot-loader, `Inhibit` and
  `SetWallMessage` calls, and `Can*` says `no`; before, the built-in rule
  let a local active user through after any failure. A policy file that is
  not installed makes polkitd fail on the unknown action, so install it.
- **Inhibitor locks survive a restart of `slinit-logind`** (since 4.15.0):
  each is a FIFO and a state file under `/run/slinit-logind/inhibitors`,
  and a restarted daemon reloads the locks whose holder still has the
  descriptor, up to `InhibitorsMax=`; before, a restart after a crash
  dropped every lock, a screen locker's delay lock included.
  `Inhibit` with no class in `what` is refused (`InvalidArgs`).
- **A lingering user exists while logged out** (since 4.15.0), with a
  `User` object, a `ListUsers` entry and a `/run/systemd/users/UID`
  record in state `lingering`; any other user stays, `closing`, until
  `UserStopDelaySec=` has run out and then gets `UserRemoved`, instead of
  vanishing at the last logout. `sd_uid_get_state()` and `loginctl
  user-status` therefore see them.
- **Idle hints are computed when read** (since 4.15.0): a text session is
  idle once its terminal was unused for the shorter of `IdleActionSec=`
  (30 min by default) and `StopIdleSessionSec=`, never with both off, so
  `IdleAction=` fires later than the five minutes older versions used; an
  ssh session can now be idle.
- **`TakeDevice` twice on one device is refused** with `DeviceIsTaken`,
  as in systemd and elogind; a compositor that wants a second copy
  `dup()`s the descriptor. The errors slinit-logind raises for a failed
  device open, cgroup or session setup are the errno names sd-bus uses,
  so libseat reads the cause instead of `EIO`.
- **`SuspendByUsing=` and `HibernateByUsing=` take absolute paths**
  (since 4.14.0). elogind looks a bare name up in `PATH`; here a name
  that is not an absolute path is reported at load and left out, and
  PID 1, which runs the program between its sleep hooks, runs only one
  that is root's and writable by no one else. Write
  `SuspendByUsing=/usr/sbin/s2ram`, not `s2ram`.
- **`HandleNvidiaSleep=yes` tells the driver around the sleep hooks,
  not between them and the kernel write** (since 4.14.0), where
  systemd's NVIDIA services do it, and refuses a sleep the driver does
  not answer within 60 seconds.

## Not supported

| Setting or call | Why |
|---|---|
| `AllowSuspendInterrupts=`, `AllowPowerOffInterrupts=` and the `Broadcast*` keys (elogind) | a hook cannot cancel a sleep or a shutdown: an inhibitor lock is the interface for that; `=yes` and the `Broadcast*` keys are reported at load as having no effect (since 4.14.0) |
| `AttachDevice`, `FlushDevices` | multi-seat assignment is not implemented; every device belongs to `seat0` |

## Checking the switch worked

```sh
slinitctl status logind                       # the daemon, and its last log lines
loginctl list-sessions                        # IDLE and SINCE are live
loginctl show-session -p Type -p Active -p IdleHint $XDG_SESSION_ID
slinit-inhibit --list
loginctl show-session | grep -E 'Handle|IdleAction|Docked'   # no id: the manager, what logind.conf set
```

`slinit-logind --debug` logs every D-Bus call it serves to
`/var/log/slinit-logind.log`, which is the quickest way to see what a
desktop asks of it.
