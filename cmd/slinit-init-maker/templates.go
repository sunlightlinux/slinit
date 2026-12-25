package main

// Service description templates used by slinit-init-maker. These are
// kept as plain strings (rather than //go:embed files) so the generator
// ships as a single-file binary without any asset layout on disk.
//
// Each template receives either the full Config struct or a small
// per-service wrapper. See Plan() for the binding details.

const tmplSystemInit = `# system-init: synchronisation marker for early boot.
#
# Every other service should "depends-on: system-init" so that slinit
# has a single well-defined point at which the system is "up enough"
# to start user-visible services. This service does nothing itself.
type = internal
`

const tmplFsckRoot = `# fsck-root: checks the root filesystem while it is still read-only, as the
# kernel mounts it, if /etc/fstab gives it a pass number. It has no time
# limit. What fsck says goes to the console and to the journal, for a getty
# may clear the console: "slinitctl status fsck-root" shows it.
#
# It fails when errors are left, or when the repair needs a reboot (status 2
# and 3). The root then stays read-only and nothing else is checked or
# mounted, but the gettys start, for you to log in and see to it.
type = scripted
command = /bin/sh -c "command -v fsck >/dev/null && [ -e /etc/fstab ] || exit 0; set -f; p() { echo $$*; { echo $$* >>/dev/console; } 2>/dev/null; }; r() { s=$$({ { fsck $$* 2>&1; echo $$? >&3; } | while read -r l || [ $${l:+x} ]; do p $$l; done >&4; } 3>&1); } 4>&1; o=; f=; p=0; while read -r d m t x r; do case $$m in /) o=,$$x, f=$$t;; esac; done </proc/mounts; case $$o in *,ro,*) ;; *) exit 0;; esac; while read -r d m t x u n r || [ $$d ]; do case $$d in [#]*) continue;; esac; case $$m in /) p=$${n:-0};; esac; done </etc/fstab; [ $$p = 0 ] && exit 0; command -v fsck.$$f >/dev/null || { p fsck-root: no fsck.$$f, the root filesystem is not checked; exit 0; }; r -T -a /; [ $$s -le 1 ] && exit 0; p fsck-root: status $$s: the root filesystem stays read-only. Check it by hand, then reboot.; exit $$s"
start-timeout = 0
log-type = journal
restart = false
depends-on: system-init
`

const tmplRootRW = `# root-rw: makes the root filesystem writable. The kernel mounts it
# read-only unless its command line has "rw". To keep it read-only,
# replace the command with /bin/true. One that cannot be written to (a
# squashfs, a container's) lets this service fail, and nothing else.
type = scripted
command = /bin/mount -o remount,rw /
log-type = journal
restart = false
depends-on: fsck-root
`

const tmplFsck = `# fsck: checks the other filesystems /etc/fstab gives a pass number, but no
# mounted one, no network one and no "noauto" one. It has no time limit.
#
# When errors are left it fails, and system-mounts does not start: mount them
# by hand, or repair them and run "slinitctl start system-mounts".
#
# busybox fsck cannot skip what is mounted, nor a "nofail" device that is not
# there: the first is looked up here, and the second no failure. /etc/fstab
# may say /boot/, and either file \040 for a space.
type = scripted
command = /bin/sh -c "command -v fsck >/dev/null && [ -e /etc/fstab ] || exit 0; set -f; p() { echo $$*; { echo $$* >>/dev/console; } 2>/dev/null; }; r() { s=$$({ { fsck $$* 2>&1; echo $$? >&3; } | while read -r l || [ $${l:+x} ]; do p $$l; done >&4; } 3>&1); } 4>&1; T=noopts=_netdev,noopts=noauto; case $$(fsck --version 2>&1) in *util-linux*) r -A -R -M -T -a -t $$T;; *) while read -r d m t x u n r || [ $$d ]; do case $$d in [#]*) continue;; esac; case $${n:-0}$$m in 0*|?/) continue;; esac; while read -r a b c; do [ $$b = $${m%/} ] && exit 0; done </proc/mounts; done </etc/fstab; r -A -R -T -a -t $$T,noopts=nofail; a=$$s; r -A -R -T -a -t $$T,opts=nofail; s=$$((a | s & 23));; esac; [ $$s -le 1 ] && exit 0; p fsck: status $$s: no more filesystems are mounted. Repair the one named above, then: slinitctl start system-mounts; exit $$s"
start-timeout = 0
log-type = journal
restart = false
depends-on: fsck-root
`

const tmplSystemMounts = `# system-mounts: brings up every filesystem in /etc/fstab that was not
# mounted by the initramfs. Uses the classic util-linux 'mount -a'.
# Feel free to replace this with explicit mount units if you prefer.
type = scripted
command = /bin/mount -a
log-type = journal
restart = false
depends-on: fsck
waits-for: root-rw
`

const tmplSwap = `# swap: turns on the swap of /etc/fstab. After the mounts, since a swap
# file may be on one of them.
type = scripted
command = /sbin/swapon -a
log-type = journal
restart = false
depends-on: fsck-root
waits-for: root-rw
waits-for: system-mounts
`

const tmplNetwork = `# network: stub service. Replace with your own networking bring-up
# (dhcpcd, iwd, systemd-networkd-alternatives, etc.).
#
# This stub is safe: it exits 0 immediately, so 'boot' will proceed.
type = scripted
command = /bin/true
restart = false
depends-on: system-init
`

const tmplGetty = `# getty on {{.TTY}}: launches a login prompt on /dev/{{.TTY}}.
# Restarts automatically if the user logs out. Disable by deleting
# this file and the corresponding "waits-for:" line in {{.BootServiceName}}.
type = process
command = {{.GettyCmd}} --keep-baud {{.GettyBaud}} {{.TTY}} linux
restart = true
restart-delay = 1
depends-on: system-init
{{if .WithMounts}}waits-for: system-mounts
{{end}}inittab-id = t{{.Index}}
inittab-line = {{.TTY}}
`

const tmplBoot = `# {{.BootServiceName}}: top-level boot target.
#
# This is an internal (non-executing) service whose only job is to
# express "everything that should start at boot". It uses waits-for
# rather than depends-on so that a single failing target (for example,
# a getty on a missing TTY) does not tear the entire boot down.
#
# Start slinit with:
#   slinit --services-dir {{.OutputDir}} --service {{.BootServiceName}}
# or see README.md for the kernel command line.
type = internal
{{range .Waits}}waits-for: {{.}}
{{end}}`

const tmplEnvFile = `# env: environment variables exported to every service launched by
# slinit. Load with:   slinit --env-file {{.OutputDir}}/env
{{if .Hostname}}HOSTNAME={{.Hostname}}
{{end}}{{if .Timezone}}TZ={{.Timezone}}
{{end}}PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
`

const tmplShutdownHook = `#!/bin/sh
# shutdown-hook.sample — template for /etc/slinit/shutdown-hook.
#
# slinit invokes the shutdown hook (if it exists and is executable)
# after services have stopped but before swapoff/umount/remount-ro.
# The first argument is the shutdown type: reboot, halt, poweroff,
# soft, or kexec.
#
# If the hook exits 0, slinit trusts it to have handled umount and
# swapoff on its own. If the hook exits non-zero (or is missing),
# slinit performs the default cleanup.
#
# To activate this sample:
#   cp shutdown-hook.sample /etc/slinit/shutdown-hook
#   chmod +x /etc/slinit/shutdown-hook
#
# The sample is intentionally not executable by default.

set -eu
shutdown_type="${1:-halt}"

case "$shutdown_type" in
	reboot|halt|poweroff|soft|kexec)
		printf 'shutdown-hook: handling %s\n' "$shutdown_type"
		;;
	*)
		printf 'shutdown-hook: unknown type %s\n' "$shutdown_type" >&2
		exit 1
		;;
esac

# Put your cleanup commands below (sync buffers, flush application
# state, notify remote monitoring, etc.) and remove the "exit 1" line
# once you are ready to own the umount/swapoff sequence.
exit 1
`

const tmplReadme = `# slinit boot directory

This directory was generated by slinit-init-maker. It contains a
minimal but bootable slinit service layout:

- {{.BootServiceName}} — top-level internal service.
- system-init — synchronisation marker every other service depends on.
{{if .WithMounts}}- fsck-root — checks the root filesystem while it is read-only.
- root-rw — remounts the root filesystem read-write.
- fsck — checks the other filesystems of /etc/fstab.
- system-mounts — runs ` + "`" + `mount -a` + "`" + ` to bring up /etc/fstab.
- swap — runs ` + "`" + `swapon -a` + "`" + `.
{{end}}{{if .WithNetwork}}- network — stub network-bring-up (replace me).
{{end}}{{if gt .GettyCount 0}}- getty-tty1..{{.GettyCount}} — interactive login prompts on
  /dev/tty1..{{.GettyCount}}, launched via ` + "`" + `{{.GettyCmd}}` + "`" + `.
{{end}}- env — KEY=VALUE file with PATH/HOSTNAME/TZ; load via
  ` + "`" + `--env-file` + "`" + `.
{{if .WithShutdownHook}}- shutdown-hook.sample — template hook to run during shutdown.
{{end}}

## Wiring into the kernel command line

    init={{.SlinitBin}} -- --services-dir {{.OutputDir}} --service {{.BootServiceName}} --env-file {{.OutputDir}}/env

slinit looks in /etc/slinit.d by itself, not here, so the directory has
to be named. What follows ` + "`" + `--` + "`" + ` must come last on the command line. Check
the layout before the first boot, and after every change, with

    slinit-check -d {{.OutputDir}} -e {{.OutputDir}}/env {{.BootServiceName}}

Both name the directory as slinit-init-maker was given it. If that was
below the mount point of a system being installed, as in /mnt/etc/slinit,
leave the mount point out on the kernel command line.

## Before the first boot

- /etc/fstab: the root filesystem with pass number 1, the other local ones
  with 2 (0 for no check), and the swap.
- /etc/machine-id: without it every boot gets another machine ID, and the
  journal of one boot is not that of the same machine as the next. To make
  one:

      tr -d - < /proc/sys/kernel/random/uuid > /etc/machine-id
{{if .WithMounts}}- Nothing here mounts /dev/pts, which a login over the network or a terminal
  emulator needs, or /dev/shm. In /etc/fstab, for the mount of util-linux:

      devpts /dev/pts devpts nosuid,noexec,gid=5,mode=620,x-mount.mkdir 0 0
      tmpfs  /dev/shm tmpfs  nosuid,nodev,x-mount.mkdir 0 0
{{end}}{{if gt .GettyCount 0}}- The gettys are on the virtual terminals only. For one on a serial line, as
  a server or a virtual machine needs it:

      cd {{.OutputDir}}
      sed 's/tty1/ttyS0/g; s/ linux$/ vt100/; s/^inittab-id.*/inittab-id = S0/' getty-tty1 > getty-ttyS0
      echo 'waits-for: getty-ttyS0' >> {{.BootServiceName}}
{{end}}
{{if .WithMounts}}## When a check fails

A check repairs what it can without asking. When it cannot, the boot stops
short but the gettys start, so log in as root.

What the check said is in ` + "`" + `slinitctl status fsck-root` + "`" + ` or ` + "`" + `slinitctl status
fsck` + "`" + `.

- fsck-root failed: the root filesystem stays read-only and nothing else is
  mounted. Status 2 or 3 means it was repaired and the machine has to be
  rebooted, which slinit leaves to you; from 4 on, run ` + "`" + `fsck /` + "`" + ` by hand
  first. ` + "`" + `reboot` + "`" + ` works from there.
- fsck failed: the root filesystem is writable, but nothing else is mounted.
  Repair the filesystem it named, or put "nofail" on a device that may be
  missing, then ` + "`" + `slinitctl start system-mounts` + "`" + `.

{{end}}## Regenerating

Re-run slinit-init-maker with ` + "`" + `--force` + "`" + ` to overwrite this directory,
or point ` + "`" + `--output` + "`" + ` at a fresh path for a side-by-side comparison.
`
