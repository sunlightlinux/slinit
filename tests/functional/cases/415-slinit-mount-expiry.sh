#!/bin/sh
# 415: slinit-mount takes an idle mount down, a direct one too, and leaves
# one in use alone.
#
# For a direct mount the kernel sends a number in place of a name. It was
# joined to the mount point, so the unmount failed: the mount never expired
# and was left behind when the daemon stopped (4.21.1).

KO=/lib/slinit-test-modules/autofs4.ko
if ! grep -qw autofs /proc/filesystems; then
    [ -f "$KO" ] || skip_case "no autofs in the kernel and no autofs4.ko in the image"
    insmod "$KO" 2>/tmp/415.insmod ||
        skip_case "autofs4.ko does not load: $(cat /tmp/415.insmod)"
fi

B=/srv/415
mkdir -p $B/units $B/src/data
echo here > $B/src/data/file
printf '%s\n' "what=$B/src/data" "where=$B/direct" 'type=none' 'options=bind' \
    'autofs-type=direct' 'timeout=1' > $B/units/direct.mount
printf '%s\n' "what=$B/src" "where=$B/auto" 'type=none' 'options=bind' \
    'timeout=1' > $B/units/indirect.mount
printf '%s\n' 'type = process' \
    "command = /usr/bin/slinit-mount -d $B/units --expire-interval 1 --foreground" \
    'logfile = /tmp/415.log' 'restart = false' > /etc/slinit.d/test-415

# mounts PATH: how many file systems other than autofs are mounted there.
mounts() { grep " $1 " /proc/self/mountinfo | grep -vc ' - autofs '; }
# wait_mounts PATH N SECONDS
wait_mounts() {
    _i=0
    while [ "$(mounts "$1")" != "$2" ] && [ $_i -lt $(($3 * 4)) ]; do
        sleep 0.25; _i=$((_i + 1))
    done
}

slinitctl --system start test-415 > /dev/null 2>&1
_i=0
while [ "$(grep -c "$B/.* - autofs " /proc/self/mountinfo)" != 2 ] && [ $_i -lt 40 ]; do
    sleep 0.25; _i=$((_i + 1))
done
assert_eq "$(grep -c "$B/.* - autofs " /proc/self/mountinfo)" "2" "both mount points are set up"

assert_eq "$(timeout 10 cat $B/direct/file)" "here" "the first access mounts the direct one"
assert_eq "$(mounts $B/direct)" "1" "once"
assert_eq "$(timeout 10 cat $B/auto/data/file)" "here" "the first access mounts the indirect one"

wait_mounts $B/direct 0 30
assert_eq "$(mounts $B/direct)" "0" "the idle direct mount is taken down"
wait_mounts $B/auto/data 0 30
assert_eq "$(mounts $B/auto/data)" "0" "and the idle indirect one"

(cd $B/direct && exec sleep 600) &
user=$!
wait_mounts $B/direct 1 10
assert_eq "$(timeout 10 cat $B/auto/data/file)" "here" "both can be mounted again"
wait_mounts $B/auto/data 0 30
assert_eq "$(mounts $B/auto/data)" "0" "the idle one is taken down again"
sleep 3 # the sweep runs every second
assert_eq "$(mounts $B/direct)" "1" "the one in use stays"
kill $user; wait $user 2>/dev/null

timeout 10 cat $B/direct/file > /dev/null
slinitctl --system stop test-415 > /dev/null 2>&1
wait_for_service test-415 STOPPED 15
assert_eq "$(grep -c " $B/direct \| $B/auto" /proc/self/mountinfo)" "0" "nothing is left mounted after the stop"
sed 's/^/  | /' /tmp/415.log | tail -30
test_summary
