#!/bin/sh
# 589-oom-policy: what a service comes to when the kernel's OOM killer takes
# a child of it, with each oom-policy: continue leaves it as it is, stop
# stops it the usual way, kill kills all of its cgroup. And where the cgroup
# has no memory controller the policy cannot act, which is told once (since
# 4.24.0). The kills are real ones, of a 24 MB cgroup in the test's VM.

[ -e /sys/fs/cgroup/cgroup.controllers ] || {
    # The case mounts it (589-oom-policy.d/system-init): not a skip.
    assert_eq "none" "cgroup v2" "what /sys/fs/cgroup is"
    test_summary
    exit 1
}
cg=/sys/fs/cgroup/slinit589.slice
log=/run/slinit/catch-all.log

# until_true COMMAND...: true within 10 seconds, or not.
until_true() {
    _n=0
    while ! "$@" 2> /dev/null; do
        [ $_n -lt 100 ] || return 1
        sleep 0.1
        _n=$((_n + 1))
    done
}
kills() { awk '$1 == "oom_kill" { print $2 }' "$cg/oom-$1/memory.events"; }

for p in continue stop kill; do
    timeout 10 slinitctl --system start oom-$p > /dev/null 2>&1
    until_true test -s /run/589-$p.up
    assert_eq "$(kills $p)" "0" "$p: no kill so far"
done

# The kernel has killed the child, and the service goes on with the rest.
read -r main sleeper < /run/589-continue.up
touch /run/589-continue.go
until_true test -s /run/589-continue.dd
assert_eq "$(cat /run/589-continue.dd)" "137" "continue: the child was killed"
assert_eq "$(kills continue)" "1" "continue: by the OOM killer"

# Stopped as by slinitctl stop: SIGTERM, and the service's own clean end.
touch /run/589-stop.go
until_true test -s /run/589-stop.result
wait_for_service oom-stop STOPPED 10
assert_eq "$(cat /run/589-stop.term 2>&1)" "term" "stop: the main process got SIGTERM"
assert_eq "$(cat /run/589-stop.result 2>&1)" "success" "stop: the result"

# Nothing is asked, and nothing is left.
read -r kmain ksleeper < /run/589-kill.up
touch /run/589-kill.go
until_true test -s /run/589-kill.result
wait_for_service oom-kill STOPPED 10
assert_eq "$(cat /run/589-kill.result 2>&1)" "oom-kill" "kill: the result"
assert_eq "$(ls /run/589-kill.term 2>/dev/null)" "" "kill: no SIGTERM"
for pid in $kmain $ksleeper; do
    until_true test ! -e "/proc/$pid"
    assert_eq "$(ls -d /proc/$pid 2>/dev/null)" "" "kill: $pid is gone"
done

# By now a policy would have acted on the first one.
assert_service_state oom-continue STARTED "continue: the service still runs"
assert_eq "$(awk '/^PPid:/ { print $2 }' /proc/$sleeper/status)" "$main" "continue: with the same processes"

# No memory controller: told, and once, however often it starts.
warned() { [ "$(grep -a "'oom-nomem'" $log | grep -c "no memory controller")" -ge 1 ]; }
timeout 10 slinitctl --system start oom-nomem > /dev/null 2>&1
until_true test -s /run/589-nomem.up
cd /sys/fs/cgroup/slinit589n.slice/oom-nomem
assert_eq "$(ls cgroup.events memory.events 2>/dev/null)" "cgroup.events" "nomem: a cgroup without the controller"
cd /
until_true warned
rm /run/589-nomem.up
timeout 10 slinitctl --system restart oom-nomem > /dev/null 2>&1
until_true test -s /run/589-nomem.up
timeout 10 slinitctl --system stop oom-nomem > /dev/null 2>&1
assert_eq "$(grep -a "'oom-nomem'" $log | grep -c "no memory controller")" "1" "nomem: told once"
assert_not_contains "$(grep -a "'oom-stop'\|'oom-kill'" $log)" "no memory controller" "the others have it"

test_summary
