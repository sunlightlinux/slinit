#!/bin/sh
# 362-startup-cgroup: startup-cpu-weight / startup-memory-high, systemd's
# StartupCPUWeight= & co. (since 4.6.0): a service started while the
# system boots gets the startup values; when the boot service reaches
# STARTED, a running one gets its cgroup-* weight back (cpu.weight 200)
# and keeps the startup memory.high, as systemd re-applies only CPU and
# IO to running units; one started after the boot gets the steady values
# from the start. A weight slinitctl set-property changed during the
# boot is the operator's: the boot's end leaves it.

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
wait_for_service "boot" "STARTED" 15
wait_for_service "early-svc" "STARTED" 10

_TESTS_RUN=$((_TESTS_RUN + 4))
probe=$(tr '\n' ' ' < /run/362-probe 2>/dev/null)
if [ "$probe" = "50 67108864 " ]; then
    echo "OK: a service started during the boot got the startup values"
else
    echo "FAIL: during the boot the cgroup held '$probe' (want '50 67108864 ')"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

CG=/sys/fs/cgroup/slinit/362-early
i=0
while [ $i -lt 50 ] && [ "$(cat $CG/cpu.weight 2>/dev/null)" != 200 ]; do
    sleep 0.1; i=$((i + 1))
done
w=$(cat $CG/cpu.weight 2>/dev/null); h=$(cat $CG/memory.high 2>/dev/null)
if [ "$w" = 200 ] && [ "$h" = 67108864 ]; then
    echo "OK: after the boot the running service got its weight back (200) and kept memory.high"
else
    echo "FAIL: after the boot: cpu.weight '$w', memory.high '$h'"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# By now early-svc was retuned; the same retune pass covers early-sp.
sleep 0.5
w=$(cat /sys/fs/cgroup/slinit/362-sp/cpu.weight 2>/dev/null)
if [ "$w" = 700 ]; then
    echo "OK: the boot's end kept the weight set-property gave during the boot"
else
    echo "FAIL: set-property weight overwritten at the boot's end: cpu.weight '$w' (want 700)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

cat > /etc/slinit.d/zz362late <<'SVC'
type = process
cgroup              = /sys/fs/cgroup/slinit/362-late
cgroup-cpu-weight   = 300
startup-cpu-weight  = 50
command = /bin/sh -c "exec sleep 600"
SVC
slinitctl --system start zz362late > /dev/null 2>&1
w=$(cat /sys/fs/cgroup/slinit/362-late/cpu.weight 2>/dev/null)
if [ "$w" = 300 ]; then
    echo "OK: a service started after the boot got the steady value"
else
    echo "FAIL: late service cpu.weight '$w' (want 300)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
slinitctl --system stop zz362late > /dev/null 2>&1
rm -f /etc/slinit.d/zz362late /run/362-probe
test_summary
