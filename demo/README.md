# slinit QEMU Demo

Reproducible QEMU environment for testing slinit as PID 1 with Alpine Linux.

## Quick Start

```bash
./build.sh    # Download Alpine, compile slinit, create initramfs
./run.sh      # Boot QEMU with slinit as init
```

### Boot modes

`run.sh` translates its flags into kernel-cmdline keys, so each one
exercises the same path a real machine would take:

| Flag | Kernel cmdline | What it gets you |
|------|----------------|------------------|
| `--rescue` | `slinit.rescue` | Boot to the rescue target instead of the full graph. |
| `--emergency` | `slinit.emergency` | Straight to an emergency shell; no services start. |
| `--debug-shell` | `slinit.debug-shell` | A shell on a spare console alongside the normal boot. |
| `--crash-shell` | `slinit.crash-shell` | Drop to a shell if the boot cascade fails, instead of the recovery prompt. |
| `--confirm-spawn` | `slinit.confirm-spawn` | Ask `[y/n]` before every fork+exec. Slow, but it names the service that misbehaves. |
| `--debug` | `slinit.debug` | Debug-level logging; turns the boot console off so the full stream is visible. |
| `--log-level=`*L* | `slinit.log-level=`*L* | Set the level without the other debug side effects. |
| `--panic-after=`*N* | `slinit.panic-after=`*N* | Panic the kernel *N* seconds in — for testing what a watchdog sees. |
| `--persist` | — | Attach a virtio disk so the journal survives a reboot. See `persist-journal-mount` below. |
| `--no-monitor` | — | Serial on stdio with no QEMU monitor. Leave with `poweroff` from inside, or kill qemu elsewhere. |

## Requirements

- Go 1.25+
- `qemu-system-x86_64`
- `curl`, `cpio`, `gzip`
- KVM recommended (falls back to software emulation)

### KVM stability caveat on hybrid CPUs and nested virt

On Intel hybrid architectures (Meteor Lake / Core Ultra 100 series and
newer — P + E + LP-E cores) or when running inside another hypervisor
(VirtualBox, VMware, Hyper-V → QEMU/KVM), the demo guest may crash
during initramfs decompression or shutdown with a kernel Oops
(`inflate_fast` page fault, `0xCC` poison in registers, NX-protected
page execution). This is not slinit — it's a KVM feature-passthrough
edge case where CPU capabilities advertised via `-cpu host` behave
differently than the guest kernel expects.

Workarounds, in order of preference:

- **`-cpu kvm64`** — restrict QEMU to a minimal x86_64 baseline CPU.
  Keeps KVM acceleration, masks off the problematic feature bits.
  Recommended for hybrid-CPU hosts and nested-virt setups.
- **Drop `-enable-kvm`** — fall back to TCG (software emulation).
  10-30× slower but works everywhere. Useful as a last resort.

Bare-metal hosts on non-hybrid CPUs (older Intel, AMD Zen, server
SKUs) and cloud runners are unaffected; the default QEMU invocation
works as-is.

## Demo Services

| Service       | Type      | Description                                    |
|---------------|-----------|------------------------------------------------|
| boot          | internal  | Boot milestone (system-init + all-services + tty) |
| all-services  | internal  | Aggregate milestone: waits-for every demo workload |
| system-init   | scripted  | Mounts /proc, /sys, /dev, /dev/pts             |
| tty           | process   | Interactive shell on console (starts after all-services) |
| hello         | process   | Echo loop with log buffer                      |
| ticker        | process   | Periodic timestamp output (alias: my-ticker)   |
| trigger-test  | triggered | Externally triggered service. Fired at boot by `trigger-autofire` so the default list shows it STARTED — stop / start / trigger by hand to see the STARTING state |
| trigger-autofire | scripted | Runs `slinitctl trigger trigger-test` once after system-init so operators don't have to fire the trigger by hand every boot |
| dep-a         | internal  | Dependency chain leaf                          |
| dep-b         | internal  | Dependency chain middle (waits-for dep-a)      |
| dep-chain     | internal  | Dependency chain root                          |
| restarter     | process   | Auto-restart on failure demo                   |
| cpu-pinned    | process   | CPU affinity demo (pinned to CPUs 0-1)         |
| hello-logged  | process   | Pipe logging producer (log-type=pipe)          |
| logger        | process   | Pipe logging consumer (consumer-of)            |
| env-demo      | process   | Environment variable substitution + env-file   |
| graceful-stop | process   | Stop-command demo (graceful cleanup on stop)    |
| cron-demo     | process   | cron-command periodic task (fires every 10s)   |
| shared-log    | process   | SharedLogMux central logger (writes /run/shared-log.txt) |
| app-one       | process   | Producer into shared-log (shared-logger)       |
| app-two       | process   | Producer into shared-log (shared-logger)       |
| runit-svc     | process   | Runit-feature bundle: ready-check + pre-stop-hook + control-command + env-dir + lock-file + finish-command |
| vtty-svc      | process   | Virtual TTY demo (`slinitctl attach vtty-svc`) |
| hello-initd   | scripted  | `/etc/init.d/hello-initd` auto-detected via LSB headers, sources `/etc/rc.conf` + `/etc/conf.d/hello-initd` |
| slinit-mount  | process   | Autofs lazy-mount daemon                       |
| recovery      | process   | Emergency shell after boot failure             |
| template-worker | process | Service template with `$1` arg substitution (`slinitctl start template-worker@alpha`) |
| reuseport-worker | process | N workers sharing one TCP port via `socket-reuseport` (`slinitctl start reuseport-worker@1`) |
| logfile-demo  | process   | File logging with rotation + regex filtering   |
| bgprocess-demo | bgprocess | Self-backgrounding daemon with pid-file tracking |
| extra-actions | process   | Custom actions via extra-command / extra-started-command |
| guard-demo    | process   | Pre-start guards (required-files, required-dirs) |
| rlimit-demo   | process   | Resource limits (rlimit-nofile, nice, oom-score-adj, ioprio) |
| cgroup-demo   | process   | Cgroup v2 resource limits (memory, pids, cpu-weight) |
| cgroup-worker | process   | Cgroup v2 CPU/memory isolation (cpu-max, memory-low, cpuset-cpus) |
| backoff-demo  | process   | Progressive restart delay (restart-delay-step + cap) |
| socket-demo   | process   | Socket activation (LISTEN_FDS, socket-listen)  |
| namespace-demo | process  | PID + mount namespace isolation                |
| stop-timeout-demo | process | SIGTERM → SIGKILL escalation (stop-timeout=3) |
| healthcheck-demo | process | Health check with unhealthy-command callback   |
| chain-a       | scripted  | chain-to demo (auto-starts chain-b on stop)    |
| chain-b       | scripted  | chain-to target (started by chain-a)           |
| include-demo  | process   | @include directive (config split across files)  |
| sandbox-demo  | process   | Privilege drop (run-as, working-dir, new-session, close-stdin) |
| sysctl-demo   | scripted  | `slinit-sysctl` applies `/etc/sysctl.d/*.conf` — before/after `/proc/sys` values in log |
| svc-value-demo | process  | OpenRC per-service key=value store (`service_set_value`/`service_get_value`); stop-command reads back the persisted values |
| ssd-demo      | scripted  | `slinit-start-stop-daemon --start --background --make-pidfile` supervises a `sleep 300`; stop-command uses `--retry TERM/2/KILL/2` |
| supervise-demo | scripted | `slinit-supervise-daemon --verbose` respawn loop with 500ms delay + 200ms step (cap 5s); child counter file ticks up each iteration; `/tmp/slinit-supervise-daemon.err` captures the detached supervisor's log |
| einfo-demo    | scripted  | Walks every einfo applet (einfo/ewarn/eerror/ebegin/eend/veinfo/eval_ecolors) — colour output visible via `slinitctl catlog einfo-demo` |
| openrc-initd-demo | scripted | `/etc/init.d/openrc-initd-demo` OpenRC-style: `#!/sbin/openrc-run` shebang, `depend() { need X; after Y; }` extracted by the sandbox parser |
| journal-demo  | process   | `slinit-journald` persistent daemon (Phase B binary format + FSS sealing; writes `/run/slinit-journal/*.journal` with `.jsonl` fallback via `--format=jsonl`). Try `slinit-journalctl -n 20` / `-f` / `-u hello` / `-o json` / `--list-boots` from the demo shell; add `--file /run/slinit-journal/*.journal --verify` to walk the FSS TAG chain. FSS key at `/etc/slinit/journal-key` (minted at initramfs-build time). The `journalctl` name is a symlink to `slinit-journalctl` for muscle-memory compat. |
| persist-journal-mount | scripted | Formats + mounts the virtio disk `/dev/vda` that `demo/run.sh --persist` provisions, so journal writes land on a persistent backing store instead of tmpfs. Manual (`manual=yes`), fires only when `--persist` is passed. Multiple `demo/run.sh --persist` invocations accumulate boots in `slinit-journalctl --list-boots`. |
| factory-mode-demo | process | finit-parity `condition-boot-cond` demo: only starts when the kernel cmdline carries `slinit.cond=factory` (or a comma list including `factory`). Boot without the flag → service STOPPED; boot with `slinit.cond=factory` on the kernel cmdline → service STARTED with a marker line on the console. |
| tty-autoconsole | process | finit-parity `tty-path = @console` demo: the sentinel resolves at start time to the last entry in `/sys/class/tty/console/active` (the same tty `/dev/console` redirects to). `manual=yes` so it doesn't fight the interactive `tty` service; run `slinitctl start tty-autoconsole` to see it print the resolved device. |

`/etc/slinit/hooks.d/` also ships two operator-hook examples: `system-up/50-hello` fires when the boot service reaches STARTED, `system-down/50-goodbye` fires at the top of shutdown before teardown. Both are trivial `echo` scripts that surface a marker line on the console so the hook mechanism is visible without editing anything.

`/etc/rc.local` ships as a trivial marker script too (finit-parity for the legacy SysV/Debian/Alpine one-shot escape hatch). Fires at end-of-boot after the `system-up` hook point — look for the `[rc.local] fired ...` line right after the modern hook marker.

## nginx, from a systemd unit

`nginx` is not a slinit service file. It is
`/etc/systemd/system/nginx.service`, a stock unit in the shape a
distribution ships one — `Type=forking` with a `PIDFile`, `ExecReload`,
`RuntimeDirectory` and a hardening block — and slinit reads it directly.
Nothing is converted to a file first.

```sh
slinitctl status nginx          # bgprocess; PID read from the pidfile
wget -qO- http://127.0.0.1/     # served from /var/lib/nginx/html
slinitctl reload nginx          # re-reads the unit; does NOT run ExecReload
cat /etc/systemd/system/nginx.service
```

Naming it in `all-services.d/nginx` is what makes slinit look for it.
The systemd fallback resolves names; it never enumerates a directory,
so a unit nothing asks for never runs. A native description in
`/etc/slinit.d` would win over the unit, and only `.service` loads —
timers, sockets and targets map onto other slinit facilities.

`slinitctl reload` re-reads the service description; it is not
`systemctl reload`. `ExecReload` is a command to run, while slinit's
reload of a running daemon is a signal (`slinitctl reload-signal` with a
`reload-signal =` directive), so the unit's `ExecReload` is reported as a
note and dropped. A native description for nginx could carry
`reload-signal = HUP`.

`slinit-systemd-convert /etc/systemd/system/nginx.service` prints the
same translation as a file you can edit, plus the notes: `ExecReload` is
dropped, `PrivateDevices` has no slinit equivalent, and
`After=network.target` is dropped because slinit has no targets.

## Interactive Commands

Run these from the shell inside the VM:

```bash
# List all services
slinitctl list

# Boot timing analysis
slinitctl boot-time

# Service status
slinitctl status hello
slinitctl status restarter

# Check status via exit code (for scripting)
slinitctl is-started hello && echo "running"
slinitctl is-failed restarter || echo "not failed"

# View log buffers
slinitctl catlog hello
slinitctl catlog ticker
slinitctl catlog restarter       # shows restart markers
slinitctl catlog cpu-pinned      # cpu-affinity service logs
slinitctl catlog logger          # pipe consumer output
slinitctl catlog env-demo        # env substitution output
slinitctl catlog graceful-stop

# Trigger / untrigger
slinitctl trigger trigger-test
slinitctl list                   # trigger-test now shows [+]
slinitctl untrigger trigger-test # reset trigger flag

# Service lifecycle
slinitctl stop ticker
slinitctl --force stop ticker    # stop with its dependents (a pin still refuses)
slinitctl list
slinitctl start ticker           # marks active (stays running)
slinitctl --pin start ticker     # start and pin in started state
slinitctl wake ticker             # start without marking active
slinitctl release ticker          # unmark active (stop if unrequired)
slinitctl restart hello
slinitctl unpin ticker            # remove start/stop pins

# Stop-command demo (graceful-stop runs cleanup before kill)
slinitctl stop graceful-stop
slinitctl catlog graceful-stop   # see stop-command output
slinitctl start graceful-stop

# Send signal to a service
slinitctl signal HUP hello
slinitctl signal TERM ticker
slinitctl signal USR1 hello

# Pause/continue (SIGSTOP/SIGCONT)
slinitctl pause hello
slinitctl continue hello

# Start once (no auto-restart)
slinitctl once hello

# Reload config (modify /etc/slinit.d/hello, then:)
slinitctl reload hello

# Unload a stopped service from memory
slinitctl stop ticker
slinitctl unload ticker
slinitctl list                   # ticker gone

# Service aliases (provides) -- ticker has "provides = my-ticker"
slinitctl status my-ticker       # found by alias

# Runtime environment management (per-service)
slinitctl setenv hello KEY=VALUE
slinitctl unsetenv hello KEY
slinitctl getallenv hello

# Global environment management
slinitctl setenv-global MY_VAR=test
slinitctl unsetenv-global MY_VAR
slinitctl getallenv-global

# Runtime dependency management
slinitctl add-dep hello depends-on system-init
slinitctl rm-dep hello waits-for dep-a

# Enable/disable (add/remove waits-for dep on boot or enable-via service)
slinitctl enable ticker
slinitctl --from boot enable ticker  # explicit source service
slinitctl disable ticker

# Offline enable/disable (no daemon needed)
slinitctl --offline enable ticker
slinitctl --offline -d /etc/slinit.d disable ticker

# Query dependents and loader info
slinitctl dependents boot
slinitctl query-load-mech
slinitctl query-name hello
slinitctl service-dirs

# SysV init compatibility (alternative to slinitctl shutdown)
init 0                           # poweroff  (sends SIGUSR2 to PID 1)
init 6                           # reboot    (sends SIGTERM to PID 1)
init default                     # start runlevel-default service
init single                      # start runlevel-single service (recovery)

# SysV compat via argv[0] dispatch (symlinks → slinit binary)
halt                             # invokes slinit → ShutdownHalt
poweroff                         # invokes slinit → ShutdownPoweroff
reboot                           # invokes slinit → ShutdownReboot

# OpenRC compat shims (argv-translate over slinitctl)
rc-service hello status          # → slinitctl status hello
rc-update add hello default      # → slinitctl --from runlevel-default enable hello
rc-status default                # → slinitctl graph (full graph, DOT)

# Clean shutdown (exits QEMU due to -no-reboot)
slinitctl shutdown reboot
slinitctl shutdown poweroff
slinitctl shutdown halt
slinitctl shutdown softreboot      # restart slinit without kernel reboot

# Connect to system/user instance explicitly
slinitctl --system list
slinitctl --user list
```

## OpenRC-Compat CLI Tools

The demo VM ships the whole OpenRC compat cluster. Every tool is a
standalone binary; the ones with multiple applets dispatch via
`basename(argv[0])` so symlinks (installed by `build.sh`) work
transparently.

```bash
# --- slinit-sysctl: apply /etc/sysctl.d/*.conf ------------------
slinit-sysctl --verbose /etc/sysctl.d/50-slinit-demo.conf
cat /proc/sys/kernel/printk        # values chosen by the fixture

# --- slinit-binfmt: register /etc/binfmt.d/*.conf --------------
# Alpine's virt kernel lacks binfmt_misc — expect exit 3 with a
# "not available" message. On a kernel that has it, this would
# actually register /etc/binfmt.d/hello-demo.conf.
slinit-binfmt --verbose

# --- slinit-fstabinfo: query /etc/fstab ------------------------
slinit-fstabinfo                        # list every mountpoint
slinit-fstabinfo --blockdevice /home    # UUID / device for /home
slinit-fstabinfo --options /            # raw mount options
slinit-fstabinfo --passno =2            # every entry with pass=2
slinit-fstabinfo --fstype ext4          # ext4 only

# --- slinit-mountinfo: query /proc/mounts ----------------------
slinit-mountinfo                        # reverse-order mountpoints
slinit-mountinfo --fstype /             # what filesystem is /
slinit-mountinfo --fstype-regex '^ext'  # only ext-family mounts
slinit-mountinfo --nonetdev             # every non-_netdev entry

# --- slinit-einfo: pretty status output ------------------------
einfo "starting demo"                    # green "* starting demo"
ewarn "watch out"                        # yellow, to stderr
eerror "kaboom"                          # red, to stderr, rc=1
ebegin "doing thing"; sleep 0.2; eend 0  # "* doing thing ... [ ok ]"
EINFO_VERBOSE=yes veinfo "loud now"      # v* variants gate on this
eval_ecolors                             # dump color escape vars

# --- slinit-svc-value: per-service key=value store -------------
export RC_SVCNAME=svc-value-demo
service_get_value port                   # printed by svc-value-demo
service_set_value note "manual entry"
ls /run/slinit/options/svc-value-demo    # backing files

# --- slinit-shell-var: sanitise for shell identifiers ----------
slinit-shell-var "my-service.d/1"        # → my_service_d_1
name=$(slinit-shell-var "127.0.0.1")
eval "${name}_PORT=8080"

# --- slinit-start-stop-daemon: Debian ssd(8) clone -------------
slinit-start-stop-daemon --status --pidfile /run/ssd-demo/sleeper.pid
slinit-start-stop-daemon --stop --pidfile /run/ssd-demo/sleeper.pid \
    --retry TERM/2/KILL/2

# --- slinit-supervise-daemon: OpenRC supervise-daemon(8) -------
# Started by the supervise-demo scripted service; peek at its state:
cat /tmp/supervise-demo-count            # respawn iteration counter
cat /run/supervise-demo/sup.pid          # supervisor pid
cat /run/supervise-demo/sup.pid.daemon   # currently-supervised daemon
```

## systemd-Compat CLI Tools

Native slinit implementations of the two systemd CLIs operators most
often reach for. Both are pure-Go, no D-Bus, and both are also
installed under their systemd names via symlink so muscle memory
carries over.

```bash
# --- slinit-hostnamectl: systemd hostnamectl(1) parity ---------
hostnamectl                              # status: hostname/os/kernel/hw/fw
hostnamectl --json=short status          # machine-readable snapshot
hostnamectl hostname                     # print current hostname
hostnamectl hostname demo-box            # set static + transient + pretty
hostnamectl --pretty hostname 'Demo VM'  # only PRETTY_HOSTNAME
hostnamectl chassis                      # auto-detects vm inside QEMU
hostnamectl chassis vm                   # persist to /etc/machine-info
hostnamectl deployment production        # tag deployment environment
hostnamectl location 'Bucharest, RO'     # free-form location string

# --- slinit-journalctl: systemd v262 journalctl(1) options (28/28 short, 70/72 long) ---
# See the journal-demo service block above for the full flag menu.
journalctl -n 20                         # last 20 events
journalctl -f                            # follow mode
journalctl --list-boots                  # boots the journal has seen
                                         #   (multi-entry needs ./run.sh --persist
                                         #    + a hard reboot; see below)

# --- slinit-timedatectl: systemd timedatectl(1) parity ---------
timedatectl                              # status: local/UTC/RTC/TZ/NTP
timedatectl show                         # KEY=VALUE property dump
timedatectl --json=short status          # machine-readable snapshot
timedatectl list-timezones | head        # first 10 IANA zones
timedatectl set-timezone Europe/Bucharest
timedatectl set-time '+5min'             # relative offset
timedatectl set-time '2026-08-09 14:30'  # absolute (local TZ)
timedatectl set-local-rtc no             # RTC stays UTC (recommended)
timedatectl set-ntp yes                  # if a time-sync service is installed
```

## Multi-boot journal listing (`./run.sh --persist`)

`./run.sh --persist` attaches a 256 MB raw disk image at
`_output/journal.img` as `/dev/vda`. On first boot the
`persist-journal-mount` service formats it (vfat — Alpine minirootfs's
busybox ships `mkfs.vfat` but not `mkfs.ext4`) and mounts it at
`/var/log/slinit-journal/`. `slinit-journald` then writes its
`.journal` files there instead of the volatile `/run/slinit-journal/`
tmpfs.

Because the image lives on the host filesystem, the journal survives
a hard reboot of the guest (which wipes tmpfs). Combined with
slinit's boot-id regeneration on hard reboot (softreboot keeps the
boot-id, matching systemd behaviour), each hard reboot produces a
new entry in `journalctl --list-boots`.

End-to-end walkthrough:

```bash
# Terminal 1: launch with persistent journal
./run.sh --persist

# Inside the VM (first boot):
journalctl --list-boots                          # 1 entry (current)
slinitctl shutdown reboot                        # hard reboot

# Terminal 1 exits; relaunch:
./run.sh --persist                               # journal.img reused

# Inside the VM (second boot, new boot-id):
journalctl --list-boots
#  -1 <old boot-id> <first-ts>—<last-ts>
#   0 <new boot-id> <first-ts>—<last-ts>
```

Without `--persist`, `--list-boots` only ever shows the current boot
(tmpfs wipes on any restart). Note that `slinitctl shutdown
softreboot` inside the VM keeps the same boot-id by design, so
softreboot doesn't add a new entry even with `--persist` — you need
a full reboot.

To reset the persistent history: `rm _output/journal.img` before the
next `./run.sh --persist`; the next boot will format a fresh disk.

## slinit-check (Config Linter)

Offline and online validation of service configuration files.

```bash
# Offline: check service files from disk
slinit-check                          # checks "boot" in default dirs
slinit-check -d /etc/slinit.d hello ticker
slinit-check --system                 # check all system service dirs

# Online: query running daemon for service dirs and env, then check
slinit-check --online
slinit-check --online hello ticker
slinit-check --online -p /run/slinit.ctl   # explicit socket path
```

## slinit-shutdown / slinit-nuke

Standalone shutdown helpers for emergency or scripted use:

```bash
slinit-shutdown -r               # orderly reboot (via control socket)
slinit-shutdown -p               # orderly poweroff
slinit-shutdown -h               # orderly halt
slinit-shutdown -s               # soft reboot (restart slinit, keep kernel)
slinit-shutdown -k               # kexec reboot (requires preloaded kernel)

# Emergency userspace cleanup (TERM → grace → KILL)
slinit-nuke                      # default 2s grace
slinit-nuke --grace 500ms
slinit-nuke -9                   # skip TERM, SIGKILL immediately
```

## slinit-monitor (Event Watcher)

Runs a command every time a named service changes state, or every time
the global environment changes. A command (`-c`) is required, and in
service mode so is at least one service name.

```bash
# Run a command on each state change of two services (%n=name, %s=status)
slinit-monitor -c 'echo "Service %n changed to %s"' hello ticker

# Also report the current state at startup
slinit-monitor --initial -c 'echo "%n is %s"' hello

# Watch environment changes (%v = the new value)
slinit-monitor --env -c 'echo "%n %s %v"'

# Exit after the first change
slinit-monitor --exit -c 'echo "%n is now %s"' hello
```

## Dependency Graph

```
boot (internal)
├── depends-on: system-init (scripted)
├── depends-on: all-services (internal)
│   ├── depends-on: system-init (scripted)
│   ├── waits-for: hello (process, logbuf) ── depends-on: system-init
│   ├── waits-for: ticker (process, logbuf) ── depends-on: system-init
│   ├── waits-for: dep-chain (internal)
│   │   ├── depends-on: dep-b (internal) ── waits-for: dep-a ── depends-on: system-init
│   │   └── waits-for: restarter (process, restart) ── depends-on: system-init
│   ├── waits-for: cpu-pinned (process, cpu-affinity) ── depends-on: system-init
│   ├── waits-for: hello-logged (process, pipe) ── depends-on: system-init
│   │   └── logger (process, consumer-of) ── depends-on: system-init
│   ├── waits-for: env-demo (process, env-file) ── depends-on: system-init
│   ├── waits-for: graceful-stop (process, stop-command) ── depends-on: system-init
│   ├── waits-for: cron-demo (process, cron-command) ── depends-on: system-init
│   ├── waits-for: shared-log (process, log-type=pipe) ── depends-on: system-init
│   │   ├── app-one (shared-logger) ── depends-on: shared-log
│   │   └── app-two (shared-logger) ── depends-on: shared-log
│   ├── waits-for: runit-svc (process, ready-check + hooks + env-dir + lock) ── depends-on: system-init
│   └── waits-for: vtty-svc (process, vtty=true) ── depends-on: system-init
├── depends-on: tty (process, console) ── depends-on: system-init, after: all-services
└── waits-for: trigger-test (triggered) ── depends-on: system-init
        (stays STARTING until `slinitctl trigger trigger-test`; does not gate the prompt)

hello-initd (scripted, /etc/init.d auto-detect + conf.d wrapper) — started manually:
  rc-service hello-initd start   # auto-detected at runtime, not referenced by boot
```

## Feature Demos

### CPU Affinity
The `cpu-pinned` service demonstrates `cpu-affinity = 0-1` to pin a process
to specific CPU cores. Supported formats: `0 1 2`, `0-3`, `0,2,4`, `0-2 8-11`.

### Pipe Logging (consumer-of)
`hello-logged` produces output with `log-type = pipe`. The `logger` service
uses `consumer-of = hello-logged` to read that pipe and process the output.

### Environment Substitution
`env-demo` loads variables from `env-demo.env` via `env-file` and uses
`$VAR`, `${VAR:-default}`, and `${VAR:+alt}` substitution in its command.

### Stop-Command
`graceful-stop` demonstrates `stop-command`: when stopped, slinit runs the
stop-command first (allowing cleanup), then falls back to the termination
signal if the stop-command fails.

### Cron-Like Periodic Tasks
`cron-demo` runs a main process and, via `cron-command` + `cron-interval`,
fires a side task every 10s (after a 2s initial delay). `slinitctl catlog
cron-demo` shows both the main heartbeats and the cron ticks interleaved.

### Shared Multi-Service Logger
`shared-log` is a central logger reading lines from `stdin`. `app-one` and
`app-two` both declare `shared-logger = shared-log`, so slinit's
`SharedLogMux` multiplexes their stdouts into a single line-prefixed
stream (`[app-one] …`, `[app-two] …`). The central process appends each
line to `/run/shared-log.txt` with a timestamp.

### Runit Feature Bundle (`runit-svc`)
One service exercises most runit-inspired knobs:
- `env-dir = /etc/slinit.d/runit-svc.env.d` (one file per variable)
- `ready-check-command` with `ready-check-interval = 100ms`
- `pre-stop-hook` receives the PID as `$1`
- `control-command-HUP` — `slinitctl signal HUP runit-svc` triggers it
- `finish-command` receives exit code + signal as `$1` + `$2`
- `lock-file` guarantees single instance

Combined output lands in `/run/runit-svc.log`.

### Virtual TTY (`vtty-svc`)
Declares `vtty = true`; attach from another shell with
`slinitctl attach vtty-svc` (Ctrl+] to detach). The scrollback buffer is
set to 64 KiB via `vtty-scrollback`.

### /etc/init.d + OpenRC Compat
`/etc/init.d/hello-initd` is a plain SysV init script with LSB headers.
slinit auto-detects it, parses `Provides/Required-Start/...`, and wraps
every action in `sh -c '[ -r /etc/rc.conf ] && . /etc/rc.conf; [ -r
/etc/conf.d/hello-initd ] && . /etc/conf.d/hello-initd; exec <script>
<action>'`, so OpenRC tunables (`HELLO_MESSAGE`, `rc_parallel`) are
visible to the script without any schema changes.

Try:
```bash
rc-service hello-initd start       # argv shim over slinitctl
rc-update add hello-initd default  # adds waits-for: hello-initd on runlevel-default
rc-status default                  # full dependency graph (DOT)
cat /run/hello-initd.log           # see HELLO_MESSAGE from /etc/conf.d/
# (scripted stdout goes to /dev/null by default — init.d wrapper
#  tees to /run/hello-initd.log so the sourcing is inspectable)
```

### Runit-Inspired Features

slinit integrates several features inspired by runit, adapted to dinit's
config-driven design:

- **finish-command**: post-exit script (receives exit code + signal as args)
- **ready-check-command**: polling-based readiness check (alternative to pipefd)
- **pre-stop-hook**: runs before SIGTERM (receives PID as arg)
- **control-command-SIGNAL**: custom signal handler scripts per signal
- **env-dir**: runit-style directory where each file = one env var
- **chroot / new-session / lock-file**: process isolation
- **close-stdin/stdout/stderr**: redirect fds to /dev/null
- **Log rotation**: logfile-max-size, logfile-max-files, logfile-rotate-time
- **Log filtering**: log-include/log-exclude regex patterns
- **Log processor**: script run on rotated files (e.g., gzip)
- **down file**: marker file in service dir prevents auto-start
- **pause/continue**: SIGSTOP/SIGCONT via slinitctl
- **once**: start service without auto-restart

### Service Templates (`template-worker`)
Service files without `@` in the name serve as templates. Start instances
with `slinitctl start template-worker@alpha`. The `$1` variable expands
to the argument (`alpha`). Each instance runs independently.

### Multiworker on One Port (`reuseport-worker`)
A template whose instances all bind `127.0.0.1:8099`, which
`socket-reuseport = yes` makes legal — without it the second instance
fails with `EADDRINUSE`. The kernel hashes each incoming connection to
one of the bound sockets.

```sh
slinitctl start reuseport-worker@1
slinitctl start reuseport-worker@2
slinitctl start reuseport-worker@3
netstat -ltn | grep 8099        # three listeners, one port
slinitctl stop reuseport-worker@2
netstat -ltn | grep 8099        # two left; the port is still served
```

That last pair of commands is the reason to prefer N services over one
process holding one shared fd: a worker dying removes only its own socket
from the set, so its siblings keep serving while slinit restarts it.

Each instance only reports that the fd arrived — accepting on an
inherited listening socket needs a real program rather than a shell,
which is why `socket-demo` prints `LISTEN_FDS` too instead of serving.

### File Logging with Rotation (`logfile-demo`)
Demonstrates `logfile`, `logfile-max-size`, `logfile-max-files`, `log-include`,
and `log-exclude`. Only INFO and ERROR lines reach the log file; DEBUG is
filtered out. Rotated files appear as `logfile-demo.log.YYYYMMDD-HHMMSS`.

### BGProcess Type (`bgprocess-demo`)
A daemon that backgrounds itself. The launcher forks, writes the child PID
to `pid-file`, and exits. slinit reads the PID file to track the daemon.

### Custom Actions (`extra-actions`)
`extra-command` defines actions callable in any state; `extra-started-command`
only when the service is running. Try:
```bash
slinitctl list-actions extra-actions
slinitctl action extra-actions dump
slinitctl action extra-actions status
cat /run/extra-actions.log
```

### Pre-Start Guards (`guard-demo`)
`required-files` and `required-dirs` check path existence before exec.
If any path is missing, the service fails immediately without running.

### Resource Limits (`rlimit-demo`)
Demonstrates `rlimit-nofile`, `rlimit-core`, `nice`, `oom-score-adj`, and
`ioprio`. Check applied limits via `/proc/PID/limits`.

### Cgroup v2 Resource Control (`cgroup-demo`, `cgroup-worker`)
Two services demonstrate cgroup v2 resource limits. `system-init` mounts
cgroup2 at `/sys/fs/cgroup` and enables controllers (memory, pids, cpu, io,
cpuset) on the `slinit` subtree.

`cgroup-demo` shows basic limits:
- `cgroup-memory-max = 64M` — hard memory limit
- `cgroup-memory-high = 48M` — throttling threshold
- `cgroup-pids-max = 10` — max processes
- `cgroup-cpu-weight = 50` — CPU scheduling weight

`cgroup-worker` shows advanced knobs:
- `cgroup-cpu-max = 50000 100000` — 50% CPU bandwidth (50ms per 100ms)
- `cgroup-memory-low = 16M` — memory protection (best-effort)
- `cgroup-io-weight = 50` — I/O scheduling weight
- `cgroup-cpuset-cpus = 0` — pin to CPU 0

```bash
slinitctl catlog cgroup-demo
cat /sys/fs/cgroup/slinit/cgroup-demo/memory.max
cat /sys/fs/cgroup/slinit/cgroup-worker/cpu.max
```

### Restart Backoff (`backoff-demo`)
`restart-delay-step` increases the delay by 1s on each failure.
`restart-delay-cap` limits the maximum delay to 3s. Prevents crash loops
from consuming resources.

### Socket Activation (`socket-demo`)
`socket-listen` opens a Unix socket; `socket-activation = immediate` opens
it at load time. The service receives it as fd 3 via `LISTEN_FDS=1`.

### Namespace Isolation (`namespace-demo`)
`namespace-pid = yes` gives the process its own PID namespace (sees itself
as PID 1). `namespace-mount = yes` provides a private mount table.

Being PID 1 of a namespace changes how the service has to handle
shutdown, and the service file spells it out. The kernel does not
deliver a signal to a namespace's init unless that process installed a
handler — so without `trap`, SIGTERM is discarded and slinit has no
choice but to escalate to SIGKILL. And `trap` alone is not enough: a
POSIX shell runs a trap only after the current foreground command
returns, so a trapped TERM would sit behind `sleep 30`. The service
backgrounds the sleep and blocks in `wait`, which *is* interruptible.

If you write a real service that runs as a namespace's init — a
container-like workload — it needs the same two things, or it will be
killed rather than stopped on every shutdown.

### Stop Timeout Escalation (`stop-timeout-demo`)
The service ignores SIGTERM. After `stop-timeout = 3` seconds, slinit
escalates to SIGKILL. Demonstrates graceful-to-forceful stop behavior.

### Health Checks (`healthcheck-demo`)
`healthcheck-command` polls every 5s (after 3s delay). After 2 consecutive
failures, `unhealthy-command` fires. The service starts healthy and becomes
unhealthy after 30s.

### Chain-To (`chain-a` → `chain-b`)
When `chain-a` stops normally, `chain-to = chain-b` automatically starts
`chain-b`. Useful for multi-phase boot sequences or migration tasks.

### @include Directive (`include-demo`)
`@include /path/to/file` inlines another config file. Useful for sharing
common settings across services or splitting large configs.

### Privilege Dropping (`sandbox-demo`)
`run-as = nobody` drops to an unprivileged user. Combined with `working-dir`,
`new-session`, and `close-stdin` for basic sandboxing.

## PID 1 Signal Handling

slinit handles SysV init signal conventions for compatibility with busybox and
other tools:

| Signal        | Action                | Source                        |
|---------------|-----------------------|-------------------------------|
| `SIGTERM`     | reboot                | busybox `reboot`              |
| `SIGINT`      | reboot                | Ctrl-Alt-Del (via CAD)        |
| `SIGQUIT`     | poweroff              | --                            |
| `SIGUSR1`     | reopen control socket | recovery when fs writable     |
| `SIGUSR2`     | poweroff              | busybox `poweroff`            |
| `SIGHUP`      | ignored               | --                            |
| `SIGRTMIN+3`  | halt                  | systemd-compat container      |
| `SIGRTMIN+4`  | poweroff              | systemd-compat container      |
| `SIGRTMIN+5`  | reboot                | systemd-compat container      |
| `SIGRTMIN+6`  | kexec                 | systemd-compat container      |

Signal-driven shutdowns can be gated by `/etc/slinit/shutdown.allow`
(or `/etc/shutdown.allow`). The gate applies only to the initial trigger;
a second press of Ctrl+Alt+Del (or repeated RT signal) always escalates.

## Boot Failure Recovery

When running as PID 1 and all services stop without an explicit shutdown, slinit
detects a **boot failure**. The behavior depends on the `-r` flag:

- **Without `-r`**: an interactive prompt is shown on `/dev/console`:
  - `(r)eboot` -- reboot the system
  - `r(e)covery` -- start a `recovery` service (e.g. root shell)
  - `re(s)tart boot sequence` -- restart the boot service
  - `(p)ower off` -- power off the system
- **With `-r` / `--auto-recovery`**: automatically starts a `recovery` service.
  Falls back to reboot if the recovery service cannot be loaded.

To use auto-recovery in the demo, modify `run.sh` to pass `-r`:
```bash
slinit --system -r --services-dir /etc/slinit.d
```

To start multiple boot services, use `-t`:
```bash
slinit --system -t boot -t extra-service --services-dir /etc/slinit.d
```

## Exiting

- `init 0` -- orderly poweroff (sends SIGUSR2 to PID 1)
- `init 6` -- orderly reboot (sends SIGTERM to PID 1)
- `slinitctl shutdown reboot` -- orderly shutdown via control socket (QEMU exits with -no-reboot)
- `slinitctl shutdown poweroff` -- orderly poweroff via control socket
- `Ctrl+A, X` -- kill QEMU immediately

## Cleanup

```bash
./cleanup.sh          # Remove build artifacts (keeps download cache)
rm -rf _cache         # Remove cached downloads too
```
