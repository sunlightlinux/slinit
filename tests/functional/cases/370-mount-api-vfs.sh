#!/bin/sh
# 370-mount-api-vfs: mount-api-vfs (systemd's MountAPIVFS=, since 4.10.0).
# A chrooted service with it finds /proc, /dev, /sys and a private,
# writable /run in its jail; the host sees none of those mounts. A jail
# whose /proc is a symbolic link to a host directory is refused, and
# nothing is mounted there. Without the setting the jail stays as it is.

mkjail() {
    J=$1
    mkdir -p $J/bin $J/lib $J/out
    cp /bin/busybox $J/bin/busybox
    for l in /lib/ld-musl-*.so.1; do cp "$l" $J/lib/; done
    for a in sh test touch sleep cat; do ln -sf busybox $J/bin/$a; done
}

mkjail /srv/370-on
mkjail /srv/370-link
mkjail /srv/370-off
mkjail /srv/370-rn
mkdir -p /tmp/370-target
ln -s /tmp/370-target /srv/370-link/proc

# $$ for slinit's own $VAR expansion of command.
CHECK='r=""; test -r /proc/self/status && r="$$r proc"; test -c /dev/null && r="$$r dev"; test -d /sys/kernel && r="$$r sys"; touch /run/x 2>/dev/null && r="$$r run"; echo "$$r" > /out/r; exec sleep 60'
for s in on link off rn; do
    {
        echo "type = process"
        echo "chroot = /srv/370-$s"
        [ "$s" != off ] && echo "mount-api-vfs = yes"
        # restrict-namespaces refuses unshare: the mounts come first.
        [ "$s" = rn ] && echo "restrict-namespaces = yes"
        echo "restart = false"
        echo "command = /bin/sh -c '$CHECK'"
    } > /etc/slinit.d/mav-$s
done

slinitctl --system start mav-on > /dev/null 2>&1
wait_for_service mav-on STARTED 10
n=0
while [ ! -s /srv/370-on/out/r ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /srv/370-on/out/r 2>/dev/null)" " proc dev sys run" "the jail has /proc, /dev, /sys and a writable /run"
assert_eq "$(grep -c ' /srv/370-on/' /proc/self/mountinfo)" "0" "the host sees none of the jail's mounts"
assert_eq "$(test -e /srv/370-on/run/x && echo directory || echo tmpfs)" "tmpfs" "the jail's /run is a tmpfs of its own"

slinitctl --system start mav-link > /dev/null 2>&1
sleep 1
assert_eq "$(slinitctl --system status mav-link 2>/dev/null | awk '/State:/ { print $2; exit }')" "STOPPED" "a jail whose /proc is a link is refused"
assert_eq "$(cat /srv/370-link/out/r 2>/dev/null)" "" "the service did not run"

slinitctl --system start mav-off > /dev/null 2>&1
wait_for_service mav-off STARTED 10
n=0
while [ ! -e /srv/370-off/out/r ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /srv/370-off/out/r 2>/dev/null)" "" "without mount-api-vfs the jail is left as it is"

slinitctl --system start mav-rn > /dev/null 2>&1
wait_for_service mav-rn STARTED 10
n=0
while [ ! -s /srv/370-rn/out/r ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /srv/370-rn/out/r 2>/dev/null)" " proc dev sys run" "with restrict-namespaces the jail is still set up"

for s in on link off rn; do
    slinitctl --system stop mav-$s > /dev/null 2>&1
done
test_summary
