#!/bin/sh
# 539: slinit-mount with one mount point below another.
#
# The units were set up in the order of their file names: an outer mount
# point set up after an inner one hid it (4.22.0). Here the inner one's
# file comes first, so nothing but the order of the paths saves it. A
# reload that replaces the outer one sets the inner one up again.

KO=/lib/slinit-test-modules/autofs4.ko
if ! grep -qw autofs /proc/filesystems; then
    [ -f "$KO" ] || skip_case "no autofs in the kernel and no autofs4.ko in the image"
    insmod "$KO" 2>/tmp/539.insmod ||
        skip_case "autofs4.ko does not load: $(cat /tmp/539.insmod)"
fi

B=/srv/539
mkdir -p $B/units $B/outer/one $B/outer2/one $B/inner/two
echo outer > $B/outer/one/file
echo outer2 > $B/outer2/one/file
echo inner > $B/inner/two/file
printf '%s\n' "what=$B/inner" "where=$B/auto/sub" 'type=none' 'options=bind' > $B/units/a.mount
printf '%s\n' "what=$B/outer" "where=$B/auto" 'type=none' 'options=bind' > $B/units/b.mount
printf '%s\n' 'type = process' \
    "command = /usr/bin/slinit-mount -d $B/units --foreground" \
    'logfile = /tmp/539.log' 'restart = false' > /etc/slinit.d/test-539

# wait_log TEXT: the daemon has logged TEXT.
wait_log() {
    _i=0
    while ! grep -q "$1" /tmp/539.log 2>/dev/null && [ $_i -lt 60 ]; do
        sleep 0.25; _i=$((_i + 1))
    done
}

slinitctl --system start test-539 > /dev/null 2>&1
wait_log "entering event loop"
assert_eq "$(timeout 10 cat $B/auto/one/file)" "outer" "the outer mount point answers"
assert_eq "$(timeout 10 cat $B/auto/sub/two/file)" "inner" "and the one below it"

sed -i "s,^what=.*,what=$B/outer2," $B/units/b.mount
slinitctl --system signal HUP test-539 > /dev/null 2>&1
wait_log "reload complete"
assert_eq "$(timeout 10 cat $B/auto/one/file)" "outer2" "the outer one is replaced"
assert_eq "$(timeout 10 cat $B/auto/sub/two/file)" "inner" "and the one below it set up again"

slinitctl --system stop test-539 > /dev/null 2>&1
wait_for_service test-539 STOPPED 15
assert_eq "$(grep -c " $B/auto" /proc/self/mountinfo)" "0" "nothing is left mounted after the stop"
assert_not_contains "$(cat /tmp/539.log)" "close $B" "and every mount point closed without an error"
sed 's/^/  | /' /tmp/539.log | tail -30
test_summary
