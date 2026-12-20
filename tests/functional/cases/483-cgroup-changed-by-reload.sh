#!/bin/sh
# 483: a reload gives a running service another cgroup. That is for its next
# start: until then the service stays in the cgroup it was started in, and
# its stop ends what is there and removes it. Until 4.22.0 the stop looked in
# the new one, and left processes behind in the old.
if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    _TESTS_RUN=$((_TESTS_RUN + 1))
    skip_case "cgroup v2 not the mounted hierarchy"
fi
OLD=/sys/fs/cgroup/slinit/483-old
NEW=/sys/fs/cgroup/slinit/483-new
F=/etc/slinit.d/cgmove

wait_for_service cgmove STARTED 10
n=0
while [ ! -s /tmp/483-stray ] && [ $n -lt 50 ]; do sleep 0.2; n=$((n + 1)); done
stray=$(cat /tmp/483-stray)
assert_contains "$(cat $OLD/cgroup.procs)" "$stray" "a process of another session is in the cgroup"

sed "s,483-old,483-new," $F > /tmp/483-unit && cat /tmp/483-unit > $F
slinitctl --system reload cgmove; rc=$?
assert_eq "$rc" "0" "reload succeeds"
slinitctl --system stop cgmove
assert_service_state cgmove STOPPED "the service has stopped"
n=0
while kill -0 "$stray" 2>/dev/null && [ $n -lt 25 ]; do sleep 0.2; n=$((n + 1)); done
kill -0 "$stray" 2>/dev/null && x=alive || x=gone
assert_eq "$x" gone "the stop ended the process in the old cgroup"
# The stop does not wait for the stray to be gone: the cgroup is then removed
# a moment after it.
n=0
while [ -d $OLD ] && [ $n -lt 25 ]; do sleep 0.2; n=$((n + 1)); done
[ -d $OLD ] && x=left || x=removed
assert_eq "$x" removed "the old cgroup is removed"

slinitctl --system start cgmove
wait_for_service cgmove STARTED 10
[ -s $NEW/cgroup.procs ] && x=new || x=$(cat $NEW/cgroup.procs 2>&1)
[ -n "$(cat $NEW/cgroup.procs 2>/dev/null)" ] && x=new
assert_eq "$x" new "the next start is in the new cgroup"
test_summary
