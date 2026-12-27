# Functional Tests

Automated QEMU-based integration tests for slinit running as PID 1.

Each test boots a minimal Alpine Linux VM with slinit as init, runs a test
script inside the guest via a virtio-serial channel, and validates the output.

## Usage

```bash
# Run all tests (487 cases)
./tests/functional/run-tests.sh

# Run a single test
./tests/functional/run-tests.sh tests/functional/cases/01-boot-starts.sh

# Run multiple specific tests
./tests/functional/run-tests.sh tests/functional/cases/01-*.sh tests/functional/cases/05-*.sh

# Verbose output (show VM console log on failure)
VERBOSE=1 ./tests/functional/run-tests.sh

# Force VM image rebuild
KEEP_BUILD=0 ./tests/functional/run-tests.sh

# Custom timeout per test (default: 60s)
TIMEOUT=120 ./tests/functional/run-tests.sh
```

## Requirements

- Go 1.25+
- `qemu-system-x86_64`
- `curl`, `cpio`, `gzip`
- `socat` or `nc` (for virtio-serial result reading)
- KVM recommended (falls back to software emulation)
- `sha256sum` (coreutils): optional downloads are pinned by checksum
- `unsquashfs` or `7z`, optional: extracts `autofs4.ko` and `efivarfs.ko`
  from the netboot modloop for 277-slinit-mount-bind-flags and
  222-nosystemd-efivarfs-ro, which skip without them, and the modules
  655-mount-swap-units and 656-automount-unit use in part
- a musl build of `libslinit-mlock.so`, optional, for 125-mlockall. Any
  one of: `musl-gcc` (Debian/Ubuntu `musl-tools`), `zig`, or just the
  host's `cc` — with none of the first two, `build-vm.sh` fetches Alpine's
  `musl-dev` (3.4 MB, pinned sha256) and links against the image's own
  `ld-musl`, which is all `musl-gcc` does. The library is checked before
  it goes in the image (musl in `DT_NEEDED`, and musl's loader runs its
  constructor); a glibc build is refused, because in the guest it fails
  silently.
- OVMF, optional, for 222-nosystemd-efivarfs-ro (`.d/firmware` = `efi`).
  Found at the usual places — `/usr/share/qemu/ovmf-x86_64-4m-*.bin`
  (openSUSE), `/usr/share/OVMF/OVMF_{CODE,VARS}{_4M,}.fd` (Debian/Ubuntu),
  `/usr/share/edk2/ovmf/`, `/usr/share/edk2/x64/`, `/usr/share/edk2-ovmf/`
  — or set `SLINIT_OVMF_CODE` and `SLINIT_OVMF_VARS`. Plain builds only,
  not secure-boot or SMM ones. The vars file is copied per run, never
  written. Without OVMF the case is reported SKIP before booting.
- Alpine's `vmlinuz-lts` (13 MB, pinned sha256), fetched by
  `build-vm.sh` for 126-numa-mempolicy: `linux-virt` is built without
  `CONFIG_NUMA`. When the mirror has moved on to a newer lts the pin no
  longer matches, the build says so, and 126 is reported SKIP until the
  checksum is updated. The same goes for `musl-dev` and 125.
- Alpine's `dbus`, `polkit-elogind` and the libraries they need (4 MB in 21
  packages, pinned sha256), fetched by `build-vm.sh` into a second image,
  `bus.cpio.gz`, for 478, 479 and 616, which are reported SKIP without it. Alpine
  keeps only the newest build of a package, so the pins (`BUS_PKGS`) have to
  follow it now and then.

### KVM stability caveat on hybrid CPUs and nested virt

On Intel hybrid architectures (Meteor Lake / Core Ultra 100 series and
newer) or when the test host is itself a guest under another hypervisor
(VirtualBox, VMware, Hyper-V), functional-test VMs can fail with a
kernel Oops during boot or shutdown — typically `inflate_fast` page
fault during initramfs decompression, `0xCC` poison in registers, or
an NX-protected page execution. The bug lives in the KVM ↔ hybrid-CPU
feature-passthrough path; the guest kernel is fine on non-hybrid
silicon and non-nested KVM.

If you hit this, pass `-cpu kvm64` to the QEMU invocation (or drop
`-enable-kvm` and let it fall back to TCG at the cost of ~10-30× slower
boot). Bare-metal hosts on older Intel, AMD Zen, or server SKUs are
unaffected.

### A green run is not full coverage

A case that finds its precondition missing calls `skip_case "<reason>"`
and is reported **SKIP**, counted under "skipped" and not under
"passed". On a host with everything under Requirements few cases skip,
and each remaining skip names a gap listed below — but the tally to read
is still all three numbers, not the first one.

It did not always work that way. A skipping case used to print `SKIP:`
and then return 0, which the harness reported as **PASS** — a
case that asserted nothing was indistinguishable from a case that
verified everything. `164-slice-hierarchy` asserts that a service
configured with `slice` alone lands in `/system.slice/<name>`, and it
skipped for want of cgroup v2 from the day it was written, which is how
`slice` came to be silently dropped by the loader for the whole life of
the directive without the suite noticing (fixed in v2.3.9).

What the VM does *not* provide, and what that leaves uncovered:

| Missing | Cases affected |
|---------|----------------|
| TPM | `condition-security = measured-os` checks the negative path only |
| OVMF on the host | `222-nosystemd-efivarfs-ro` SKIPs |
| a musl build of `libslinit-mlock.so` | `125-mlockall` SKIPs |
| the pinned `vmlinuz-lts` | `126-numa-mempolicy` SKIPs |
| `unsquashfs`/`7z` on the host | `277-slinit-mount-bind-flags`, `222` SKIP |

The last four are host-side, and the build or the harness says which is
missing (see Requirements). cgroup v2, `chrt`, `/etc/machine-id` and a
UDP-capable `nc`, which this table used to list, are all there now: the
cgroup cases mount cgroup2 through their own `system-init`, and the
others run (checked 2026-11-26: 96, 118, 135, 141, 142, 160, 164, 180,
184, 199, 221 all PASS, none SKIP).

So: when a case covers something you are actually changing, check that
it *ran*.

### Checking the harness itself

```bash
./tests/functional/selftest.sh
```

Every case under `cases/` is written to pass, so the suite cannot notice
when the harness stops reporting failures — it just gets greener. That
has happened twice, both times found by accident:

* `e1673d4` — `_output=$(...) || true` made `$?` always 0, "causing all
  functional tests to report PASS even when assertions failed".
* the console-streaming change — `(. "$TEST_SCRIPT") | tee /dev/console`
  followed by `_rc=$?`, which reads `tee`'s status and not the script's.
  Same outcome, five months later, and it shipped in three green CI runs.

`selftest.sh` boots three cases whose verdicts are known in advance — one
that must pass, one that must fail, one that must skip — and checks what
the harness said about each. CI runs it on shard 0 before the cases, so a
harness that cannot fail a case fails there instead of returning eight
green shards. Run it yourself after touching anything in `lib/`.

## Test Cases

| # | Name | What it validates |
|---|------|-------------------|
| 01 | boot-starts | Boot service reaches STARTED state |
| 02 | list-services | `slinitctl list` shows all services |
| 03 | start-stop | Start and stop a service via control socket |
| 04 | trigger | Trigger/untrigger a triggered service |
| 05 | dependencies | Dependency chain ordering and propagation |
| 06 | scripted-service | Scripted service start/stop commands |
| 07 | restart | Auto-restart on failure |
| 08 | logbuffer | Log buffer capture and catlog retrieval |
| 09 | boot-time | Boot timing analysis command |
| 10 | signal | Signal delivery to service processes |
| 11 | env | Runtime environment management (setenv/getallenv) |
| 12 | provides-alias | Service alias lookup via `provides` |
| 13 | restart | Restart command (stop + start) |
| 14 | wake-release | Wake (start without marking active) and release |
| 15 | is-started-failed | Exit code status checks (is-started/is-failed) |
| 16 | reload | Hot config reload from disk |
| 17 | unload | Unload stopped services from memory |
| 18 | add-rm-dep | Runtime dependency add/remove |
| 19 | unpin | Pin/unpin service state |
| 20 | enable-disable | Enable/disable (waits-for dep management) |
| 21 | shutdown | `shutdown poweroff +10` is reported pending by `shutdown --status` and `shutdown -c` cancels it |
| 22 | chain-to | Service chaining (chain-to directive) |
| 23 | start-timeout | Start timeout handling |
| 24 | working-dir | Working directory for service processes |
| 25 | cpu-affinity | CPU pinning via sched_setaffinity, on a 2-CPU VM: the pinned service runs on CPU 1 only, an unpinned sibling on 0-1 |
| 26 | stop-command | Stop-command runs on stop (leaves a marker the case checks) |
| 27 | consumer-of | Pipe logging (log-type=pipe + consumer-of) |
| 28 | env-file | Environment file loading into service |
| 29 | slinit-check | Offline and online config linter |
| 30 | finish-command | Finish-command runs after process exit with args |
| 31 | down-file | Down marker file keeps a service pulled in by `waits-for` stopped; an explicit start overrides it |
| 32 | pause-continue | Pause (SIGSTOP) and continue (SIGCONT) a service |
| 33 | once | Start once without auto-restart |
| 34 | env-dir | Runit-style env-dir (one file per variable) |
| 35 | ready-check | Ready-check-command polling-based readiness |
| 36 | initd-autodetect | /etc/init.d auto-detect with LSB headers |
| 37 | socket-activation | Socket listen, LISTEN_FDS env, socket file |
| 38 | cron-task | Cron-like periodic task execution |
| 39 | start-limiter | A nested `slinit --user --parallel-start-limit 2` starts four 1.5 s scripted services; at most 2 are starting at any moment and all four finish |
| 40 | shared-logger | Multi-service shared logger (SharedLogMux) |
| 41 | namespace | PID/user namespace isolation with UID/GID mapping |
| 42 | pre-stop-hook | Pre-stop hook runs before service stop |
| 43 | control-command | Custom signal handler (control-command-HUP) |
| 44 | chroot | Chroot filesystem isolation |
| 45 | lock-file | Exclusive lock file (flock) for services |
| 46 | log-rotation | Log file rotation by size with max-files limit |
| 47 | log-filtering | log-include drops DEBUG, log-exclude then drops odd-numbered ERROR lines the include let through |
| 48 | new-session | New session (setsid) for service process |
| 49 | close-fds | Close stdin/stdout/stderr (redirect to /dev/null) |
| 50 | nice-oom-ioprio | Nice value and OOM score adjustment |
| 51 | clock-guard | Boot with the RTC at 2010: the guard moves the clock forward to the seeded `/var/lib/slinit/clock` stamp (not the 2024 floor, not host time) and rewrites the file |
| 52 | catch-all-logger | Early-boot catch-all logger captures stdout/stderr to `/run/slinit/catch-all.log` |
| 53 | restart-backoff | Restart-delay step + cap: gaps between attempts measured from `/proc/uptime` grow 0.3 → 0.9 → 1.5 s and hold at the 1.5 s cap |
| 54 | overlay-config | `conf.d/` overlay overrides values in the base service description |
| 55 | service-template | Service templates with `@argument` substitution (`$1`) |
| 56 | rlimits | rlimit-* values are applied to the service process |
| 57 | extra-commands | `extra-command-*` and `extra-started-command-*` custom actions |
| 58 | healthcheck | `healthcheck-command` detects an unhealthy service |
| 59 | smooth-recovery | Smooth recovery restarts without propagating failure to dependents |
| 60 | service-env | `SLINIT_SERVICENAME` / `SLINIT_SERVICEDSCDIR` auto-injected per service |
| 61 | options-flags | `options = signal-process-only`: a child outlives the service's stop; kill-all-on-stop's cgroup sweep is not observable here (no cgroup mounted), its half is the control |
| 62 | query-deps | `slinitctl dependents` / dependency graph query |
| 63 | required-paths | `required-files` / `required-dirs` pre-start guards |
| 64 | stop-timeout | `stop-timeout` escalates to SIGKILL on timeout |
| 65 | term-signal | `term-signal` sends a custom signal instead of SIGTERM on stop |
| 66 | bgprocess | bgprocess service type reads PID from a `pid-file` |
| 67 | watchdog | `watchdog-timeout` kills + restarts unresponsive service |
| 68 | load-options | `load-options` `export-passwd-vars` (USER, HOME=/root, SHELL from passwd) / `export-service-name` |
| 69 | restart-limit | `restart-limit-count` puts service into FAILED after too many restarts |
| 70 | include-directive | `@include` inlines another file into the service definition |
| 71 | umask | `umask =` sets the file-creation mask for the service process |
| 72 | path-activation | `start-on-path-exists` starts a service when an inotify-watched file appears |
| 73 | override-files | a sibling `<service>.override` file replaces the base service's command and description |
| 74 | script-block | `script ... end script` inline shell body runs as the service command |
| 75 | apparmor | `apparmor-switch` fails closed when the AppArmor LSM is unavailable; plain services unaffected |
| 76 | debug | `debug = yes` SIGSTOPs the runner pre-exec; service runs only after SIGCONT |
| 77 | service-dirs | `runtime-directory`/`state-directory` created on start; runtime dir removed on stop, state dir persists |
| 78 | sandbox | filesystem sandbox knobs (private-tmp, protect-system, protect-home) rewrite the child's mount namespace; a `read-write-paths` hole under a read-only `/etc` stays writable |
| 79 | sandbox-expansion | `${RUNTIME_DIR}`/`${STATE_DIR}` placeholders resolve in sandbox path lists |
| 80 | seccomp | `system-call-filter` / `system-call-architectures` install a seccomp BPF filter that blocks the named syscalls |
| 81 | hardening | Restrict*/Protect* cluster (protect-kernel-*, lock-personality, protect-hostname, protect-clock, protect-control-groups) applied via slinit-runner |
| 82 | credentials | `load-credentials`/`import-credentials`/`set-credentials` populate `${CREDENTIALS_DIRECTORY}` for the service process |
| 83 | initd-openrc-depend | /etc/init.d auto-detect handles OpenRC-style `depend()` — `need X` translates to slinit `depends-on`, script sourced with start/stop dispatch |
| 84 | slinit-binfmt | `--root=DIR` fixture: late-wins discovery, parse errors include file+line; real /proc/sys/fs/binfmt_misc register/unregister when the kernel supports it (exit 3 when it doesn't) |
| 85 | slinit-sysctl | applies dotted + slashed keys to real /proc/sys/*; verbose summary reports applied/ignored/errors; `-` best-effort miss is ignored by default but escalates under `--strict`; malformed config error names file+line |
| 86 | slinit-svc-value | file-per-key backing under `$RC_SVCDIR/options/`; symlink dispatch (service_get_value, save_options alias, etc.); empty-value delete; no trailing newline on writes; `service_export` skips already-stored keys; SLINIT_SERVICENAME env fallback |
| 87 | slinit-start-stop-daemon | `--start --background --make-pidfile` fork against real /bin/sleep; `--status` probes pidfile-live; double-`--start` refused with exit 1 (softened to 0 under `--oknodo`); `--stop --retry TERM/2/KILL/2` terminates the child; stale pidfile yields LSB code 5 (0 with `--oknodo`) |
| 88 | slinit-supervise-daemon | detach into supervisor loop via re-exec with a private argv marker; supervisor + daemon.pidfile companion both written; short-lived child respawned within budget (>=2 iterations); `--stop` tears the tree down and cleans both pidfiles; second `--stop` with missing pidfile still exits 0 |
| 89 | slinit-fstabinfo | fixture-driven output selectors (`--blockdevice`, `--options`, `--mountargs`, `--passno /mnt`); filters (`--fstype`, `--passno =2`); positional narrowing; `--file` seam; EINFO_QUIET suppression |
| 90 | slinit-mountinfo | real `/proc/mounts` includes `/proc` with fstype=proc, rootfs skipped; fixture drives reverse-order output, regex filters (fstype/skip-fstype, point-regex), `--node`/`--options` selectors; `--netdev`/`--nonetdev` cross-reference `/etc/fstab` for `_netdev`; relative positional rejected |
| 91 | slinit-einfo | argv[0] dispatch across 22 applet symlinks; einfo→stdout / ewarn+eerror→stderr; `n`-suffix suppresses newline; `v*` variants gated on EINFO_VERBOSE; EINFO_QUIET blanket suppression; eend marker + status propagation; eindent no-op; eval_ecolors emits all 6 shell vars; ewaitfile fires + times out |
| 92 | slinit-shell-var | single-arg mapping (`my-service.d/1` → `my_service_d_1`); multi-arg joined with literal space, inner spaces sanitised; pure-punctuation → all underscores; zero args → empty; sanitised output usable as a shell identifier (round-trip via `eval`) |
| 93 | heartbeat | `--heartbeat-interval` emits a grep-friendly summary line (active/failed/stopped/starting/stopping counts, restarts(N), watchdog-misses, rss) |
| 94 | stderr-ring-buffer | `--stderr-ring-buffer-size` + `--stderr-ring-buffer-interval` arm the daemon's recent-log ring; RingDumper announces itself in the log |
| 95 | profile-subsystem | runsvchdir-analogue: `list-profiles`, `active-profile`, `activate-profile` (validate against loaded services, `-` deactivates, unknown profile NAKed) |
| 96 | log-forward-udp | `log-forward-udp = host:port` sends producer stdout to a UDP listener framed per RFC 3164; self-tests the receiver on BusyBox and SKIPs if UDP is dropped |
| 97 | sentinel-file-ipc | `--sentinel-dir` inotify path — chmod +x on `reboot` fires the handler + audit line + unlink; plain touch is ignored |
| 98 | svcdirwatch | `--watch-services-dir` inotify auto-load: a service dropped into the dir shows up in `list` without being requested, and is unloaded when its file is removed |
| 99 | command-argv0 | override argv[0] presented to the child (chpst -b analogue); SKIPs on BusyBox where /bin/sleep dispatches on argv[0] |
| 100 | log-max-line-length | svlogd -l analogue: overlong lines truncated to N + `+` overflow marker, still land in the log |
| 101 | log-sanitize | svlogd -r/-R analogue: control bytes rewritten to the sanitize char before disk |
| 102 | log-timestamp | svlogd -tt analogue: `log-timestamp = human` prepends `YYYY-MM-DD_HH:MM:SS.µs` |
| 103 | shared-logger-lossy | `shared-logger-lossy = yes` on a logger that does not read for 4 s: the producer's 4000 lines do not block it, and only some reach the logger |
| 104 | log-buffer-nmin | logfile on a 64 KiB tmpfs filled by ~100 KB of output: with `logfile-min-files = 1` old files are pruned on ENOSPC and the last line is still written |
| 105 | wait-timeout | `-w SEC` / `--wait=SEC` caps how long slinitctl waits for a reply; non-integer / negative values fail flag-parse before touching the socket |
| 106 | shutdown-flag-surface | `slinit-shutdown --help` lists every documented reboot(8)-compat flag (`--reboot`, `--halt`, `-r/-h/-p/-s/-k/-f`, `--force`, `--no-sync`, `--no-wtmp`, `--wtmp-only`, `--no-wall`, `--use-passed-cfd`, `--system`, `--grace=`) |
| 107 | status-file-namecap | `slinitctl status` prints a `File:` line; mtime bump after load surfaces `(modified since loaded)`; `.`-prefix names rejected at load |
| 108 | openrc-depend-ordering | `depend() { after other }` in an init.d script is advisory ordering: starting B alone leaves A stopped (the scripts ship in `.d/initd/` so the fallback is enabled at boot) |
| 109 | kexec-preflight | `slinitctl shutdown kexec` warns when `/sys/kernel/kexec_loaded == 0`; nested `slinit --user` isolates the shutdown so the host isn't affected |
| 110 | enable-v7-status | protocol v7 `CmdEnableServiceV7` returns the target's status in the same round-trip; distinguishes "enabled" from "already enabled" |
| 111 | protect-kernel-modules | blocks `init_module`/`finit_module`/`delete_module` via seccomp; probe: modprobe from inside the guarded service |
| 112 | protect-kernel-logs | blocks `syslog(2)`; seccomp mode 2 active on child |
| 113 | protect-clock | blocks `clock_settime`/`settimeofday`/`adjtimex` via seccomp |
| 114 | protect-control-groups | remounts `/sys/fs/cgroup` ro in the service's mount ns; PID 1's view of `cgroup.controllers` stays readable |
| 115 | protect-hostname | blocks `sethostname`/`setdomainname`; host hostname untouched |
| 116 | lock-personality | blocks `personality(2)` via seccomp; child alive under mode-2 filter |
| 117 | namespace-net-ipc | service runs in distinct net + IPC namespaces from PID 1 (inode ids differ) |
| 118 | sched-policy | `sched-policy = fifo` → policy 1, priority 10 in /proc/PID/stat |
| 119 | sched-priority | `sched-policy = rr` + `sched-priority = 42` → policy 2, priority 42 in /proc/PID/stat |
| 120 | sched-deadline | `sched-runtime`/`sched-deadline`/`sched-period` → policy 6 in /proc/PID/stat |
| 121 | sched-reset-on-fork | the FIFO service's child, forked after the policy is set, is SCHED_OTHER |
| 122 | securebits | `securebits = keep-caps,no-setuid-fixup` parses; child comes up |
| 123 | normal-exit | `normal-exit = 42` with `restart = yes`: exit 42 runs once, a control exiting 41 is respawned |
| 124 | success-action | two nested `slinit --user`: a clean exit with `success-action = exit` terminates its daemon, with `none` the daemon stays up |
| 125 | mlockall | `mlockall = current+future` → service memory locked (`VmLck` > 0, via the `libslinit-mlock.so` preload) and `RLIMIT_MEMLOCK = unlimited` in `/proc/PID/limits`; SKIPs without a musl build of the library (see Requirements) |
| 126 | numa-mempolicy | `numa-mempolicy = bind` on node 0 → every mapping of the service in `/proc/PID/numa_maps` shows `bind:0`; boots the lts kernel (virt has no CONFIG_NUMA) with two NUMA nodes |
| 127 | state-directory-mode | `state-directory` + `state-directory-mode` creates `/var/lib/<svc>` with the requested mode |
| 128 | cache-directory | `cache-directory` + `cache-directory-mode` (0710, not the 0755 default) at `/var/cache/<svc>` |
| 129 | runtime-directory-preserve | `runtime-directory-preserve = yes` keeps `/run/<svc>/…` after stop |
| 130 | namespace-cgroup | `namespace-cgroup = yes` puts the service in its own cgroup ns |
| 131 | reboot-argument | nested `slinit --user`: a `success-action = reboot` is handed `reboot-argument = recovery` (logged for RESTART2) and the daemon exits without rebooting |
| 132 | socket-permissions | `socket-permissions = 0640` sets the listener socket mode |
| 133 | slinit-init-maker | `-dry-run` doesn't touch disk; real generation writes boot/system-init/getty-tty[N]/README; `-force` overwrites; slinit-check accepts the generated tree |
| 134 | slinit-seedrng | fresh run writes seed.credit or seed.no-credit under `-seed-dir`; `-skip-credit` accepted; second run rotates the seed (sha256 changes) |
| 135 | cgroup-v2 | memory.max / memory.high / pids.max / cpu.weight applied to the service's cgroup (with subtree_control auto-delegation) |
| 136 | vtty | `vtty = true` opens `/run/slinit/vtty-<svc>.sock`; `/proc/PID/stat` tty_nr non-zero; socket removed on stop |
| 137 | bundle-of | s6-rc-style bundles resolve into their members via `slinitctl start <bundle>` |
| 138 | log-select | s6-log-style include/exclude regex chain filters logger stdin |
| 139 | persist-intent | slinit-shutdown `--persist-intent` writes /run/slinit/shutdown.intent |
| 140 | supplementary-groups | numeric GID resolver installs `Groups: 27 100 500` on the child's /proc/PID/status; guarded by run-as = 65534:65534 |
| 141 | psi-pressure | `memory-pressure-watch = yes` keeps a `/sys/fs/cgroup/.../memory.pressure` fd open on slinit (PID 1); fd is released on stop |
| 142 | condition-fraction | staged rollout gate: `TAG:0` skips, `TAG:100` runs; with a seeded `/etc/machine-id` the bucket is 46.22%, so `stage1:46` skips and `stage1:47` runs |
| 143 | condition-path-is-socket | `S_ISSOCK` check: `/run/slinit.socket` (real AF_UNIX) starts, `/etc/os-release` (regular file) skips |
| 144 | condition-measured-os | no TPM in the QEMU VM → `condition-security = measured-os` fails and skips the service |
| 145 | minimum-uptime-sec | `slinit --help` surface: `--minimum-uptime-sec` flag documented with boot-loop context |
| 146 | memory-thp | `memory-thp = never` routes through slinit-runner; child's `/proc/PID/status` THP_enabled=0 when the field is exposed (kernel ≥ 5.11) |
| 147 | fd-store-preserve | `file-descriptor-store-preserve = yes\|no\|on-success` all parse and start; NOTIFY_SOCKET is exported to each child |
| 148 | dynamic-user | `dynamic-user = yes` allocates a transient UID from the [61184, 65519] pool; UID reallocated on restart, never appears in `/etc/passwd` |
| 149 | no-new-privs | `options = no-new-privs` → child's `/proc/PID/status NoNewPrivs=1`; control service without the option shows `NoNewPrivs=0` |
| 150 | ambient-cap | `capabilities = cap_net_bind_service` sets bit 10 (0x400) in child's CapAmb/CapEff/CapPrm (validated with `run-as = nobody`) |
| 151 | close-fds | `close-stdin/close-stdout/close-stderr = yes` redirects fds 0/1/2 → /dev/null; each `/proc/PID/fd/N` resolves to `/dev/null` |
| 152 | protect-kernel-tunables | ro-remount of `/proc/sys` blocks writes to `net.ipv4.ip_forward`; seccomp deny list catches `swapoff` |
| 153 | protect-proc | `protect-proc = invisible` (hidepid=invisible) hides PID 1 (root-owned) from a `run-as = nobody` service; own PID still visible |
| 154 | proc-subset=pid | `/proc/uptime`, `/proc/meminfo` disappear inside the service's mount ns; PID dirs remain; host `/proc/uptime` unaffected |
| 155 | condition-measured-uki | Predicate skips when the boot wasn't measured via UKI + TPM PCR 4/5/7; asserts on measured host |
| 156 | refuse-manual-start-stop | `refuse-manual-start` blocks a direct `slinitctl start` once stopped; `refuse-manual-stop` blocks a direct stop while running; `--force` overrides the stop |
| 157 | restart-randomized-delay | A failing service restarts with 0.1 s + random 0–0.4 s: every gap stays in range and the gaps vary (without the jitter they are all 0.1 s) |
| 158 | reset-failed | `slinitctl reset-failed` (by name, `--all`, and with no service, which is `--all` since 4.15.0) makes `is-failed` say no for a missing binary and for a non-zero scripted exit |
| 159 | stop-when-unneeded | `stop-when-unneeded` stops a helper once its last dependent is gone |
| 160 | freeze-thaw | `slinitctl freeze/thaw` toggles cgroup v2 `cgroup.freeze`; atomic vs SIGSTOP for whole subtree |
| 161 | cron-accuracy-sec | Cron fires are coalesced into buckets of the configured accuracy for RTC wakeup batching |
| 162 | job-timeout-sec | Whole-job timer aborts the start even when the underlying command hasn't blown its start-timeout |
| 163 | env-generator | Executable that emits KEY=VAL lines at start-time; merged after env-file/env-dir, wins conflicts |
| 164 | slice-hierarchy | Nested `slice = system.slice/foo.slice` produces the matching cgroup path under `/sys/fs/cgroup/` |
| 165 | slinit-tmpfiles | Declarative `f/d/L/w/e` directives populate `/run`/`/var` at boot; type-aware apply matches systemd-tmpfiles.d |
| 166 | slinit-sysusers | Declarative user/group creation at boot; idempotent, honours pre-existing entries |
| 167 | pre-start-command | Hook runs sync before main; non-zero exit blocks the fork/exec, service never reaches STARTED |
| 168 | post-start-command | Hook runs async after STARTED; a slow hook does NOT delay the STARTED promotion |
| 169 | reload-signal | `slinitctl reload-signal svc` delivers `reload-signal = SIG*` to main pid; undeclared svc fails cleanly |
| 170 | start-timeout-ready-check | `start-timeout` fires when `ready-check-command` never succeeds; service ends up FAILED, passing ready-check services proceed normally |
| 171 | reset-env | `slinitctl reset-env svc` clears runtime setenv mutations; getallenv drops the previously-set keys |
| 172 | log-processor | Each rotated logfile is passed through `log-processor`; multiple rotations within the window all fire the hook |
| 173 | metadata | `author` / `version` / `usage` directives surface as labeled lines in `slinitctl status`; absent directives produce no phantom lines |
| 174 | ioprio | `ioprio = be:7` reaches the child; `ionice -p PID` reports best-effort class and priority 7 (distinct from any default) |
| 175 | always-chain | `options = always-chain` fires `chain-to` even after non-zero exit; without the flag the chain is suppressed on failure |
| 176 | shares-console | `options = shares-console` parses and starts cleanly (flag round-trip through config → record) |
| 177 | tty-cluster | Full TTY cluster (tty-path + columns/rows/vhangup/vt-disallocate/reset) — setupTTY opens /dev/tty1, wires stdin, applies knobs |
| 178 | restrict-cluster | Full restrict-* cluster (realtime/namespaces/suidsgid/file-systems/address-families) stacks and installs cleanly; child sees Seccomp: 2 |
| 179 | dbus-cluster | bus-name / bus-policy / bus-name-scope parse; with nothing of D-Bus in the VM the services start at once; one that is given a bus address waits for it and fails at its start-timeout (4.24.0) |
| 180 | psi-cpu-io-pressure | cpu-pressure-watch / io-pressure-watch arm a trigger: PID 1 holds the cgroup's cpu.pressure and io.pressure open |
| 181 | path-activation-full | start-on-path-changed / -path-modified / -directory-not-empty each fire via pathwatch (uses /etc/slinit.d/-anchored markers) |
| 182 | kill-signal-cluster | kill-mode/final-kill/restart-kill/watchdog-signal/survive-final-kill parse; `slinitctl restart` delivers `restart-kill-signal` (SIGUSR1) while a plain stop delivers SIGTERM |
| 183 | timeout-cluster | timeout cluster parses; stopping a SIGTERM-ignoring service takes timeout-sec (2 s) + timeout-abort-sec (1 s) and the SIGABRT phase is seen |
| 184 | cgroup-expanded | memory-high/-low/-min, swap-max, cpu-max, io-weight (where the kernel has it), cpuset-cpus and cgroup-setting each read back from the service's cgroup; the case mounts cgroup2 itself |
| 185 | log-pipeline-extras | logfile-permissions/uid/gid/rotate-time + log-forward-* + log-level-max + log-sanitize/-extra + log-line-prefix + log-max-line-length + log-read-buffer-size parse; mode 0640 on the file, `[svc] ` prefix on its lines, and log-level-max = notice keeps a <5> line and drops a <7> one |
| 186 | service-dir-modes | runtime/state/cache/logs/configuration-directory each with -mode + -quota + -accounting; all 5 dirs created with requested mode, the setgid (2750) and sticky (1777) bits included |
| 187 | notify-guess-exit-openfile | notify-access/guess-main-pid/exit-type parse; `open-file` hands the child an fd on the file |
| 188 | pass-unset-env | pass-environment whitelist and unset-environment blacklist visible in child /proc/self/environ |
| 189 | standard-input | standard-input-text and standard-input-data bytes reach child stdin (base64 decoded for -data) |
| 190 | exec-condition-searchpath | exec-condition=/bin/true runs command; =/bin/false skips it; exec-search-path becomes the child's PATH |
| 191 | import-credential | `import-credential = my-secret-*` copies the two matching credentials from a seeded `/etc/credstore` (content intact) and not the third; set-credential alongside |
| 192 | lsm-fail-closed | selinux-context and smack-process-label refuse to start when /sys/fs/selinux and /sys/fs/smackfs are absent (fail-closed contract) |
| 193 | restart-misc | restart-policy tail parses; `restart-force-exit-status = 42 43` restarts a service that exits 42 although `restart = no`, and with `SIGKILL` in the list one killed by it, not one killed by SIGUSR1 |
| 194 | skarnet-niches | alert-file + alert-level + pass-cs-fd + utmp-mode parse; alert-level=err routes only the <3> line to the alert file, the main log gets all three |
| 195 | options-cluster-a | options=unmask-intr,skippable,start-interruptible parse; unmask-intr + runs-on-console gives the service a controlling terminal (tty_nr != 0) |
| 196 | options-cluster-b | `options = runs-on-console`: the service's stdout is `/dev/console`, a control's is not |
| 197 | starts-rwfs-log | options=starts-rwfs,starts-log with ready-notification=pipefd:3 promote to STARTED on readiness byte |
| 198 | bucket-b-legacy | Bucket B legacy cluster parses; coredump-filter 0x3f, timer-slack-nsec 120000 and personality x86 read back from `/proc/PID` (values chosen to differ from the kernel defaults) |
| 199 | cgroup-cpuset-hugetlb | cpuset.mems, cpuset.cpus.partition and hugetlb.2MB.max (a byte limit) read back from the service's cgroup; the case mounts cgroup2 itself |
| 200 | seccomp-arch-log-mdwe | system-call-architectures + system-call-log + memory-deny-write-execute stack on top of @system-service filter; Seccomp mode 2 confirmed |
| 201 | misc-coverage | cron-persistent + cron-randomized-delay + socket-uid/-gid + bind-read-only-paths + keyword non-match |
| 202 | journalctl-list-boots | `--list-boots` enumeration + `-b` shortcut (bare / `-b0` / `--boot`); boot ID matches event's `_boot_id` field (v2.1.0) |
| 203 | journalctl-kernel-events | `-k`/`--dmesg` returns kernel lines (must not be empty: slinit starts with no `/dev` in this VM), as bare-prefix `kernel:` lines with no [PID] bracket (v2.1.0 render rule); JSON has `unit=kernel` + `_transport=kernel` |
| 204 | slinit-supports | self-introspection CLI: `--list-directives` / `--list-opcodes` / `--list-all` + name lookup + non-zero exit on unknown (v2.1.0) |
| 205 | slinitctl-analyze | analyze `time`/`blame`/`critical-chain`/`dot` with live impls; `plot` is a documented not-implemented stub (v2.1.2) |
| 206 | slinit-runit-convert | log companion path (v2.1.5): `-log` file with `consumer-of` + `log-type = pipe` on primary; `working-dir` defaults to sv dir |
| 207 | slinit-openrc-convert | variable-only script (self-contained slinit file) vs custom `start()` script (wrapped via `openrc-run` at runtime) (v2.1.4) |
| 208 | slinit-systemd-convert | `Type`/`Restart`/`User`+`Group`/`After`+`Requires` with `.service`/`.target` suffix strip; `forking`→`bgprocess`; `oneshot` defaults `restart=no`; line continuation joins ExecStart (v2.1.4) |
| 209 | journalctl-invocation-tracking | per-start UUID + `--list-invocations` dedupe on fresh boot; `--invocation` filter isolates a single lifecycle (v2.1.8) |
| 210 | journalctl-catalog | catalog round-trip via `--root`: `--list-catalog` / `--dump-catalog` / `--update-catalog`; compiled gob cache; header title-casing (`Defined-By`) (v2.1.8) |
| 211 | journalctl-fss-setup-keys | fresh `--setup-keys` mints key + prints verification token; second run refuses without `--force`; `--force` rotates the seed (v2.1.8/v2.1.9) |
| 212 | journalctl-fss-verify | binary `--verify` full tamper round-trip: sealed daemon → verify clean → tamper → verify FAIL (v2.1.0 a6371e1) |
| 213 | dinit-env-compat | `SLINIT_SERVICENAME` + `SLINIT_SERVICEDSCDIR` in child env; `slinitctl` honors `DINIT_SOCKET_PATH` (v2.1.0 4eee317) |
| 214 | slinitctl-disable-dual-wire | atomic V7 default vs `--dinit-compat` client-side + `CmdRmDepV7`; symlink probe tolerates either `waits-for.d` or `boot.d` layout (v2.1.0 6b5f58d) |
| 215 | journalctl-verbose-export | verbose 4-space indent + `[sec.ns]` header; export `__REALTIME`/`__MONOTONIC` lines, no verbose indent (v2.1.0) |
| 216 | journalctl-group-a-bundle | `--fields` / `--header` / `--disk-usage` / `-F` / `--utc` / `--no-hostname` / `--output-fields` / `-g` in one bundled case (v2.1.6 Group A) |
| 217 | journalctl-vacuum-flush | `--vacuum-files` direct on files (current-day preserved); `--flush` + `--relinquish-var` via spawned daemon + admin control socket (v2.1.10) |
| 218 | journalctl-namespace | `--namespace` daemon + `--list-namespaces` enumeration + filter on synthetic JSONL (v2.1.11) |
| 219 | nosystemd-clock-jump | systemd#1143 — a wall-clock step made PID 1 spin printing "Time has been changed"; the wall clock is stepped a year forward and back (`date -s @epoch`; each step checked) and PID 1 must stay responsive, idle and not churn services (v2.3.5) |
| 220 | nosystemd-dep-failure | systemd#1312 + #6478 — a service whose hard dependency failed must stay down rather than restart-loop, and `slinitctl start` must exit non-zero when the start ends in failure (v2.3.5) |
| 221 | nosystemd-logout-survivors | Debian #825394 — nohup'd jobs, tmux and screen must survive their session ending; the most-cited systemd complaint from users who leave work running over ssh (v2.3.5) |
| 222 | nosystemd-efivarfs-ro | systemd#2402 — efivarfs must be mounted read-only, so a careless recursive delete cannot wipe EFI variables and brick the firmware (v2.3.5); boots under OVMF with `efivarfs.ko` loaded before slinit, so the filesystem is mountable; SKIPs without OVMF on the host |
| 223 | nosystemd-journald-restart | systemd#6620 — restarting the journal daemon must not silence already-running services; slinit's events sit in PID 1's own ring, so no service writes into a closed pipe (v2.3.5) |
| 224 | nosystemd-numeric-username | systemd#6237 — a `run-as` value naming an account like `0day` must resolve as a *name*, not be read as UID 0 and run as root (v2.3.5) |
| 225 | pid1-signal-survival | Not from the nosystemd list: PID 1 must not die from a signal a local root can send it. Host-driven — the harness presses the real Ctrl+Alt+Del (v2.3.6) |
| 226 | systemd-unit-nginx | A stock systemd `.service` unit runs a real daemon: resolution from `/etc/systemd/system`, `Type=forking` → `bgprocess` with the PID from `PIDFile`, `RuntimeDirectory`, `PrivateTmp`, `NoNewPrivileges`, `ExecStop`; `reload` re-reads the unit without touching the daemon |
| 227 | analyze-plot | `slinitctl analyze plot` renders the boot as an SVG timeline that agrees with `analyze time` |
| 228 | cron-persistent | `cron-persistent` catch-up from the on-disk last-run store; jitter and fixed jitter do not break the interval loop |
| 229 | sigpwr-power-hook | `SIGPWR` + `/run/powerstatus` — the sysvinit UPS contract, which only a real PID 1 can prove |
| 230 | path-activation-arm-storm | Several path triggers firing at arm time, during the load, do not stall the loader |
| 231 | follow-pid | `follow-pid` adopts a process slinit did not start, from the pid its owner writes; stopping the service signals it, and a pid file that appears late is waited for |
| 232 | stderr-rotation | `stderr-logfile-max-*` rotates the stderr file on its own policy, independently of the stdout one |
| 233 | restart-on-success | `restart = on-success` keeps a service going while it exits 0 and stops at the first failure (launchd `KeepAlive{SuccessfulExit}`) |
| 234 | standard-input-file | fd 0 reads from a file (launchd `StandardInPath`); a missing file fails the start instead of leaving an empty descriptor |
| 235 | condition-network-online | `condition-network-online` agrees with the machine, in both directions |
| 236 | socket-multicast-group | the multicast membership reaches the kernel, is absent without the directive, and is released on stop |
| 237 | rusage | `slinitctl rusage` in its three scopes, end to end, with the numbers checked rather than only the exit status |
| 238 | socket-accept-inetd | inetd `nowait`: a real TCP connection reaches a per-connection instance with the connected socket on stdio |
| 239 | start-on-mount | a service starts when a filesystem is mounted, which inotify cannot see |
| 240 | skipped-is-visible | a service skipped by an unmet `condition-*` is distinguishable from one that ran, though both read STARTED |
| 241 | control-concurrency-storm | the mutating control verbs from many connections at once; PID 1 must survive |
| 242 | stop-command-completion | a service does not report STOPPED while its stop-command is still running |
| 243 | syslog-dev-log | PID 1 serves `/dev/log` into the journal for syslog(3) clients |
| 244 | manager-securebits | `slinit --securebits` reaches every service through slinit-runner |
| 245 | stop-restart-wait | `stop` and `restart` wait for the outcome, as `start` does |
| 246 | start-when-idle | `start-when-idle` (systemd `Type=idle`) waits for the other starts, at most five seconds |
| 247 | enable-disable-wait | `enable` waits for the start and `disable` for the stop, as dinitctl does; `disable` leaves up what something else requires |
| 248 | read-write-paths | a path carved out of `protect-system = strict` is writable, probed from inside the service |
| 249 | scripted-interrupted-start | a stop cancels a start-interruptible scripted start: the stop command runs and it is not a failure |
| 250 | scripted-timeout-no-stop-timeout | a timed-out scripted start command ignoring SIGINT is still killed with `stop-timeout = 0` |
| 251 | stop-command-run-as | the `stop-command` of a `run-as` service runs as that user |
| 252 | rm-dep-while-waiting | `rm-dep` of the dependency a service waits on lets it start |
| 253 | waits-for-restart-after-dep-stop | a `waits-for` dependency the operator stopped does not block the dependent's auto-restart |
| 254 | pidfile-pid1-refused | a `pid-file` naming PID 1 is refused (a stop used to SIGTERM init) |
| 255 | protect-system-submount | `protect-system = strict` makes a filesystem mounted below `/` read-only too |
| 256 | unload-held-by-monitor | `unload` is refused while slinit-monitor holds the service |
| 257 | name-dotdot-refused | a service name with a `..` path element cannot load a file outside the service directories |
| 258 | infinity-timeouts | `start-timeout`/`stop-timeout = infinity` load and mean no limit |
| 259 | protect-system-keeps-mount-flags | the read-only remount keeps a mount's own `noexec`/`nosuid`/`nodev` |
| 260 | protect-kernel-tunables-sys-ro | `protect-kernel-tunables` makes `/sys` read-only in the service |
| 261 | chroot-non-process-refused | `chroot` on a scripted service is refused at load instead of being ignored |
| 262 | journal-vacuum-keeps-active-file | `slinit-journalctl --vacuum-*` keeps the file slinit-journald opened on an earlier day |
| 263 | journal-flush-keeps-persistent | `--flush` moves the volatile journal in without overwriting the persistent same-day file |
| 264 | tmpfiles-mode-and-symlink | slinit-tmpfiles keeps a mode's sticky bit and does not chmod through a symlink at a `d` path |
| 265 | process-interrupted-start-escalates | an interrupted process start escalates to SIGKILL at stop-timeout; a closed readiness fd brings the process down |
| 266 | seccomp-log-keeps-deny | a call refused by `system-call-filter` stays refused when `system-call-log` lists it too |
| 267 | protect-home-submount | `protect-home = read-only` makes a filesystem mounted below `/home` read-only too |
| 268 | pass-cs-fd-at-boot | `options = pass-cs-fd` works for a boot-started service (`slinitctl --use-passed-cfd`) |
| 269 | chroot-runner | `chroot` + `no-new-privs`: a runner planted inside the jail never runs; the service runs jailed with NoNewPrivs and `working-dir` resolved in the jail |
| 270 | postfork-attrs-first-child | a FIFO service's at-once forked child is FIFO 20 (reset-on-fork = no) and has its `rlimit-nofile`: the runner waits at a start gate until slinit has set them |
| 271 | getty-reclaims-tty | slinit-getty (with `new-session = yes`) takes a stale tty back: root-owned, mode 0620/0600, vhangup survived, tty2 its controlling terminal |
| 272 | runas-aux-commands | `exec-condition`, `cron-command` and `healthcheck-command` of a `run-as = nobody` service run as nobody, not root |
| 273 | seedrng-refuses-symlinks | slinit-seedrng removes planted `seed.*` symlinks without reading or writing through them: a dangling link's target is never created |
| 274 | hook-timeout-kills-group | a `pre-start-command` / `pre-stop-hook` killed by `hook-timeout` takes its backgrounded children with it |
| 275 | ssd-exec-symlink | slinit-start-stop-daemon `--exec` through a symlinked dir (merged /usr) finds the daemon; an `--exec` busybox applet link matches no other busybox process |
| 276 | systemd-exec-comment-continuation | a `#`/`;` comment line inside a backslash-continued `ExecStart=` is skipped for a directly loaded `.service` unit |
| 277 | slinit-mount-bind-flags | an autofs `bind,ro,noexec` unit from slinit-mount gives a read-only, noexec bind (mountinfo, write and exec refused); skips without `autofs4.ko` |
| 278 | slinitctl-edit | `slinitctl edit NAME` opens the file the service was loaded from, and the change is live afterwards |
| 279 | slinitctl-start-all | `slinitctl start-all` starts every loaded STOPPED service and passes over `manual = yes`, `refuse-manual-start = yes` and a service pinned stopped |
| 280 | slinitctl-v5-queries | the dinit-v5 wire queries: `status5` for a running service, an exited process and a failed exec; `list5`; `query-name`; `query-load-mech` |
| 281 | failure-conditions-start-delay-ms | `failure-conditions`, `start-delay`, `depends-ms`, `rlimit-memlock` and `rlimit-as`, each checked by what it changes |
| 282 | no-boot-marker | `no-boot-marker = yes` suppresses the `[ OK ] name` boot-console line, and only for that service |
| 283 | stops-last | `options = stops-last` keeps a service, and what it hard-depends on, running until every other service has stopped at shutdown |
| 284 | reuseport-stderr-rotate | `socket-reuseport` lets two instances share one TCP port (without it the second gets EADDRINUSE); `stderr-logfile-rotate-time` rotates the stderr log |
| 285 | boot-missing | no boot service file: PID 1 survives, logs the load failure, parks at the recovery menu with the control socket answering (runner outside the graph, see `rootfs/sbin/init` below) |
| 286 | boot-unparseable | a syntax error in the boot file: the error names `/etc/slinit.d/boot:3`, never "not found"; recovery menu, socket answers |
| 287 | boot-dep-broken | boot's hard dependency does not parse (soft one absent): the error names it; a `start` sent while the menu is up returns instead of hanging |
| 288 | boot-dep-cycle | a cycle reachable from boot (through a `waits-for` edge too) is refused at load as a cyclic dependency |
| 289 | boot-hang | a boot dependency that never becomes ready (no start timeout): boot stays STARTING, `list`/`status`/`boot-time` answer, Ctrl-Alt-Del (SIGINT to PID 1) stops the hung service at once |
| 290 | svcdir-oddities | a FIFO, a dangling symlink, a directory, a 10 MiB one-line file in `/etc/slinit.d`: each start fails at once with the reason in slinit's log; 10 MiB of comments then a description loads |
| 291 | svcdir-missing | `/etc/slinit.d` absent: PID 1 survives at the recovery menu, socket answers, a start reports not found |
| 293 | bootmode-emergency | `emergency`: no service graph, a shell under PID 1, the console says so and how to leave, socket answers |
| 294 | bootmode-single | `single`: rescue mode, as 293 |
| 295 | ro-root | read-only root at boot: /var writers (scripted write, `state-directory`, `logfile`) fail on their own and promptly, a /run writer works, boot completes |
| 296 | hostname-machineid-garbage | garbage `/etc/machine-id` (was a kernel panic) and `/etc/hostname`: boot completes, events are emitted, the hostname is sane |
| 297 | confd-overlay-bad | a `/etc/slinit.conf.d` overlay with a syntax error, or a directory in its place, fails only its service, naming the overlay file and line |
| 298 | kcmdline-t-after-word | `splash -t kcmd-target`: the -t after a stray kernel word is honoured, boot is not started in its place |
| 299 | kcmdline-dash-s-after-word | `splash -s`: boots normally to boot; `splash` is not a service (a -s that disabled the kernel-word filter sent this to the rescue menu) |
| 300 | kcmdline-dash-s-around-word | `-s auto -s`: boots normally to boot; `auto` is not a service |
| 301 | kcmdline-m-after-word | `splash -m kcmd-target`: as dinit, only the words after -m are services |
| 302 | kcmdline-oddities | unknown options, a bad `-F` value, `-s`, stray words, a KEY=VALUE word and a ~1.6 KB line: `-t no-such-svc -t boot` after them are both honoured, boot starts, the KEY=VALUE reaches services |
| 303 | stop-in-restart-delay | `stop` (plain and `--force`) while a crashed service waits out its restart delay stops it for good: no further run, target `stop` |
| 304 | shutdown-unpins-starting | a nested instance's poweroff with a triggered service pinned while STARTING finishes in seconds instead of waiting out the emergency timeout |
| 305 | add-dep-hard-needs-started-target | a hard `add-dep` from a running service to a stopped one is refused and leaves no edge; `waits-for`, and a hard edge to a started service, are still accepted |
| 306 | logbuffer-after-restart | a `log-type = buffer` service restarted while a setsid'd child holds its old stdout: the new run's 100 KB reach catlog, the run does not block |
| 307 | reload-drops-logfile | reloading a stopped service whose file lost `logfile` and `stderr-logfile` stops its output going to the old files |
| 308 | shutdown-time-typo | `reboot 10:3O`, `poweroff +5min`, `halt now-ish` exit 2 and shut nothing down; a valid time still schedules |
| 309 | fifo-does-not-freeze-pid1 | an env-file FIFO and a log-file FIFO with nobody on the other end leave PID 1 answering; the log FIFO fails the start; `/dev/null` is still an env-file |
| 310 | hostname-comment-fqdn | `/etc/hostname` with a comment, a blank line and `node-310.example.com.`: the hostname is the name line, without the trailing dot |
| 311 | ondemand-trigger-limit | an on-demand process that exits without accepting its client: clean exits are held to the trigger window's rate and the service stays up, failed ones stop at the limit of 20 and fail it (v4.0.3: ~4000 launches in 3 s) |
| 312 | pidfile-foreign-pid-refused | a `run-as = nobody` bgprocess whose pid file names a root process: not adopted, and the root process survives the stop; one naming its own daemon is adopted and stopped |
| 313 | pin-leftovers | a start pin is not left on a dependency after `rm-dep` of the edge that carried it, nor on a `depends-ms` dependency pinned while it was starting; a nested instance's poweroff then finishes at once |
| 314 | supervise-daemon-respawn-leak | a crash-looping daemon under `slinit-supervise-daemon` with a `--stdout-logger`: the supervisor's descriptors stay flat and old loggers exit (v4.0.3: +5 descriptors and one stray logger per respawn) |
| 315 | add-dep-prepared-by | `add-dep`/`rm-dep ... prepared-by` succeed and the edge really comes and goes (v4.0.3: always "reply 52") |
| 316 | stop-in-restart-delay-with-dependent | a stop in a restart delay with a `depends-on` dependent STARTING (waiting for the restart): no further run, the dependent is stopped too, a nested poweroff finishes at once |
| 317 | abandoned-restart-with-dependent | a restart parked on its delay because a dependent (waits-for, then depends-on) started while the service was stopping, then called off: a nested poweroff still finishes at once (fails only with both 3766b90 and 5f02f2b removed) |
| 318 | thread-count-flat | a nested instance running 150 processes, 150 with an output-logger and 150 idle on-demand sockets stays on a fixed set of OS threads (HEAD 22; v4.0.3 607) |
| 319 | pin-shutdown-holds | three pin paths that left a service for the shutdown to wait out, each on its own nested instance: a start refused by the dependency's stop pin (c83cad8), a service pinned while STARTING with a dependency still starting (54dd6e5), two failed starts leaving the leaf pinned (9bf0acc) |
| 320 | rm-dep-wakes-stopping-dependency | `rm-dep` of the edge a stopping dependency was waiting on lets it finish stopping; a nested poweroff finishes at once |
| 321 | pidfile-symlink-path | a `run-as = nobody` bgprocess reaching root's own pid file through a symlink in a directory nobody owns: not adopted, the root process survives; a root daemon's pid file in its user's directory (no symlink) is still accepted |
| 322 | cpu-affinity-all-threads | a nested `slinit --user --cpu-affinity 0` in a two-CPU VM: every one of its threads, and every hook it forks, is on CPU 0 (v4.0.3: 9 of 10 threads and 20 of 20 hooks were not) |
| 323 | control-socket-reopen-after-failed-bind | a nested instance whose control socket cannot be bound at start, fixed and SIGUSR1'd: the first connection is answered (v4.0.3: nil-pointer panic) |
| 324 | shared-logger-producer-fd | 30 start/stop cycles of a process and of a scripted shared-logger producer on a nested GOGC=off instance: its descriptors stay flat (v4.0.3: +30 each) |
| 325 | journald-dirty-file-rotated | a binary `slinit-journald` killed with SIGKILL and restarted sets the file left online aside and starts a new one; the directory still reads |
| 326 | stop-pin-spares-reached-milestone | a stop pin refusing a stopping service's restart fails the dependent waiting on it, but spares a `depends-ms` dependent already past its milestone, which goes on to STARTED (v4.0.3 fails on the first, c83cad8; without 5afa5d2 on the second) |
| 327 | user-instance-low-nproc | a `slinit --user` run as nobody under `ulimit -u 20` starts, runs its service and answers (without 0f1c71d the thread reserve alone exceeded the limit and it died at start) |
| 328 | journald-restart-no-duplicates | a binary slinit-journald restarted cleanly, then after SIGKILL, does not write PID 1's backlog again (v4.0.3: 442 entries became 884, then 1326); and on PID 1's own events socket, through a racing restart and a clean one, every event of PID 1's ring ends up in the journal (a high-water-mark filter lost 6) |
| 329 | more-fifos-do-not-freeze-pid1 | a FIFO as lock-file, condition-file-value source, load-credential source and as the service description itself: PID 1 keeps answering after each (v4.0.3 stopped answering) |
| 330 | prepared-by-reruns-on-restart | prep (scripted, `prepared-by` of app) runs before each of app's runs: the first, an automatic restart after a crash, and a `slinitctl restart` (with the prepared-by restart taken out of Stopped() the log reads prep app app) |
| 331 | start-delay-and-hook-timeout | a `start-delay = 4` service waits in STARTING while another starts at once, then starts after the delay; a 3 s pre-start-command fails the start with `hook-timeout = 1` (within 2 s) and is let finish with 10 (fails with either setter made a no-op) |
| 332 | condition-service-started | with the named service down, a `condition-service-started` service is skipped (its command never runs) and an `assert-service-started` one fails, and neither starts it; with it up both run (fails with the check made always true) |
| 333 | sd-notify-readiness | `ready-notification = sd-notify`: a service stays STARTING through an early `WATCHDOG=1` and is STARTED on `READY=1` sent with `slinit-notify`; a systemd `Type=notify` unit loaded directly does the same (fails with the notify dispatch removed) |
| 334 | part-of | `part-of:` under PID 1: a restart of the named service restarts the member (new pid), a stop of it stops the member, a stop of the member leaves it alone; a systemd unit's `PartOf=` loaded directly does the same (fails with the propagation removed) |
| 335 | socket-unit-pair | a systemd service's `.socket` unit is read with it: the daemon is handed `LISTEN_FDS=1`, the socket exists in a directory slinit created, with the unit's `SocketMode=`; a socket with `Accept=yes` and only its template loads as the pair's name and runs the template's command once per TCP connection (fails with the socket unit not read) |
| 336 | send-sighup-and-clean | `send-sighup`: a service ignoring SIGTERM stops at once on the hangup, not at its 30s stop-timeout; `slinitctl clean` then removes the cache directory by default and the state directory only with `--what=state`, and refuses a running service (fails with the hangup dropped and with clean removing nothing) |
| 337 | conflicts-on-failure | starting either side of a `conflicts:` pair stops the other; a service that exits 1 with no restart starts its `on-failure:` service, one that exits 0 does not; an `upholds:` service is started with its upholder and again after it is stopped, and left stopped once the upholder is down (fails with each removed) |
| 338 | reload-command | `slinitctl reload-signal` runs a `reload-command` with `$MAINPID` the service's main pid, fails when it fails, and runs a systemd unit's `ExecReload=` command (fails with the command not run) |
| 339 | private-devices | a `private-devices` service has /dev/null and the pseudo devices, no /dev/kmsg, and CAP_MKNOD out of its bounding set (fails with the runner flag not passed) |
| 340 | unit-env-at-run-time | a systemd unit's `ExecStart=` gets `$OPTS` from its `EnvironmentFile=` split into words, `${X}` from `Environment=` as one argument, and `Environment=`'s variables in its environment (fails before 4.1's run-time expansion: `[][inline]`) |
| 341 | start-on-calendar | a oneshot job with `start-on-calendar` every second and `manual = yes`, only loaded, is run by the calendar more than once in 4s; a reload dropping the setting disarms it; a systemd oneshot unit with a `.timer` (`OnCalendar=` every second) is run by it likewise; `start-on-boot-sec` past runs once, `start-on-unit-active-sec = 1s` reruns; `list-timers` lists them (fails with the loaded hook not arming it) |
| 342 | device-filter | `device-policy = closed`: /dev/null opens, /dev/kmsg is denied to a root service; `strict` + `device-allow = /dev/kmsg r`: kmsg opens for reading only, /dev/null not at all; no filter: kmsg opens; a reload widening the list + restart replaces the program on a cgroup kept alive by a child, and one removing it detaches it; a `reload-command` keeps the device of a node that is gone and applies an entry added since the start (fails with the filter not attached, and with the old program not detached) |
| 343 | ip-filter | `ip-address-deny = any` + `ip-address-allow = 127.0.0.1`: 127.0.0.1 answers ping, 127.0.0.2 (the loopback too) does not, netlink still works; `ip-address-deny = 127.0.0.2` alone blocks only it; no filter reaches both; a reload removing the filter + restart on a kept cgroup lifts it (fails with the filter not attached, and with the old one not detached) |
| 344 | mounts-for | /etc/fstab names /mnt/t344 (noauto): a service with `assert-mounts-for = /mnt/t344/data` fails to start until it is mounted, then starts; one asserting a path with no fstab mount point on the way starts (fails with the check always holding) |
| 345 | keyring-mode | a service with `keyring-mode = private`, run after one without it, sees a `_ses` keyring in /proc/keys the first did not: a session keyring of its own (fails with the keyring not joined) |
| 346 | run-as-login-env | a service with `run-as = daemon` sees HOME, USER, LOGNAME and SHELL from daemon's passwd entry, in its main command and its stop-command; `environment = HOME=/srv/own` wins over the default; a root service keeps PID 1's HOME (fails before 4.2.0: `HOME=/`) |
| 347 | systemctl-script-verbs | `try-restart` leaves a stopped service stopped and restarts a started one (new pid); `is-active --quiet` after the verb prints nothing and answers by exit status; `is-enabled` reads the `waits-for.d` link (exit 0/1, 4 for no such service); `is-system-running` says running or degraded once booted, `--wait` is bounded by `-w`, and a failed service makes it degraded with the word alone on stdout; `list --failed` names only the failed ; `--no-block` and `--no-pager` are taken before the verb (4.21.0) (fails before 4.6.0: the verbs did not exist) |
| 348 | extend-timeout | a service with `start-timeout = 2` that asks for more time with `EXTEND_TIMEOUT_USEC=` every second reaches STARTED after 5 s; one that does not ask times out; the same request holds off a 2 s watchdog (fails before 4.6.0: the request was ignored) |
| 349 | watchdog-notify | `WATCHDOG=trigger` restarts a service with or without `watchdog-timeout`; `WATCHDOG_USEC=2000000` shortens a 60 s watchdog (also sent with READY=1 in one datagram) and arms one where none was set; `WATCHDOG_USEC=0` turns a 3 s watchdog off; a control service is not restarted (fails before 4.6.0) |
| 350 | restart-reset | a failing service with `restart-delay-step = 2` waits 0.5, 2.5 s between restarts; after it sends `RESTART_RESET=1` the next wait is 0.5 s again, not 4.5 (fails before 4.6.0) |
| 351 | reload-notify | `slinitctl reload-signal` waits for a `reload-notify` service to send RELOADING=1 then READY=1 (>= 2.5 s), fails after `-w 2` for one that never does, and returns at once with `--no-wait` (fails before 4.6.0) |
| 352 | reload-or-restart | `reload-or-restart` reloads a service with a reload-signal (same pid, trap ran) and restarts one without; `try-reload-or-restart` leaves a stopped service stopped, `reload-or-restart` starts it; `daemon-reload` is accepted (fails before 4.6.0) |
| 353 | tmpfiles-modifiers | as root: `d-`, `L+`, `r!` apply, a `d` line without mode/owner leaves an existing directory's owner and mode, a bad line does not drop its file, and sysusers plans `u!` once (fails on 4.5: unsupported "d-", directory re-owned to root, u! unplanned) |
| 354 | notify-exec | a service whose command is `slinit-notify --ready --status=serving --exec ; /bin/sleep 1000` is STARTED, its main process is the sleep, and StatusText is kept (fails before 4.6.0: unknown option) |
| 355 | list-dependencies | the tree below a service shows its waits-for and depends-on chain with started marks and leaves an after: edge out; a stopped leaf is marked not running; --reverse climbs from the leaf to the top (fails before 4.6.0: unknown command) |
| 356 | no-exec-paths | a script under a no-exec path exits 126, one under an exec-paths hole below it runs, a no-exec path below an exec path stays no-exec, the host keeps exec, and show reports it (fails before 4.6.0: unknown setting) |
| 357 | network-namespace-path | (and ipc-namespace-path) a service joins another's network namespace through /proc/PID/ns/net, its /sys/class/net lists only that namespace's lo, the mounts below /sys are kept, and a path to an IPC namespace fails the start (fails before 4.6.0: unknown setting) |
| 358 | mask | mask links a /lib/slinit.d service to /dev/null in /etc/slinit.d, is-enabled says masked, the start is refused and says masked, unmask removes only the link and the service starts (fails before 4.6.0: unknown command) |
| 359 | tmpfiles-remove | as root, `--remove` empties a `D` directory keeping its owner and mode, the `x` path, a sticky file and a tmpfs mounted inside, removes `R`/`r`, leaves a `!` line without `--boot` and creates nothing; `--create --remove --boot` empties, then creates (fails on 4.5: `--remove` refused, exit 2) |
| 360 | detect-virt-cvm | `slinit-detect-virt --cvm` says `none` (exit 1) on plain QEMU, `--list-cvm` prints systemd's table, `condition-security = cvm` skips a service and `!cvm` runs one (fails on 4.5: unknown option, unknown security framework) |
| 361 | tmpfiles-clean | as root, `--clean` with an `mM:` Age removes the old file and the old directory below a `d` line, keeps new ones, the `x` path and with `~` the first level, puts the directory's mtime back, ignores a second `d` line for the same path, and `--dry-run` names the directory (fails on 4.5: `--clean` refused, exit 2) |
| 362 | startup-cgroup | a scripted service in the boot set sees `startup-cpu-weight`/`startup-memory-high` in its cgroup (50, 64M); a process service running when the boot finishes gets `cgroup-cpu-weight` 200 back and keeps its startup `memory.high`; one started after the boot gets its steady weight; a weight `slinitctl set-property` changed during the boot (700) is kept at the boot's end; `startup-allowed-cpus` 0 holds during the boot and gives way to an empty `cpuset.cpus` after it (fails on 4.5: unknown setting) |
| 363 | pressure-export | `memory-pressure-export` (systemd `MemoryPressureWatch=`): a `run-as = nobody` service with its own cgroup and `protect-control-groups` gets `$MEMORY_PRESSURE_WATCH` (its `memory.pressure`) and `$MEMORY_PRESSURE_WRITE` (base64 of `some 150000 2000000` and a NUL, from `memory-pressure-threshold = 150ms`); the file is `nobody`'s, stays writable while `/sys/fs/cgroup` is read-only, and the kernel takes the decoded trigger; `no` is `/dev/null`; a service in the shared cgroup gets nothing; `show` prints `MemoryPressureWatch=no` (fails on 4.6: unknown setting) |
| 364 | reload-propagation | `propagates-reload-to` / `reload-propagated-from` (systemd `PropagatesReloadTo=`/`ReloadPropagatedFrom=`): `slinitctl reload-signal rp-a` delivers SIGUSR1 to rp-a, rp-b (named by rp-a) and rp-c (names rp-a), once each; the stopped rp-d, which names rp-a, stays stopped; a reload of rp-b reaches nothing else (fails on 4.6: unknown setting) |
| 365 | stop-propagation | `propagates-stop-to` / `stop-propagated-from` (systemd `PropagatesStopTo=`/`StopPropagatedFrom=`): a stop of sp-x stops sp-y (named by sp-x) and sp-z (names sp-x); a stop of sp-y or sp-z leaves sp-x up; a `kill -9` of sp-c (`restart = yes`) stops sp-d, which sp-c's restart does not bring back; one of sp-e (`restart-mode = direct`) leaves sp-f up (fails on 4.6: unknown setting) |
| 366 | reload-post | `reload-post-command` (systemd `ExecReloadPost=`): `slinitctl reload-signal rpost-a` runs its reload-command, then its post command with `$MAINPID` = the main process; rpost-b's post command exits 3 and the reload-signal fails; `slinitctl show` lists `ExecReloadPost` (fails on 4.7: unknown setting) |
| 367 | user-manager | a template with `run-as = $1` (the per-user service manager slinit-logind starts): `user-manager@65534` runs `slinit --user` as uid 65534 with its socket in `/run/user/65534`, owned by the user, and its boot from `/etc/slinit.d/user`; a service it starts runs as 65534; stopping `user-manager@65534` takes it down; `user-manager@65534:0`, which would name the group, is refused (fails on 4.7: run-as `$1` taken literally) |
| 368 | job-running-timeout | `job-running-timeout-sec` (systemd `JobRunningTimeoutSec=`) counts from when the start runs: jr-svc (1s), behind a dependency that takes 3s, still STARTING at 2s and STOPPED by 6s; jr-queued (`job-timeout-sec = 1`) already STOPPED at 2s (fails on 4.7: unknown setting) |
| 369 | delegate-subgroup | `delegate-subgroup` (systemd `DelegateSubgroup=`): dg-svc (`delegate = memory pids`, subgroup `supervisor`) runs in `.../369-dg/supervisor`, its payload enables `memory` in the delegated cgroup (refused while that cgroup holds a process), a `reload-command` then runs in `.../369-dg/.control`, and the stop removes the tree; dg-ns adds `namespace-cgroup`, whose root must stay the delegated cgroup (the payload sees `0::/supervisor`; it saw `0::/` while the child was born in the subgroup); dg-bg, a bgprocess with `guess-main-pid`, finds its daemon in the subgroup (fails on 4.9: unknown setting; the reload was refused by the kernel) |
| 370 | mount-api-vfs | `mount-api-vfs` (systemd `MountAPIVFS=`): a chrooted busybox service finds a procfs, `/dev/null`, `/sys/kernel` and a writable `/run` in its jail while the host sees none of the mounts and its own `/run` stays untouched; a jail whose `/proc` is a symlink to a host directory is refused with nothing mounted on the target; without the setting the jail is left as it is; mav-rn adds `restrict-namespaces`, whose seccomp filter refused the mounts while they came after it (fails on 4.9: unknown setting) |
| 371 | private-pids | `private-pids` (systemd `PrivatePIDs=`): pp-on is PID 1 of its namespace and its `/proc` lists at most 3 processes while the host's lists them all and gains no `/proc` mount; pp-tun adds `protect-kernel-tunables`, whose read-only `/proc/sys` must be on the service's `/proc` (mounted after it, the service changed the host's domainname); a bgprocess with it is refused at load, and slinit-check says why; a `reload-command` finds `$MAINPID` and is not PID 1, as a control process stays in the host's PID namespace (fails on 4.9: unknown setting) |
| 372 | socket-bind | `socket-bind-allow` / `socket-bind-deny` (systemd `SocketBindAllow=`/`SocketBindDeny=`): with `tcp:8080` allowed and `any` denied, the service's `nc` listener on TCP 8080 runs while TCP 9090 and UDP 8080 fail with EPERM, and the test's own shell still binds 9090 (fails on 4.9: unknown setting; the first program the kernel saw was refused for an unreachable jump) |
| 373 | sd-notify-mainpid | sd_notify `MAINPID=` (4.14.0): a launcher forks `sleep`, sends `slinit-notify --pid=<daemon> --ready` and exits; the service stays STARTED, the launcher is not rerun, `status` shows the daemon's pid and the daemon's parent is PID 1; killing the daemon restarts the service with the new daemon as main process, and a stop ends it (mutant: `MAINPID=` ignored in `handleNotify` fails 7 of 8 checks) |
| 374 | socket-fdname-symlinks | `socket-fdname` and `socket-symlinks` (4.14.0): a Unix and a TCP `socket-listen` named `ctl` and `web` give `LISTEN_FDS=2`, `LISTEN_FDNAMES=ctl:web`, and fd 3 is the Unix socket (by inode in `/proc/net/unix`); the symlink in a directory slinit made points to the socket while it runs and is gone after the stop; `list-sockets` lists both listeners with the service |
| 375 | slinitctl-log-level | `slinitctl log-level` on PID 1 (4.14.0): reads `warn (main log: info)` at a quiet boot; after `log-level debug` the reaping of an orphan is logged in `/run/slinit/catch-all.log` and is not at the boot level or after `log-level info`; an unknown level exits 2 and changes nothing. `slinitctl status` with no service names a failed service and counts the loaded ones as `list` does |
| 376 | path-unit-ancestors | a systemd `.path` unit (`PathExists=`) read with its `.service` from `/etc/systemd/system`: loading starts nothing, creating the path starts the service; `start-on-path-exists` on `/run/test-376/a/b/ready`, three directories missing at load, fires once the chain and the file are created step by step (4.14.0) |
| 377 | calendar-clock-step | `start-on-calendar` follows a wall-clock step (4.14.0): a job due ~31 minutes ahead runs within seconds when `date -s` steps the clock to 3 s before it, and runs once; waits count sleeps, not `date +%s` |
| 378 | socket-set-environment | `socket-set-environment` (4.14.0): a dependent of a service listening on `/run/test-378.sock` is started with `SL378_BUS=unix:path=...` and `getallenv-global` lists it; a systemd `.socket` with `ExecStartPost=-/usr/bin/systemctl set-environment SL378_FOO=bar` sets `SL378_FOO` when its service starts, and a service started later sees both (mutants: the `GlobalSetEnv` call dropped fails 4 checks; the translator not recognising the `ExecStartPost=` fails 2) |
| 379 | inherit-environment | `inherit-environment` and systemd `PassEnvironment=` (4.14.0): `SL379_A`/`SL379_B` from the kernel command line are in PID 1's environment and a plain service inherits both; `inherit-environment = SL379_B` passes only B while `environment =`, `env-file` and PATH still arrive; a unit with `PassEnvironment=SL379_A` gets only A plus its `Environment=`/`EnvironmentFile=`, and an empty `PassEnvironment=` passes neither (mutants: the filter not engaged fails 3 checks; `PassEnvironment=` not mapped fails 2) |
| 380 | force-stop-pinned | `slinitctl --force stop` of a start-pinned service (4.14.0): refused within the 10 s `timeout`, non-zero, the message says to unpin, the service still STARTED; the same under a pinned dependent, whose refusal says a service depending on it holds the pin; after the unpin the forced stop stops both (mutant: the pin check skipped under force again hangs both stops, 4 checks fail; BusyBox `timeout` exits 143, not 124) |
| 381 | slinitctl-whoami | `slinitctl whoami` (4.14.0): the main pid of test-381 and its forked child both answer `test-381` (no cgroup here: the child is found up the PPid chain), no PID answers the caller's service (`test-runner`); an orphan adopted by PID 1 exits 1, "belongs to no service"; a missing pid beside a good one exits 1, names it, and still prints the good one (mutant: no PPid climb fails the child and the no-PID checks) |
| 382 | slinitctl-list-paths | `slinitctl list-paths` (4.14.0): a `start-on-path-exists` watch is listed as `PATH PathExists SERVICE stopped`, a `start-on-directory-not-empty` one as `DirectoryNotEmpty`, and after the path is created the row says `started` (mutant: the StartOnPathExists show key not read fails 2 checks) |
| 383 | systemd-alias-loop | a systemd alias loop (4.14.0): `/etc/systemd/system/test-383a.service` links to `/usr/lib/systemd/system/test-383b.service` and `test-383b.service` to `.../test-383a.service` (unit files from `.d/rootfs`, so both directories exist at boot); `start` of either fails with "could not be loaded" and PID 1 logs `systemd alias loop: ... (test-383a -> test-383b -> test-383a)`, then still answers and starts a plain alias as its target (mutant: the loop check removed: the chain grows until the guest's kernel panics, "System is deadlocked on memory", no result) |
| 384 | clock-zone-change | `start-on-clock-change` and `start-on-timezone-change` (4.14.0): loading runs none of three scripted jobs; a `date -s` step runs the clock-change job once and a second step runs the finished job again; installing `/etc/localtime` (Etc/GMT-2 from `.d/rootfs`; the image has no tzdata) runs only the zone-change job; the job with neither never runs (mutants: the step not dispatched to clock triggers fails 5 checks; the zone change not dispatched fails 2) |
| 385 | socket-accept-listen-fds | `socket-accept-fds = listen-fds` (4.18.0) under PID 1: the supervised process is `slinit-inetd --fds=listen-fds -- ...`; a TCP connection reaches the instance as fd 3 with `LISTEN_FDS=1`, `LISTEN_FDNAMES` the `socket-fdname` (`connection` without one) and `LISTEN_PID` equal to the instance's `$$` and not the helper's pid; the instance reads the peer's data from fd 3, its stdout does not reach the peer, and the service stays STARTED (mutants not yet run) |
| 386 | nested-slice-limits | the limits of a service in a nested slice reach the kernel when nothing had enabled the controllers in the root cgroup, and a service in the slice above still gets a cgroup of its own |
| 387 | restart-refuse-manual-start | a restart of a running service with `refuse-manual-start` is refused before anything is stopped: it and its dependent keep running as the same processes |
| 388 | socket-accept-peer-env | `REMOTE_ADDR`, `REMOTE_PORT` and `SO_COOKIE` in a `socket-accept` instance (4.21.0) under PID 1, with the connection on stdio and as fd 3: the port is looked up in `/proc/net/tcp` with the listener's, so it is the client's; the service's own `REMOTE_ADDR`/`REMOTE_PORT` do not win; the cookie is a number that differs between two connections; an IPv4 client of an IPv6 listener is `127.0.0.1` |
| 389 | private-users | `private-users` (4.21.0) under PID 1: a root service with it is uid 0 but sees another user's file as 65534's and may not read it, where the same service without it reads it; with `run-as`, a supplementary group and `protect-system = strict`, `private-devices`, `private-pids` the service has its own ids and the kernel's maps list root and its ids only; `rlimit-nofile = 999:1000` and an `rlimit-nproc` above PID 1's hard limit arrive whole; with `user.max_user_namespaces = 0` the start fails, nothing runs and `status` points at the limit; under `private-users` and `namespace-user` alike a link of uid 1234 on the way to a `read-write-paths` entry fails the start, where root's is followed; beside `protect-proc` the service is refused at load with the reason (run so far in a user namespace on a development host, not in the VM) |
| 390 | tmpfiles-purge | `slinit-tmpfiles --purge` as root (4.21.0): the path of a line marked `$` goes with what is in it, and only that; what another line names stays, as do a sticky file and a filesystem mounted inside; a line that conflicts with an earlier one is ignored; a line that does not parse refuses the whole purge, and without a file named nothing runs; `--dry-run` removes nothing; `--purge --create` makes anew what it purged |
| 391 | socket-accept-small-limits | `rlimit-as = 64M`, `rlimit-data`, `rlimit-nproc`, `rlimit-stack` and `rlimit-nofile = 999:1000` on a `socket-accept` service (4.21.0) under PID 1: the service starts and a connection's instance has all five in `/proc/self/limits`; the client of a service whose program is missing reads nothing |
| 392 | finish-command-scripted | `finish-command` on a scripted and a bgprocess service (4.21.0): it runs after the `stop-command`, the service STOPPING meanwhile, with the exit code, `SERVICE_RESULT`, `EXIT_CODE` and `EXIT_STATUS`; after a start that failed, without the `stop-command`; after a daemon that was killed, before its restart, and after its stop (before 4.21.0: ignored with a warning) |
| 393 | wants | `wants:` (4.21.0): a service starts the one it wants beside itself, and with `before:` on it after itself; both stop with it; the failure of a wanted service does not reach it; two services that want each other are refused; a systemd unit with `Wants=` and `Before=` on one service starts first (before 4.21.0: `wants:` is an unknown setting, and the unit started second); a unit that fails does not keep the one it wants from starting |
| 394 | runtime-directory-mount-left | A tmpfs and a bind mount below a service's `runtime-directory` keep their files when the service stops, and the rest of the directory goes; without the mounts all of it does (4.21.1: PID 1 deleted the files on both) |
| 395 | remove-ipc | `remove-ipc = yes` removes the file and the directory the `run-as` user left in `/dev/shm`; a root-owned file, a root-owned link with its target and a file system mounted there stay |
| 396 | coredump | A crash goes from the kernel through `core_pattern` to `slinit-coredump`: recorded with uid and signal, listed by `slinit-coredumpctl`, the core given back as an ELF file; with `ulimit -c 0` recorded without a core |
| 397 | journal-rotate-vacuum | `slinit-journalctl --rotate --vacuum-size=1` empties the journal of a running `slinit-journald`, jsonl and binary, also ten times in a row, and the daemon goes on recording (4.21.1: only rotated) |
| 398 | cgroup-lifecycle | A service's real cgroup: with `exit-type = cgroup` a stop after the main process has gone ends the worker left in the cgroup and removes it; a frozen service outlives two `watchdog-timeout`s and goes on after the thaw; `cgroup-memory-max` taken out of the description is lifted at the next start in a cgroup that `kill-mode = process` kept (4.22.0) |
| 399 | switch-root | `slinitctl switch-root` refuses a directory inside a mount, a plain directory and an init only the initramfs has; then a real switch from a shared `/` to a tmpfs whose init is slinit: `/run` is kept, the old processes are gone, the old root's memory is freed |
| 400 | switch-root-exec-fails | An init that cannot be executed leaves a shell on the console rather than a PID 1 with nothing running, and a second switch-root from that shell works |
| 401 | soft-reboot | `slinitctl soft-reboot` for real: PID 1 executes itself on the same kernel boot, the old processes are gone, a service started by hand is up again, one that was not is not, and what was logged after `slinit-journald` had stopped is in the journal (4.21.1: lost at the exec) |
| 402 | late-mounts | File systems the boot mounts after the services are loaded: a `start-on-path-exists` path on one starts its service, a time missed since the record of a `start-on-calendar-persistent` service on one is caught up, and one that has never run gets a record without being started (4.21.1: none of these) |
| 403 | bounding-set-inherited | A root service with `capabilities =` does not get one that `capability-bounding-set` or `protect-clock` takes away: not in CapInh, CapAmb or CapEff; one left in the bounding set is passed on (4.21.1: it kept them) |
| 405 | template-instance | `foo@bar` with only `foo@.service` on disk: the instance starts, its specifiers are its own, and so does the instance its `Wants=` names |
| 415 | slinit-mount-expiry | `slinit-mount`: idle mounts are taken down, a direct one too, one in use stays, and nothing is left mounted after the stop (4.21.1: a direct mount never expired and stayed after the stop); needs autofs, as 277 |
| 418 | ssd-user-capabilities | `slinit-start-stop-daemon` and `slinit-supervise-daemon` with `--capabilities` and a user: the daemon runs as that user with that one capability, and can be stopped (4.21.1: it never started) |
| 430 | tty-reset-after-stop | `tty-reset` (4.22.0): a service that leaves `/dev/tty9` raw and without echo is stopped, and the terminal has line mode and echo again; without `tty-reset` `/dev/tty8` stays raw, and a service started on it with `tty-reset` finds it reset |
| 431 | socket-unit-options | a socket unit shaped like `rpcbind.socket` (4.22.0): `0.0.0.0` and `[::]` on one port with `BindIPv6Only=ipv6-only` both open and the IPv4 one is IPv4 alone; `DirectoryMode=0700` on the directory made for its Unix socket; `NonBlocking=yes` passes every listener with `O_NONBLOCK` |
| 432 | oneshot-output-journal | what a `Type=oneshot` unit prints is in the journal (4.22.0): stdout and stderr of the start command, the stop command's output; `StandardOutput=null` keeps it out |
| 438 | socket-bind-unspec | `socket-bind-deny` judges a bind of an IPv4 socket with an `AF_UNSPEC` address, which the kernel takes for `0.0.0.0` (4.22.0): refused with `EPERM` on a port not allowed, let through on the allowed one, and let through outside the service |
| 447 | notify-getopt | a service whose command is `slinit-notify --status serving --ready --exec ; /bin/sleep 1000` (the value as the next word, as systemd-notify takes it) is STARTED, runs as the sleep and keeps StatusText (fails before 4.22.0: unknown option `--status`) |
| 453 | systemd-unit-edges | `slinit-systemd-convert` on a unit with `\r` line ends, an empty `Sockets=` / `Wants=`, `RuntimeDirectory=./a///./b/.`, `SystemCallFilter=~uname:EWHAT`, `RootDirectory=` with `Type=oneshot`, `SystemCallArchitectures=s390x` and `%z` (4.22.0): the first three are read as systemd reads them, the ones that slinit cannot confine refuse the unit, and `%z` is said to be no specifier of systemd (fails before 4.22.0) |
| 456 | fd-store-device | a character device stored with `slinit-notify --fd` under a name with slashes, as slinit-logind keeps a session's devices, comes back to the process started after a SIGKILL as fd 3, with its name and `LISTEN_PID`, and only once |
| 468 | systemd-exec-edges | what the process of a systemd unit gets (4.22.0): `ReadOnlyPaths=-PATH` on a path made after the unit was read, binds from below `TemporaryFileSystem=`, `ProtectHome=tmpfs` and `PrivateDevices=`, a command without a slash found in the service's `PATH`, `$STATE_DIRECTORY` and `$RUNTIME_DIRECTORY`, `SupplementaryGroups=` without `User=`, and a `SystemCallFilter=` that takes a call away with an errno of its own (fails before 4.25.0) |
| 475 | lifetime-cgroup | two systemd units without `Slice=` whose life is read from their cgroup: `Type=forking` without `PIDFile=` starts, its daemon is the main process and the service ends with it; `ExitType=cgroup` goes on with the background job of a shell that has exited, a signal reaches the job, and the service ends with it (fails before 4.22.0: the first did not start, the second ended with the shell) |
| 476 | unit-links-results | what slinit misread in systemd units or passed over (4.22.0): a link to an instance that only its template describes is that instance; a link in `NAME.service.wants/` and the socket of a `Type=oneshot` service are warned about, a missing `EnvironmentFile=-PATH` is not logged; `slinit-check` looks at a unit's command; `OOMPolicy=kill` ends the run with `SERVICE_RESULT=oom-kill`, also when the kernel took the main process; `list-timers` shows the start that waits for its randomized delay |
| 478 | login-bus | slinit-logind on a real system bus with polkitd: three users log in, on two terminals and from another machine; signals and properties of sessions, users and the seat, the switch between the terminals, `Lock` and `LockedHint`, block and delay locks, a scheduled shutdown and its cancel; after a SIGKILL of the daemon the sessions, the locks and the times of the logins (4.22.0) are as before, and sessions still end with their leaders; SKIPs without the `bus` image |
| 479 | settings-bus | on the same bus, 46 calls that change something, made by another user, are refused by slinit-logind, slinit-hostnamed, slinit-timedated and slinit-localed, with polkitd's defaults and without polkitd, and a polkit rule's yes and no count; then every setting is made over the bus: the value read back, `PropertiesChanged`, the file left (`SetStaticHostname` did not return before 4.22.0); SKIPs without the `bus` image |
| 480 | no-passwordless-shell | the guest has no `sulogin`, so `slinit.debug-shell` gives no shell: one that asks for no password needs `slinit.passwordless-shell` too |
| 481 | restart-dependents | `slinitctl restart` of a service restarts the dependents that were up and leaves its dependencies up, whoever else holds them (until 4.22.0 the dependents stayed down) |
| 482 | restart-while-starting | `slinitctl restart` of a service that is still starting: its command runs again, and a dependent that waits for it goes on waiting and comes up with it (until 4.22.0 the dependent was left down) |
| 483 | cgroup-changed-by-reload | a reload gives a running service another cgroup, which is for its next start: the service stays in the cgroup it was started in, and its stop ends what is there and removes it (until 4.22.0 the stop looked in the new one and left processes behind) |
| 487 | login-vt-user | slinit-logind on a real system bus and real terminals: a free terminal gets its `autovt@ttyN` when it is switched to (`NAutoVTs=`), one past the number does not; twenty logins on a terminal each right behind the death of its last session's leader, none refused; the D-Bus object tree; `TerminateUser` takes a lingering user's service manager down, and enable-linger brings it back (4.23.0) |
| 492 | trigger-env | a service its `.path` unit starts has `TRIGGER_UNIT` and `TRIGGER_PATH`, one started by hand has neither; `slinitctl kill --kill-whom=main` reaches the main process and not its child, a plain `kill` both; `show` has `NeedDaemonReload` and `FreezerState` (4.23.0) |
| 493 | alias-dropins | `alias493.service` is a link to `real493.service`: the drop-ins of both names apply, whichever name starts it (4.23.0) |
| 502 | path-unit-oneshot | a `.path` unit (`PathChanged=`) with a `Type=oneshot` service from `/etc/systemd/system` (4.23.0): loading starts nothing, and each of three files put in the directory one after the other runs the service, where only the first did |
| 518 | path-changed-attributes | `start-on-path-changed` fires for a `chmod` alone, of a file and of an entry of a watched directory (4.23.0); reading them fires nothing |
| 517 | mount-activation-skipped | a `start-on-mount` service whose `condition-path-exists` skipped the first start has it checked again at the next mount, and runs (4.23.0) |
| 519 | name-lookup-no-answer | a user that a start has to look up (`run-as`, `condition-user`) and a user database that does not answer, a FIFO (4.23.0): the service is STARTING, another one starts meanwhile, and a stop ends the wait |
| 520 | socket-listen-name | a host name in `socket-listen` whose DNS server does not answer (4.23.0): the service is STARTING, another one starts meanwhile, and a stop ends the look-up |
| 521 | exec-condition-off-lock | the `exec-condition` of a scripted and of a bgprocess service while its command runs (4.23.0): another service starts, `slinitctl` is answered, and a stop ends the command |
| 532 | groups-no-answer | `supplementary-groups` and a group database that does not answer, a FIFO (4.23.0): the start waits, another service starts meanwhile, a stop ends the wait, and with the database back the process has its groups |
| 533 | recovery-run-as | smooth recovery after a reload to a `run-as` that does not resolve launches no process (4.23.0); a start with a user that resolves runs as it |
| 534 | userns-map-credentials | `namespace-user` with a map that leaves root out (4.23.0): the service is the map's user on the host, may not read root's file, has its own credential, and works with `run-as` and `protect-system`; a map with no user for it fails the start. A service with a mount namespace sees its own directory in `/run/credentials` and no other service's, one without sees all, as does one that binds another's directory through `/var/run`; nothing is left there after the stops |
| 539 | slinit-mount-nested | one `slinit-mount` mount point below another, its unit file read first (4.23.0): both answer, also after a reload that replaces the outer one, and all of them close without an error at the stop (skips without autofs) |
| 540 | path-no-answer | conditions, `required-files`, `working-dir` and `env-file` on a FUSE mount nobody serves (4.23.0): each service is STARTING, another one starts and `slinitctl` answers meanwhile, a stop ends the wait; `assert-path-is-mount-point` of the mount itself holds at once (skips without FUSE) |
| 544 | soft-reboot-held-output | a soft reboot (4.23.0) with a process that holds PID 1's stdout, which is ended and not waited for, and a stopped one, which acts on its SIGTERM |
| 545 | action-process-group | an `extra-command` runs in a process group of its own (4.23.0): one that signals its group goes on and no shutdown begins |
| 546 | suspend-during-shutdown | a suspend asked for while a shutdown stops the services is refused (4.23.0) |
| 547 | service-asks-for-soft-reboot | a scripted service that runs `slinit-soft-reboot` does not hold up the soft reboot (4.23.0), and a shutdown scheduled meanwhile is refused, leaving no `/run/nologin` |
| 549 | user-environment-d | `environment.d` of a user instance (4.23.0): a service of `user-manager@65534` has the variables of `/etc/environment.d` and `/usr/lib/environment.d`, the file in `/etc` hiding the one of its name, a value referring to one set before it, a link to `/dev/null` taking a file away; the system instance has none of them (fails on 4.22: no variable set) |
| 550 | journald-start-loses-nothing | an event logged while slinit-journald starts is in its journal, once |
| 551 | journal-long-escaped-line | a long line full of characters that JSON writes as six reaches the journal of a running slinit-journald (until 4.23.0 its datagram did not fit the socket) |
| 552 | user-instance-no-kmsg | root's user instance does not read the kernel's messages (until 4.23.1 it did, and sent them to the system journal again at each start) |
| 553 | restart-max-consecutive | `restart-max-consecutive` and `stability-sec`, from a slinit description and from a `.service` unit (systemd `RestartMaxConsecutive=` and `StabilitySec=`) |
| 563 | network-interfaces | `restrict-network-interfaces` and `bind-network-interface` (systemd `RestrictNetworkInterfaces=`/`BindNetworkInterface=`, 4.24.0): a connection over the loopback goes through with `lo` listed, not with `~lo` nor with only a missing interface listed; a service bound to another interface does not reach 127.0.0.1, one bound to `lo` does, and one bound to an interface that is not there does not start; reload- and stop-commands run with the interfaces the service was started with, after one was removed or renamed (fails on 4.23: unknown settings) |
| 573 | restart-keeps-output | a service that writes 60000 bytes and exits, restarted at once each time, has all of its output in its logfile, one run after the other (up to 4.23.1 the next start closed the pipe of the run before with what the log reader had not taken yet still in it) |
| 578 | private-net-ipc-apifs | what `namespace-net` and `namespace-ipc` (`PrivateNetwork=`, `PrivateIPC=`) show in `/sys` and `/dev/mqueue` (4.24.0): the service finds its own `lo`, keeps every mount below `/sys`, does not see the host's message queue, and what it mounts stays off the host; with a sandbox and a read-only `/sys` too; `namespace-mount = no` shows the host's, as before 4.24.0 |
| 579 | journal-user-unit | a service of root's user instance is told from the system's of the same name in the system journal: it has `_SLINIT_USER_UNIT`, which `--user-unit` and a match pick; `-u` shows both (4.24.0) |
| 580 | namespace-ipc-alone | `namespace-ipc` alone goes through `slinit-runner` for its `/dev/mqueue` (4.24.0), and nothing else about the service changes: `SIGPIPE` is not ignored, a missing command fails the start, and a user namespace whose map has no ID 0 still starts, without the runner |
| 583 | seccomp-foreign-call-name | `system-call-filter` may name a system call that only another architecture has (`riscv_hwprobe`): the service starts and the rest of the list holds; a name no architecture has is still refused |
| 588 | pins-on-mounted-var | the pins of `--persist-intent` are found where the boot itself brings their directory, as with a `/var` that is a file system of its own |
| 589 | oom-policy | a child of the service is killed by the kernel in a 24 MB cgroup: `oom-policy = continue` leaves the service as it is, `stop` stops it with SIGTERM, `kill` ends all of its cgroup with the result `oom-kill`; a cgroup without the memory controller is warned about once (4.24.0) |
| 591 | interface-leaving | what the kernel lets a service with `bind-network-interface` or `restrict-network-interfaces` do (4.24.0), as `slinit-service(5)` tells it: which interface IPv4, IPv6, raw and packet sockets send over, with a VRF and with `namespace-net` too; a failure after a new kernel means that the man page is to change |
| 595 | dependency-dies-in-start | a `depends-ms` dependency dies for good while a process, a scripted service and a bgprocess that need it are starting: each is STOPPING until what it launched has ended, the stop-command runs, and a soft reboot waits for all three (4.24.0). Before that, a restart whose `run-as` user is at the limit of processes is tried until there is room |
| 598 | journald-full-disk | `slinit-journald` on a tmpfs that fills up (4.24.0): an old journal file that `--vacuum-keep-free` covers is removed when a write finds no room, and recording goes on; with nothing to remove the daemon says so on stderr, and the journal tells how many events are missing once there is room |
| 603 | tmpfiles-deep-tree | `Z` on a tree of 2560 levels (4.24.0) fails and says why, and does what is beside it and above the limit; an `x` glob keeps what it names from `--clean`, and only that |
| 604 | sysusers-member | an `m` line for a user who is in the group already runs no `gpasswd` (4.24.0) |
| 605 | cgroup-values-told | every cgroup value a start could not set is in the log, an invalid cpuset partition too (4.24.0); `set-property CPUWeight=50` ends `cpu.idle`, and an empty value resets the weight |
| 606 | sandbox-table | a table of the confinement settings, each a service that runs `test-sandbox`: what it must be refused, by other system calls and the 32-bit ABI too, and what must still work; the reload- and stop-command with and without `+` |
| 607 | analyze-restart-delays | `slinitctl analyze restart-delays` (4.24.0) shows the wait before each restart and the limit that ends them, and the service does the same |
| 608 | socket-modes | each listener has its own mode, owner and directory mode (4.24.0): two systemd socket units of one service, one with `SocketMode=0600`, `SocketGroup=` and `DirectoryMode=0700` beside one with the defaults; the native `socket-permissions +=`; a reload leaves an open socket's mode, the next start has the new one; a wrong number of modes is refused |
| 609 | sysctl-save-verify | `slinit-sysctl --save` (4.24.0) keeps settings for later runs, `--revert` takes them away, `--verify` fails for a value that reads back as another and puts the old one back |
| 610 | journalctl-identifier-glob | `slinit-journalctl -t 'zz610*'` and `-T` take shell patterns (4.24.0), a `/` in the identifier included |
| 612 | resource-table | a table of the scheduling, NUMA, limit and cgroup settings, each a service that runs `test-sandbox` and reads back what the kernel has for its main process, a child, the run after a restart and the reload-command; settings taken out of the file, `set-property`, and the same from systemd units. Boots linux-lts with two NUMA nodes |
| 613 | journal-systemd-sockets | `slinit-journald --native-socket --stdout-socket` serves systemd-journald's client sockets (4.24.0): an entry in a datagram and one in a memfd are found by their fields, a stream's lines are entries with its identifier and priority, the sender is the kernel's word, a second daemon leaves both sockets alone, and they go with the daemon |
| 614 | socket-unit-commands | the `ExecStartPre=-`, `ExecStartPost=` and `ExecStopPost=` of a socket unit (4.24.0) run as root around its socket, without the service's user and environment and not at a restart; a failing `socket-pre-start-command` fails the start, and a stop ends a `socket-post-start-command` that hangs |
| 616 | bus-name-wait | `bus-name` on a real system bus: a service waits for a bus that comes later and is STARTED when its name appears, not before; its dependent waits as long; a name that never appears fails the start at `start-timeout` (4.24.0). Needs the bus image |
| 617 | chained-restart-held | a service whose end both stops (`propagates-stop-to`) and starts (`chain-to`, `always-chain`) another one restarts it, also where a hard dependent or a `waits-for` holds that one (4.25.0) |
| 618 | pinned-job-timeout | `job-timeout-sec` fails a start made with `start --pin`, and the pin goes with it (4.25.0) |
| 627 | remain-after-exit | `remain-after-exit` from converted units with `RemainAfterExit=yes`, one `Type=simple` and one like `rc-local.service`: started without a main process, the process left in the cgroup alive until the stop, which ends it and runs `ExecStop=`/`ExecStopPost=`; a failing command is not kept (4.25.0) |
| 628 | sandbox-hooks | `sandbox-hooks` from a converted unit: `ExecStartPre=`, `ExecStartPost=` and `ExecStopPost=` have the read-only `/etc`, the bounding set, no-new-privs and the system call filter of `ExecStart=`; a `+` line has none of them (4.25.0) |
| 634 | journal-kmsg-writers | what a process writes to `/dev/kmsg` is logged under the name and pid it gives, with the kernel's `\xNN` for a backslash and a non-ASCII letter undone |
| 635 | journalctl-follow-verify | an ended `-f --cursor-file` stores its cursor and the next one goes on after it; `--verify` does not pass for a journal it was not told of; a device node matches what the kernel logged for the devices it is on |
| 644 | links-and-numeric-user | with `fs.protected_hardlinks` off, a file with a second name is left alone by `slinit-tmpfiles` and as a pidfile, while a plain one, one just made and one of `/proc` are written (4.25.0); `slinit-supervise-daemon --user UID` gives the daemon that user's group |
| 645 | log-file-links | the same for a service's `logfile` and `lock-file` in a directory others can write (4.25.0): one with a second name fails the start and is left as it is; one made by the start works, and 20 restarts while it is being written to |
| 652 | path-unit-glob | A `.path` unit's `PathExistsGlob=/run/test-652/*.{req,job}` (4.25.0): names that do not match start nothing, each file that does starts the service once with `TRIGGER_PATH` naming it, and `list-paths` shows the pattern |
| 653 | slice-unit-limits | the limits of `.slice` units (4.25.0): `MemoryMax=`, a drop-in's `TasksMax=` and a nested slice's `MemoryHigh=` are in the slices' cgroups once a service of theirs runs, and a value written there by hand stays when another service of the slice starts; a `MemoryMax=` taken out of the slice unit is lifted by the next start |
| 654 | socket-unit-bind | `FreeBind=` and `BindToDevice=` of a socket unit (4.25.0): a listener on an address the machine does not have opens with `FreeBind=yes` and fails without; `BindToDevice=lo` starts, an interface that does not exist fails the start and leaves the port closed |
| 655 | mount-swap-units | `.mount` and `.swap` units (4.25.0): a tmpfs is mounted with its `Options=` on start, remounted on reload and unmounted on stop; a service with `RequiresMountsFor=` brings it up, and when that stops it stays mounted, one mounted by hand before too; a packaged mount unit is not started for a path, but comes before a service on it when something else starts it; a unit whose name is not its `Where=` is refused; a loop image is mounted and a swap file on it used and given back (that part needs `loop.ko` and `msdos.ko`) |
| 656 | automount-unit | a `.automount` unit (4.25.0): nothing is mounted until the first access, which mounts what the `.mount` unit says; an idle one is unmounted after `TimeoutIdleSec=` and mounted again; nothing is left after the stop; skips without `autofs4.ko` |
| 659 | system-credentials | SMBIOS OEM strings and `systemd.set_credential=` on the kernel command line reach services through `load-credential = NAME`, `import-credential` and `condition-credential` (4.25.0); a `set-credential` is the default; `/run/credentials/@system` is root's alone and read-only |
| 660 | first-boot | `condition-first-boot` keeps the answer the boot began with although a service writes `/etc/machine-id` in the middle of it; after the boot the file counts (4.25.0) |
| 671 | service-names-mount | mount units in a `.service`'s `Requires=` and `After=` (4.25.0): one of `/etc` is mounted before the service runs and stays when it stops; a package's is not mounted for the service, which comes after it when something else starts it; names no unit loads for, and `-.mount`, are left out |
| 672 | enable-also | `slinitctl enable` of a systemd unit enables and starts what its `Also=` names, and what that names in turn (4.25.0); a unit wanted by `network-online.target` alone and a missing one are warnings; `disable` takes them back |
| 696 | protect-clock-devices | a systemd unit with `ProtectClock=yes` and `DevicePolicy=closed` (4.25.0): the RTC opens for reading, not for writing, and `/dev/kmsg` does not open; with `ProtectClock=no` the RTC does not open either; skips without an RTC |
| 697 | list-sorted-tree | `slinitctl list` prints the services by name, the same twice; `list --tree` draws what a service depends on below it, by name, without an `after:` edge, starting at the services nothing depends on; `--tree --failed` is a usage error |
| 698 | user-reboot-logind | `reboot`, `poweroff` and `shutdown` from a user who is not root ask the login manager: one without a session is refused in its words, not on the socket; one a polkit rule allows schedules a reboot and cancels it; root schedules with slinit as before; `slinitctl reboot` from a user goes the same way, and with `--user` it is still the user's own slinit; `slinitctl shutdown -c` cancels what the login manager scheduled, and `--status` shows it |

## How It Works

1. **Build phase**: `build-vm.sh` downloads Alpine Linux minirootfs, cross-compiles
   the slinit binaries (daemon, `slinitctl`, `slinit-check`, `slinit-monitor`,
   `slinit-shutdown`, `slinit-init-maker`, `slinit-nuke`, `rc-service`, `rc-update`,
   `rc-status`) and creates an initramfs with demo services
2. **Per-test boot**: Each test gets its own QEMU VM boot. The test script is
   injected into the initramfs as a service
3. **Guest runner**: `lib/guest-runner.sh` runs inside the VM, waits for slinit
   to be ready, executes the test script, and writes results to a virtio-serial port
   (a second UART on a kernel without virtio built in — see `kernel` below)
4. **Host reader**: `run-tests.sh` reads results from the result channel's Unix socket
   and reports PASS/FAIL

## Adding Tests

1. Create `tests/functional/cases/NN-name.sh`
2. If the test needs custom services, create a `.d/` directory with the same
   base name (e.g., `51-clock-guard.d/`) containing service files (`boot` + others)
3. Use assertion helpers from `lib/assert.sh`:
   - `assert_eq "$val" "expected" "description"` — exact string match
   - `assert_contains "$output" "needle" "description"` — substring match
   - `assert_not_contains "$output" "needle" "description"` — absence check
   - `assert_exit_code "command" 0 "description"` — run command and check exit code
   - `assert_service_state "name" "STATE" "description"` — check via slinitctl
   - `wait_for_service "name" "STATE" timeout_secs` — poll until state reached
   - `test_summary` (must call at end of every test)
   - `skip_case "reason"` — ends the case as SKIPPED when the VM cannot
     provide what it needs (no cgroup v2, no `chrt`, no TPM). Use this
     rather than printing a message and returning 0, which reports PASS.
4. Manual assertions: increment `_TESTS_RUN` and `_TESTS_FAILED` directly for
   custom checks (see existing tests for examples)
5. Exit 0 = pass, 77 = skip (what `skip_case` exits with), anything else =
   fail. A case that bails out early on a real failure must return
   non-zero: `test_summary` already returns 1 when something failed, so
   follow it with `return 1`, never `return 0`.

Example:

```bash
#!/bin/sh
# Test: my new feature

wait_for_service "boot" "STARTED" 10
output=$(slinitctl --system status myservice 2>&1)
assert_contains "$output" "STARTED" "myservice is started"
test_summary
```

### Making sure a new case can fail

A case for a fix proves something only if it fails without the fix.
For each new case, run it against the release before the fix, with the
case copied in, and see it fail on the assertion that targets the fix:

```bash
git worktree add --detach ../base v4.0.3
cp tests/functional/cases/NN-name.sh ../base/tests/functional/cases/
(cd ../base/tests/functional && ./run-tests.sh cases/NN-name.sh)   # must FAIL
./tests/functional/run-tests.sh tests/functional/cases/NN-name.sh  # must PASS
```

When the bug existed only between releases, revert the fix's code (not
its tests) in a throwaway worktree instead, and when a case passes
everywhere, drop it (a GOGC=off case for the pidfds PID 1's reaper used
to leak was dropped that way: it passed with the fixes neutered,
because in the VM the reaper never wins the race). Run new cases under `SLINIT_NO_KVM=1` too, as CI does: a
state read once right after STARTED can see slinit-runner still
setting up the process there (281, 114); poll instead.

### Shutdown, crash and PID-1-killing cases

A case cannot watch the VM's own shutdown (the runner is gone), and a
case that crashes or shuts down PID 1 ends the run. Start a nested
instance instead and act on it; its shutdown can be timed and its death
observed:

```bash
R=/tmp/NN; mkdir -p "$R/svcs"; printf '%s\n' 'type = internal' > "$R/svcs/boot"
setsid /sbin/slinit --user --socket-path "$R/sock" --services-dir "$R/svcs" \
    --log-file "$R/log" </dev/null >/dev/null 2>"$R/stderr" &
NEST=$!
sl() { timeout 10 slinitctl --socket-path "$R/sock" "$@"; }
# ... sl poweroff; then poll `kill -0 $NEST` for a bounded time
```

304, 313, 316, 317, 319 and 320 time a nested poweroff; 308 and 323
check the nested instance survives; 318 and 322 read its threads.
Global slinitctl flags (`--no-wait`, `--pin`, `--force`) go before the
verb: after it they are silently ignored.

## Service Files for Tests

Tests that need custom services can include a `.d/` directory alongside the
`.sh` file (e.g., `05-dependencies.d/` contains service files loaded into
`/etc/slinit.d/` for that test).

A few names inside the `.d/` directory are not services:

- `initd/` goes to `/etc/init.d/`, `systemd/` to `/etc/systemd/system/`.
- `rootfs/` is laid over the guest root as-is, for files a case needs
  outside `/etc` (51 seeds `/var/lib/slinit/clock`).
- `qemu-args` holds extra QEMU options, whitespace-separated, `#` lines
  ignored. 25 asks for `-smp 2` so an affinity mask can be wrong; 51 for
  `-rtc base=2010-01-01T00:00:00` so the clock guard has something to fix.
- `kernel-args` holds extra kernel command-line words, appended to the
  default line, `#` lines ignored. 141 and 180 ask for `psi=1`: the VM
  kernel builds PSI but leaves it off.
- `kernel` names a kernel flavour other than `virt`; only `lts` is built
  (126, for `CONFIG_NUMA`). lts has virtio as modules, so a case on it
  reports over a second UART (`ttyS1`, named on the kernel command line
  as `slinit_test.result=`) instead of virtio-serial. A flavour that was
  not built is reported SKIP with the reason.
- `image` names a second image to unpack over the base one; only `bus` is
  built (478, 479, 616): dbus-daemon, polkitd, slinit-logind, slinit-hostnamed,
  slinit-timedated, slinit-localed and `probes/login-bus`. `lib/bus.sh`
  (`/test/bus.sh` in the guest) starts them and runs the probe's scenarios.
- `firmware` is `bios` (the default, SeaBIOS) or `efi` (OVMF; 222).
  Not the default for everything: per case it was 2.4 s faster under
  KVM but 1.7 s slower under TCG, which CI runs.
- `rootfs/sbin/init` replaces the `/sbin/init -> slinit` link with a
  shell script that ends in `exec /sbin/slinit "$@"`. It can break the
  system before slinit sees it (remove or rewrite `/etc/slinit.d`,
  remount `/` read-only, plant a FIFO), and it can start the test runner
  itself, in the background, for a case where nothing in the service
  graph will run: a boot that cannot load, rescue/emergency mode, or a
  shutdown that would stop the test-runner service. 290 and 295 only
  break things; 285-289, 291, 293 and 294 also start the runner.
  Such a runner must `mknod /dev/null` first (a background job's stdin
  is /dev/null and /dev is not mounted yet), redirect inside the
  subshell, and remove `/etc/slinit.d/test-runner` so it does not run
  twice. PID 1's `comm` is then `slinit`, not `init`.
- `system-init` replaces the base one. The cgroup cases (135, 141, 160,
  164, 180, 184, 199, 221) use it to mount cgroup2 and delegate
  controllers at the root, which the base VM does not do.

## Debugging

```bash
# Run with verbose output to see VM console log
VERBOSE=1 ./tests/functional/run-tests.sh tests/functional/cases/05-dependencies.sh

# Check test output files
cat tests/functional/_output/05-dependencies/result.txt
cat tests/functional/_output/05-dependencies/console.log
```
