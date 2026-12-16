#!/bin/sh
# Test: the limits of a service in a nested slice reach the kernel when
# nothing had enabled the controllers in the root cgroup, and a service
# in the slice above still gets a cgroup of its own.
if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    _TESTS_RUN=$((_TESTS_RUN + 1))
    skip_case "cgroup v2 not the mounted hierarchy"
fi

wait_for_service "nested-svc" "STARTED" 10
wait_for_service "plain-svc" "STARTED" 10

cg=/sys/fs/cgroup/system.slice/system-foo.slice/nested-svc
assert_eq "$(cat $cg/memory.max 2>&1)" "33554432" "memory.max of the nested service"
assert_eq "$(cat $cg/pids.max 2>&1)" "17" "pids.max of the nested service"

pid=$(slinitctl --system status nested-svc | awk '/PID:/ {print $2; exit}')
assert_contains "$(cat /proc/$pid/cgroup 2>&1)" "/system.slice/system-foo.slice/nested-svc" "nested service is in its cgroup"
pid=$(slinitctl --system status plain-svc | awk '/PID:/ {print $2; exit}')
assert_contains "$(cat /proc/$pid/cgroup 2>&1)" "/system.slice/plain-svc" "service in the slice above is in its cgroup"

test_summary
