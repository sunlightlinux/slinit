#!/bin/sh
# 369-delegate-subgroup: delegate-subgroup (systemd's DelegateSubgroup=,
# since 4.9.0). dg-svc's main process starts in .../369-dg/supervisor, so
# the delegated 369-dg holds no process and the payload enables memory, a
# domain controller the kernel refuses in a cgroup with processes, for
# its children there. A reload-command, a control process, then starts in
# .../369-dg/.control, as systemd's do: in 369-dg itself, now an inner
# node, the kernel would refuse it. The stop takes the whole tree down.

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
CG=/sys/fs/cgroup/slinit/369-dg

slinitctl --system start dg-svc > /dev/null 2>&1
wait_for_service "dg-svc" "STARTED" 10
n=0
while [ ! -e /run/369/main-cg ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
sleep 0.3
assert_eq "$(sed 's/^0:://' /run/369/main-cg 2>/dev/null)" "/slinit/369-dg/supervisor" "the main process started in its delegate-subgroup"
assert_eq "$(cat /run/369/enabled 2>/dev/null)" "enabled" "the payload enabled memory in the delegated cgroup"
assert_eq "$(cat $CG/cgroup.subtree_control 2>/dev/null)" "memory" "the delegated cgroup hands memory to its children"

slinitctl --system reload-signal dg-svc > /dev/null 2>&1
rc=$?
assert_eq "$rc" "0" "the reload-command ran in a cgroup with controllers enabled"
assert_eq "$(sed 's/^0:://' /run/369/reload-cg 2>/dev/null)" "/slinit/369-dg/.control" "the reload-command ran in .control"

slinitctl --system stop dg-svc > /dev/null 2>&1
wait_for_service "dg-svc" "STOPPED" 10
n=0
while [ -d "$CG" ] && [ "$n" -lt 30 ]; do sleep 0.1; n=$((n + 1)); done
if [ -d "$CG" ]; then
    assert_eq "left: $(find $CG -type d | tr '\n' ' ')" "gone" "the delegated tree went with the service"
else
    assert_eq "gone" "gone" "the delegated tree went with the service"
fi

test_summary
