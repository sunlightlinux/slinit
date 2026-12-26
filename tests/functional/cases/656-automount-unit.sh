#!/bin/sh
# Test: a .automount unit (4.25.0): the .mount unit beside it is mounted at
# the first access, and taken down when it has been idle.

KO=/lib/slinit-test-modules/autofs4.ko
if ! grep -qw autofs /proc/filesystems; then
    [ -f "$KO" ] || skip_case "no autofs in the kernel and no autofs4.ko in the image"
    insmod "$KO" 2>/tmp/656.insmod ||
        skip_case "autofs4.ko does not load: $(cat /tmp/656.insmod)"
fi

types() { awk '$2 == "/srv/t656" { printf "%s ", $3 }' /proc/mounts; }
# types_are WANT: waits up to 20 s for the mounts there to be WANT.
types_are() {
    _i=0
    while [ "$(types)" != "$1" ] && [ $_i -lt 100 ]; do
        sleep 0.2; _i=$((_i + 1))
    done
    types
}

timeout 20 slinitctl --system start srv-t656.automount 2>&1
assert_service_state srv-t656.automount STARTED "the automount started"
# It says it is ready once the trigger is there: no wait.
assert_eq "$(types)" "autofs " "only the trigger is there"

timeout 10 ls /srv/t656 >/dev/null 2>&1; rc=$?
assert_eq "$rc" "0" "the first access is answered"
assert_eq "$(types)" "autofs tmpfs " "and has mounted the .mount unit's tmpfs"
assert_contains "$(grep '/srv/t656 tmpfs' /proc/mounts)" "size=1024k" "with its Options="

assert_eq "$(types_are "autofs ")" "autofs " "the idle mount is taken down"
timeout 10 touch /srv/t656/x; rc=$?
assert_eq "$rc" "0" "the next access mounts it again"

timeout 30 slinitctl --system stop srv-t656.automount 2>&1
wait_for_service srv-t656.automount STOPPED 10
assert_eq "$(types)" "" "nothing is mounted after the stop"
test_summary
