#!/bin/sh
# 369-delegate-subgroup: delegate-subgroup (systemd's DelegateSubgroup=,
# since 4.10.0). dg-svc's main process starts in .../369-dg/supervisor, so
# the delegated 369-dg holds no process and the payload enables memory, a
# domain controller the kernel refuses in a cgroup with processes, for
# its children there. A reload-command, a control process, then starts in
# .../369-dg/.control, as systemd's do: in 369-dg itself, now an inner
# node, the kernel would refuse it. The stop takes the whole tree down.
# dg-ns adds a cgroup namespace, whose root must be the delegated cgroup
# (the payload sees itself in /supervisor), not the subgroup (/). dg-bg,
# a bgprocess with guess-main-pid, finds its daemon in the subgroup.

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

slinitctl --system start dg-ns > /dev/null 2>&1
wait_for_service "dg-ns" "STARTED" 10
n=0
while [ ! -s /run/369/ns-cg ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /run/369/ns-cg 2>/dev/null)" "0::/supervisor" "the cgroup namespace's root is the delegated cgroup"
pid=$(slinitctl --system status dg-ns 2>/dev/null | awk '/PID:/ { print $2; exit }')
assert_eq "$(sed 's/^0:://' /proc/$pid/cgroup 2>/dev/null)" "/slinit/369-dgns/supervisor" "and the payload runs in its subgroup"
slinitctl --system stop dg-ns > /dev/null 2>&1

slinitctl --system start dg-bg > /dev/null 2>&1
wait_for_service "dg-bg" "STARTED" 10
pid=$(slinitctl --system status dg-bg 2>/dev/null | awk '/PID:/ { print $2; exit }')
assert_eq "$(tr '\0' ' ' < /proc/$pid/cmdline 2>/dev/null)" "sleep 600 " "guess-main-pid found the daemon in the subgroup"
slinitctl --system stop dg-bg > /dev/null 2>&1

test_summary
