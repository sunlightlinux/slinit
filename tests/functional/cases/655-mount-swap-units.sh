#!/bin/sh
# Test: .mount and .swap units (4.25.0).
#
# Neither was read: a service with RequiresMountsFor= started without the
# mount, and starting the unit by name found no such service. Each is a
# service now, under the unit's whole name.

T='srv-t655\x2dtmp.mount' # /srv/t655-tmp
mnt() { awk -v t="$1" '$2 == t' /proc/mounts; }

assert_eq "$(mnt /srv/t655-tmp)" "" "nothing mounts it before the start"

# The service's RequiresMountsFor= brings the mount up first.
timeout 20 slinitctl --system start test-655 2>&1
assert_service_state test-655 STARTED "the service on the mount started"
assert_service_state "$T" STARTED "its mount unit was started for it"
_m=$(mnt /srv/t655-tmp)
assert_contains "$_m" "tmpfs /srv/t655-tmp tmpfs" "a tmpfs is mounted there"
assert_contains "$_m" "size=1024k" "with its Options="
assert_exit_code "test -d /srv/t655-tmp/data" 0 "the service's directory is on it"

# The reload remounts with the unit's options.
mount -o remount,size=3m /srv/t655-tmp
timeout 20 slinitctl --system reload-signal "$T" 2>&1
assert_contains "$(mnt /srv/t655-tmp)" "size=1024k" "a reload remounts with the unit's Options="

# The service that needed it stops: the mount and its files stay.
timeout 20 slinitctl --system stop test-655 2>&1
wait_for_service test-655 STOPPED 10
assert_service_state "$T" STARTED "the mount unit stays up when its dependent stops"
assert_exit_code "test -d /srv/t655-tmp/data" 0 "and the files on it are there"
timeout 20 slinitctl --system stop "$T" 2>&1
wait_for_service "$T" STOPPED 10
assert_eq "$(mnt /srv/t655-tmp)" "" "the stop of the unit itself unmounted it"

# Mounted by hand before the service starts: neither its start nor its
# stop touches that.
mount -t tmpfs mine /srv/t655-tmp
echo precious > /srv/t655-tmp/file
timeout 20 slinitctl --system start test-655 2>&1
assert_service_state "$T" STARTED "the unit takes what is mounted already"
timeout 20 slinitctl --system stop test-655 2>&1
wait_for_service test-655 STOPPED 10
assert_contains "$(mnt /srv/t655-tmp)" "mine /srv/t655-tmp" "a mount made by hand stays when the dependent stops"
assert_eq "$(mnt /srv/t655-tmp | wc -l)" "1" "with nothing mounted over it"
assert_eq "$(cat /srv/t655-tmp/file)" "precious" "and its file is there"
timeout 20 slinitctl --system stop "$T" 2>&1
wait_for_service "$T" STOPPED 10
assert_eq "$(mnt /srv/t655-tmp)" "" "a stop of the unit unmounts it"
sed -i 's/size=1m/size=2m/' "/etc/systemd/system/$T"
timeout 20 slinitctl --system reload "$T" 2>&1
timeout 20 slinitctl --system start "$T" 2>&1
assert_contains "$(mnt /srv/t655-tmp)" "size=2048k" "the changed unit mounts with the new Options="
timeout 20 slinitctl --system stop "$T" 2>&1

# A package's mount unit is not started for a path on it.
mkdir -p /usr/lib/systemd/system /srv/t655pkg
printf '[Mount]\nWhat=tmpfs\nType=tmpfs\n' > /usr/lib/systemd/system/srv-t655pkg.mount
printf '[Unit]\nRequiresMountsFor=/srv/t655pkg\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n' \
    > /etc/systemd/system/test-655pkg.service
timeout 20 slinitctl --system start test-655pkg 2>&1
assert_service_state test-655pkg STARTED "a service on a packaged mount unit's path starts"
assert_eq "$(mnt /srv/t655pkg)" "" "and nothing is mounted over the directory"
timeout 20 slinitctl --system start srv-t655pkg.mount 2>&1
assert_contains "$(mnt /srv/t655pkg)" "tmpfs" "started by name, it is mounted"
timeout 20 slinitctl --system stop srv-t655pkg.mount 2>&1
wait_for_service srv-t655pkg.mount STOPPED 10

# Started by something else, it still comes before a service on it.
printf '[Unit]\nRequiresMountsFor=/srv/t655pkg\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/touch /srv/t655pkg/f\n' \
    > /etc/systemd/system/test-655wr.service
printf 'type = internal\nwaits-for: test-655wr\nwaits-for: srv-t655pkg.mount\n' > /etc/slinit.d/test-655both
timeout 20 slinitctl --system start test-655both 2>&1
assert_service_state test-655both STARTED "both are started by one service"
assert_contains "$(mnt /srv/t655pkg)" "tmpfs" "the packaged mount is there"
assert_exit_code "test -e /srv/t655pkg/f" 0 "and the service wrote on it, not under it"
timeout 20 slinitctl --system stop test-655both 2>&1
timeout 20 slinitctl --system stop srv-t655pkg.mount 2>&1
wait_for_service srv-t655pkg.mount STOPPED 10
assert_eq "$(mnt /srv/t655pkg)" "" "it is unmounted again"
assert_exit_code "test -e /srv/t655pkg/f" 1 "with nothing left under it"
rm -f /etc/slinit.d/test-655both /etc/systemd/system/test-655wr.service
rm -f /usr/lib/systemd/system/srv-t655pkg.mount /etc/systemd/system/test-655pkg.service

out=$(timeout 20 slinitctl --system start srv-t655wrong.mount 2>&1); rc=$?
assert_eq "$([ "$rc" -ne 0 ] && echo refused)" "refused" "a unit whose name is not its Where= is refused"
echo "$out"
assert_eq "$(mnt /srv/elsewhere)$(mnt /srv/t655wrong)" "" "and nothing is mounted"

# A swap file on a loop image: the swap unit needs the mount unit. It needs
# loop.ko and FAT in the image (unsquashfs or 7z on the build host).
_have=yes
for m in loop nls_cp437 fat msdos; do
    grep -qE "^$m " /proc/modules && continue
    insmod "/lib/slinit-test-modules/$m.ko" 2>/tmp/655.insmod || _have="$m.ko: $(cat /tmp/655.insmod)"
done
if grep -qw msdos /proc/filesystems && [ -e /dev/loop-control ]; then
    dd if=/dev/zero of=/var/t655.img bs=1M count=16 2>/dev/null
    mkfs.vfat /var/t655.img >/dev/null
    timeout 20 slinitctl --system start srv-t655.mount 2>&1
    assert_contains "$(mnt /srv/t655)" "/srv/t655 msdos" "the loop image is mounted"
    dd if=/dev/zero of=/srv/t655/swapfile bs=1M count=4 2>/dev/null
    mkswap /srv/t655/swapfile >/dev/null
    chmod 600 /srv/t655/swapfile 2>/dev/null
    timeout 20 slinitctl --system stop srv-t655.mount 2>&1
    wait_for_service srv-t655.mount STOPPED 10
    assert_eq "$(mnt /srv/t655)" "" "and unmounted"

    timeout 20 slinitctl --system start srv-t655-swapfile.swap 2>&1
    assert_service_state srv-t655-swapfile.swap STARTED "the swap unit started"
    assert_service_state srv-t655.mount STARTED "with the mount its file is on"
    _s=$(grep '^/srv/t655/swapfile' /proc/swaps)
    assert_contains "$_s" "file" "the file is in use as swap"
    assert_eq "$(echo "$_s" | awk '{ print $5 }')" "7" "with its Priority="

    # Stopping the mount takes the swap down first; it is busy otherwise.
    timeout 20 slinitctl --system stop --force srv-t655.mount 2>&1
    wait_for_service srv-t655.mount STOPPED 10
    assert_eq "$(grep '^/srv/t655/swapfile' /proc/swaps)" "" "the swap was given back"
    assert_eq "$(mnt /srv/t655)" "" "and the image unmounted after it"
else
    # The case as a whole reports SKIP, so that a missing part is seen; a
    # failure above still makes it fail.
    [ "$_TESTS_FAILED" -gt 0 ] ||
        skip_case "the loop image and swap part did not run (the other checks passed): $_have"
fi

rm -f /var/t655.img
test_summary
