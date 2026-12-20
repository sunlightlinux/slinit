#!/bin/sh
# 540: a start that looks at a path on a file system that does not answer
# holds up nobody else (4.23.0). A FUSE mount nobody serves stands in for a
# file server that is gone.

KO=/lib/slinit-test-modules/fuse.ko
if ! grep -qw fuse /proc/filesystems; then
    [ -f "$KO" ] || skip_case "no FUSE in the kernel and no fuse.ko in the image"
    insmod "$KO" 2>/tmp/540.insmod ||
        skip_case "fuse.ko does not load: $(cat /tmp/540.insmod)"
fi
[ -c /dev/fuse ] || mknod /dev/fuse c 10 229
D=/mnt/540
mkdir -p $D
# Closing descriptor 9 ends the connection, and every wait on it.
exec 9<>/dev/fuse || skip_case "cannot open /dev/fuse"
mount -t fuse -o fd=9,rootmode=40000,user_id=0,group_id=0 gone $D 2>/tmp/540.mount ||
    skip_case "cannot mount FUSE: $(cat /tmp/540.mount)"

svc() { n=$1; shift; printf '%s\n' 'type = process' 'command = /bin/sleep 600' "$@" > /etc/slinit.d/test-540$n; }
svc cond "condition-path-exists = $D/x"
svc rw "assert-path-is-read-write = $D"
svc req "required-files = $D/x"
svc dir "working-dir = $D"
svc env "env-file = $D/env"
svc mnt "assert-path-is-mount-point = $D"
printf '%s\n' 'type = internal' > /etc/slinit.d/test-540other

slinitctl --system start test-540mnt >/dev/null 2>&1 9>&-
assert_service_state test-540mnt "STARTED" "the mount point itself is told from the mount table"

for n in cond rw req dir env; do
    timeout 20 slinitctl --system --no-wait start test-540$n >/dev/null 2>&1 9>&-
    timeout 20 slinitctl --system start test-540other >/dev/null 2>&1 9>&-
    assert_service_state test-540other "STARTED" "$n: another service starts"
    assert_service_state test-540$n "STARTING" "$n: the service waits"
    timeout 20 slinitctl --system stop test-540other >/dev/null 2>&1 9>&-
    timeout 20 slinitctl --system stop test-540$n >/dev/null 2>&1 9>&-
    assert_service_state test-540$n "STOPPED" "$n: a stop ends the wait"
done

slinitctl --system stop test-540mnt >/dev/null 2>&1 9>&-
exec 9>&-
umount $D 2>/dev/null
rm -f /etc/slinit.d/test-540*
test_summary
