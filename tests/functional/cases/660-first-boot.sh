#!/bin/sh
# Test: condition-first-boot has one answer for the whole boot (4.25.0). The
# VM has no /etc/machine-id; early-svc writes one before the others start,
# and that ended the first boot for them. After the boot the file counts.

ran() { [ -e "/tmp/660-$1" ] && echo yes || echo no; }

wait_for_service boot STARTED 15
assert_eq "$(cat /etc/machine-id)" "0123456789abcdef0123456789abcdef" "the machine ID was written during the boot"
assert_eq "$(ran yes)" "yes" "condition-first-boot = yes still holds after that"
assert_eq "$(ran no)" "no" "and = no does not"

rm -f /tmp/660-yes
slinitctl --system stop late-yes > /dev/null 2>&1
slinitctl --system stop late-no > /dev/null 2>&1
slinitctl --system start late-yes > /dev/null 2>&1
slinitctl --system start late-no > /dev/null 2>&1
assert_eq "$(ran yes)" "no" "after the boot it is no first boot any more"
assert_eq "$(ran no)" "yes" "and = no holds"
test_summary
