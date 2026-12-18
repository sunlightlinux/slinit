#!/bin/sh
# 394: what is mounted below a service's runtime directory is not the
# service's. At stop the directory is removed, and PID 1 went into a file
# system mounted there and deleted what it held (until 4.21.1). A mount
# point stays with what is in it, the rest goes; once it is unmounted the
# next stop removes everything.

wait_for_service rt-mnt STARTED 10
n=0
while [ ! -s /tmp/394-up ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done

# A file system of its own, and a bind mount of the one /run is on, which
# no device number tells from the directory.
mount -t tmpfs t394 /run/slinit-394/disk
echo keep > /run/slinit-394/disk/keep
mkdir -p /run/394-src
echo keep > /run/394-src/keep
mount --bind /run/394-src /run/slinit-394/bind
assert_eq "$(cat /run/slinit-394/bind/keep 2>/dev/null)" "keep" "the bind mount is in place"

slinitctl --system stop rt-mnt > /dev/null 2>&1
wait_for_service rt-mnt STOPPED 10
assert_eq "$(cat /run/slinit-394/disk/keep 2>/dev/null)" "keep" "a file system mounted in it keeps its files"
assert_eq "$(cat /run/394-src/keep 2>/dev/null)" "keep" "so does a directory bind-mounted in it"
[ -e /run/slinit-394/a ] && a=there || a=gone
assert_eq "$a" "gone" "the service's own files are removed"

umount /run/slinit-394/disk
umount /run/slinit-394/bind
rm -f /tmp/394-up
slinitctl --system start rt-mnt > /dev/null 2>&1
wait_for_service rt-mnt STARTED 10
slinitctl --system stop rt-mnt > /dev/null 2>&1
wait_for_service rt-mnt STOPPED 10
[ -e /run/slinit-394 ] && d=there || d=gone
assert_eq "$d" "gone" "without the mounts the whole directory is removed"

test_summary
