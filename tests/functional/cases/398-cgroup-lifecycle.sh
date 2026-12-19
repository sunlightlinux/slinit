#!/bin/sh
# 398: three things about a service's cgroup that need a real one.
#  - exit-type = cgroup: a stop after the main process has gone ends what
#    is left in the cgroup, and only then is the service STOPPED;
#  - a frozen service is not ended by its watchdog;
#  - a limit taken out of the description is lifted at the next start, in
#    a cgroup that outlived the stop.
if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    _TESTS_RUN=$((_TESTS_RUN + 1))
    skip_case "cgroup v2 not the mounted hierarchy"
fi
cg=/sys/fs/cgroup/system.slice
pid_of() { timeout 5 slinitctl --system status "$1" 2>/dev/null | awk '/PID:/ {print $2; exit}'; }

# exit-type = cgroup
wait_for_service drain-svc STARTED 10
n=0 # until the worker is alone in the cgroup
while [ "$(wc -l < $cg/drain-svc/cgroup.procs)" != 1 ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
w=$(cat $cg/drain-svc/cgroup.procs)
assert_contains "$(tr '\0' ' ' < /proc/$w/cmdline)" "sleep 3980" "the worker is alone in the cgroup"
assert_service_state drain-svc STARTED "the service is up on its worker"
timeout 20 slinitctl --system stop drain-svc > /dev/null 2>&1
wait_for_service drain-svc STOPPED 15
assert_service_state drain-svc STOPPED "the service stops"
[ -e "/proc/$w" ] && left=yes || left=no
assert_eq "$left" "no" "the stop ended the worker"
[ -e "$cg/drain-svc" ] && left=yes || left=no
assert_eq "$left" "no" "the cgroup was removed"

# freeze and the watchdog
wait_for_service wd-svc STARTED 10
p=$(pid_of wd-svc)
slinitctl --system freeze wd-svc > /dev/null 2>&1
n=0 # the kernel says so only once every process in it has stopped
while ! grep -q '^frozen 1' $cg/wd-svc/cgroup.events && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
assert_contains "$(cat $cg/wd-svc/cgroup.events)" "frozen 1" "wd-svc is frozen"
sleep 7 # two watchdog-timeouts
assert_service_state wd-svc STARTED "the watchdog leaves a frozen service alone"
assert_eq "$(cat $cg/wd-svc/cgroup.freeze)" "1" "it is still frozen"
slinitctl --system thaw wd-svc > /dev/null 2>&1
sleep 5
assert_service_state wd-svc STARTED "thawed, it feeds its watchdog again"
assert_eq "$(pid_of wd-svc)" "$p" "it is the same process"

# a limit that was taken out
wait_for_service lift-svc STARTED 10
assert_eq "$(cat $cg/lift-svc/memory.max)" "33554432" "memory.max as configured"
slinitctl --system stop lift-svc > /dev/null 2>&1
wait_for_service lift-svc STOPPED 10
assert_eq "$(cat $cg/lift-svc/memory.max 2>&1)" "33554432" "the cgroup outlived the stop"
sed -i '/^cgroup-/d' /etc/slinit.d/lift-svc
echo 'cgroup-pids-max = 18' >> /etc/slinit.d/lift-svc
slinitctl --system reload lift-svc > /dev/null 2>&1
slinitctl --system start lift-svc > /dev/null 2>&1
wait_for_service lift-svc STARTED 10
assert_eq "$(cat $cg/lift-svc/memory.max)" "max" "memory.max was lifted"
assert_eq "$(cat $cg/lift-svc/pids.max)" "18" "pids.max has the new value"

test_summary
