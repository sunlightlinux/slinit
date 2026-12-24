#!/bin/sh
# 605-cgroup-values-told: what a start could not set in the service's cgroup
# is all in the log (since 4.24.0; before, only the last refusal, and nothing
# of a cpuset partition the kernel could not make), and set-property gives a
# weight to a service with cpu.idle (before: "invalid argument").

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
wait_for_service "told-svc" "STARTED" 15
wait_for_service "idle-svc" "STARTED" 15
CG=/sys/fs/cgroup/slinit605

log=$(grep -a "Service 'told-svc': started without" /run/slinit/catch-all.log)
assert_contains "$log" "memory.low=nonsense" "the first refused value is told"
assert_contains "$log" "pids.max=nonsense" "and so is the second"
part=$(cat "$CG/deep/told/cpuset.cpus.partition" 2>/dev/null)
echo "INFO: partition: $part"
case "$part" in
    *invalid*) assert_contains "$log" "$part" "the partition that is invalid is told, with the reason" ;;
esac

assert_eq "$(cat $CG/idle/cpu.idle)" "1" "cpu.idle is set"
out=$(slinitctl set-property idle-svc CPUWeight=50 2>&1); rc=$?
assert_eq "$rc" "0" "set-property gives it a weight: $out"
assert_eq "$(cat $CG/idle/cpu.weight)/$(cat $CG/idle/cpu.idle)" "50/0" "which ends cpu.idle"
slinitctl set-property idle-svc CPUWeight= >/dev/null 2>&1
assert_eq "$(cat $CG/idle/cpu.weight)" "100" "an empty CPUWeight= puts the default back"

test_summary
