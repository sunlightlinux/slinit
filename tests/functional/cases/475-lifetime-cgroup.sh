#!/bin/sh
# 475: systemd units whose life is read from a cgroup of their own, which
# neither unit asks for with Slice=:
#  - Type=forking without PIDFile= starts, and its daemon is followed: it
#    is the main process, and the service ends with it;
#  - ExitType=cgroup goes on with a background job of the shell that was
#    its main process, until that has ended, and a signal reaches the job.
if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    _TESTS_RUN=$((_TESTS_RUN + 1))
    skip_case "cgroup v2 not the mounted hierarchy"
fi
cg=/sys/fs/cgroup/system.slice
prop() { timeout 10 slinitctl --system show -P "$2" "$1" 2>/dev/null; }

assert_exit_code "timeout 20 slinitctl --system start forks" 0 "a forking unit without PIDFile= starts"
m=$(prop forks MainPID)
assert_contains "$(tr '\0' ' ' < "/proc/${m:-0}/cmdline" 2>/dev/null)" "sleep 4750" "its main process is the daemon"
[ "${m:-0}" -gt 1 ] && kill -KILL "$m"
wait_for_service forks STOPPED 15
assert_service_state forks STOPPED "it ends with the daemon"

assert_exit_code "timeout 20 slinitctl --system start leaves" 0 "the ExitType=cgroup unit starts"
# The one process in the cgroup is the shell first, and then its child that is
# not the job yet: wait for the job itself.
job() { tr '\0' ' ' < "/proc/$(cat $cg/leaves/cgroup.procs 2>/dev/null)/cmdline" 2>/dev/null; }
n=0
while [ "$(job)" != "/bin/sleep 4751 " ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(job)" "/bin/sleep 4751 " "the job outlives the shell"
sleep 1
assert_service_state leaves STARTED "the service goes on with the job"
[ -e /run/leaves.post ] && post=yes || post=no
assert_eq "$post" "no" "ExecStopPost= waits for the job too"
assert_exit_code "timeout 10 slinitctl --system signal KILL leaves" 0 "a signal has a process to go to"
wait_for_service leaves STOPPED 15
assert_service_state leaves STOPPED "it ends with the job"
n=0
while [ ! -s /run/leaves.post ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /run/leaves.post 2>/dev/null)" "success" "by the result of its main process"

test_summary
