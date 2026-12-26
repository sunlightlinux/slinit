#!/bin/sh
# Test: the limits of a .slice unit hold for its services (4.25.0).
#
# test-653a and test-653b have Slice=test653-in.slice, which is below
# test653.slice. MemoryMax= of the outer one, its TasksMax= as a drop-in
# has it and MemoryHigh= of the inner one are in the slices' cgroups once
# a service runs there; before, the slice units were not read. What is
# written by hand after that stays when another service of the slice
# starts.
if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    _TESTS_RUN=$((_TESTS_RUN + 1))
    skip_case "cgroup v2 not the mounted hierarchy"
fi

slinitctl --system start test-653a >/dev/null 2>&1
wait_for_service test-653a "STARTED" 10
top=/sys/fs/cgroup/test653.slice
in=$top/test653-in.slice
assert_eq "$(cat $top/memory.max 2>&1)" "314572800" "MemoryMax= of the outer slice"
assert_eq "$(cat $top/pids.max 2>&1)" "60" "TasksMax= of the outer slice's drop-in"
assert_eq "$(cat $in/memory.high 2>&1)" "209715200" "MemoryHigh= of the inner slice"
pid=$(slinitctl --system status test-653a | awk '/PID:/ {print $2; exit}')
assert_contains "$(cat "/proc/$pid/cgroup" 2>&1)" "/test653.slice/test653-in.slice/test-653a" "the service is in the slice"

echo 70 > $top/pids.max
slinitctl --system start test-653b >/dev/null 2>&1
wait_for_service test-653b "STARTED" 10
assert_eq "$(cat $top/pids.max 2>&1)" "70" "a value set by hand stays when another service starts"

# The limit goes from the slice unit: the next start in the slice lifts it,
# with test-653a running there.
sed -i '/^MemoryMax=/d' /etc/systemd/system/test653.slice
for s in test-653a test-653b; do
    slinitctl --system reload $s >/dev/null 2>&1
done
slinitctl --system restart test-653b >/dev/null 2>&1
wait_for_service test-653b "STARTED" 10
_i=0
while [ "$(cat $top/memory.max)" != max ] && [ $_i -lt 50 ]; do
    sleep 0.2; _i=$((_i + 1))
done
assert_eq "$(cat $top/memory.max 2>&1)" "max" "a MemoryMax= taken out of the slice unit is lifted"
assert_eq "$(cat $top/pids.max 2>&1)" "70" "and the value set by hand still stays"

slinitctl --system stop test-653a >/dev/null 2>&1
slinitctl --system stop test-653b >/dev/null 2>&1
test_summary
