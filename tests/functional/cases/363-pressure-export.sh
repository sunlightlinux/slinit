#!/bin/sh
# 363-pressure-export: memory-pressure-export, systemd's
# MemoryPressureWatch= (since 4.7.0). A service with a cgroup of its own
# is told through $MEMORY_PRESSURE_WATCH and $MEMORY_PRESSURE_WRITE to
# watch its memory.pressure: the file is its user's, stays writable under
# protect-control-groups while the rest of the tree goes read-only, and
# the kernel takes the trigger written into it. "no" is /dev/null; a
# service in the shared default cgroup gets neither variable.

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
if ! cat /proc/pressure/memory > /dev/null 2>&1; then
    skip_case "the kernel accounts no pressure (PSI)"
fi
mkdir -p /run/363 && chmod 0777 /run/363
for s in pe-own pe-off pe-shared; do
    slinitctl --system start "$s" > /dev/null 2>&1
    wait_for_service "$s" "STARTED" 5
done
for f in own.env own.owner own.trigger own.mounts off.env shared.env; do
    n=0
    while [ ! -e "/run/363/$f" ] && [ "$n" -lt 30 ]; do sleep 0.1; n=$((n + 1)); done
done

# "some 150000 2000000" and its NUL, base64 (the threshold in usec).
want="MEMORY_PRESSURE_WATCH=/sys/fs/cgroup/slinit/363-own/memory.pressure
MEMORY_PRESSURE_WRITE=c29tZSAxNTAwMDAgMjAwMDAwMAA="
assert_eq "$(cat /run/363/own.env 2>/dev/null)" "$want" "own cgroup: the watch and trigger variables"
assert_eq "$(cat /run/363/own.owner 2>/dev/null)" "nobody" "memory.pressure is the service user's"
assert_eq "$(cat /run/363/own.trigger 2>/dev/null)" "ok" "the kernel took the trigger"
assert_eq "$(cat /run/363/own.mounts 2>/dev/null)" "ro rw" "the cgroup tree read-only, memory.pressure writable"
assert_eq "$(cat /run/363/off.env 2>/dev/null)" "MEMORY_PRESSURE_WATCH=/dev/null" "no: told not to watch"
assert_eq "$(cat /run/363/shared.env 2>/dev/null)" "" "shared cgroup: no variable"
assert_eq "$(slinitctl --system show pe-off 2>/dev/null | grep '^MemoryPressureWatch=')" \
    "MemoryPressureWatch=no" "show prints systemd's name"

test_summary
