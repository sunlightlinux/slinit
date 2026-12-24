#!/bin/sh
# 580: namespace-ipc alone goes through slinit-runner for its /dev/mqueue
# (since 4.24.0), and nothing else about the service changes: SIGPIPE is
# not ignored, a missing command fails the start, and a user namespace
# whose map has no ID 0 still starts, without the runner.
mkdir -p /run/580 /dev/mqueue
_mq=no
if ! grep -q ' /dev/mqueue ' /proc/self/mountinfo; then
    mount -t mqueue mqueue /dev/mqueue 2>/dev/null && _mq=yes
fi
: > /dev/mqueue/zz580 2>/dev/null

cat > /etc/slinit.d/zz580a <<'E2'
type = process
namespace-ipc = yes
command = /bin/sh -c "ls /dev/mqueue > /run/580/mq; exec sleep 1000"
restart = no
E2
cat > /etc/slinit.d/zz580m <<'E2'
type = process
namespace-ipc = yes
command = /nonexistent/zz580
restart = no
E2
cat > /etc/slinit.d/zz580u <<'E2'
type = process
namespace-ipc = yes
namespace-user = yes
namespace-uid-map = 1000:1000:10
namespace-gid-map = 1000:1000:10
run-as = 1000:1000
command = /bin/sleep 1000
restart = no
E2

slinitctl --system start zz580a > /dev/null 2>&1
wait_for_service zz580a STARTED 10
pid=$(slinitctl --system status zz580a 2>/dev/null | awk '/PID:/ { print $2; exit }')
n=0; while [ "$(cat "/proc/$pid/comm" 2>/dev/null)" != sleep ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(awk '/^SigIgn:/ { print $2 }' "/proc/$pid/status" 2>/dev/null)" 0000000000000000 "no signal is ignored"
if [ -e /dev/mqueue/zz580 ]; then
    assert_eq "$(cat /run/580/mq)" "" "the host's message queue is not in its /dev/mqueue"
else
    echo "SKIP: no message queue can be made here; /dev/mqueue is not checked"
fi

slinitctl --system start zz580m > /dev/null 2>&1; rc=$?
assert_eq "$([ "$rc" -ne 0 ] && echo failed)" failed "a missing command fails the start"
wait_for_service zz580m STOPPED 10

slinitctl --system start zz580u > /dev/null 2>&1
wait_for_service zz580u STARTED 10
pid=$(slinitctl --system status zz580u 2>/dev/null | awk '/PID:/ { print $2; exit }')
assert_eq "$(awk '/^Uid:/ { print $2 }' "/proc/$pid/status" 2>/dev/null)" 1000 "a user namespace without ID 0 starts, as its user"

for s in a m u; do
    slinitctl --system stop zz580$s > /dev/null 2>&1
    rm -f /etc/slinit.d/zz580$s
done
rm -f /dev/mqueue/zz580
[ "$_mq" = yes ] && umount /dev/mqueue 2>/dev/null
rm -rf /run/580
test_summary
