#!/bin/sh
# 392-finish-command-scripted: finish-command (ExecStopPost=) on scripted
# and bgprocess services (since 4.21.0; it was ignored before). It runs
# after the stop-command, which STOPPED waits for; after a start that
# failed, where the stop-command does not run; and between a daemon's
# death and its restart.

rm -f /tmp/fin-s /tmp/fin-f /tmp/fin-b
words() { tr '\n' ' ' < "$1" 2>/dev/null; }

slinitctl --system start fin-s > /dev/null 2>&1
wait_for_service fin-s "STARTED" 5
assert_eq "$(words /tmp/fin-s)" "start " "the start alone runs no finish-command"
slinitctl --system --no-wait stop fin-s > /dev/null 2>&1
sleep 1
assert_service_state "fin-s" "STOPPING" "fin-s is STOPPING while its finish-command runs"
wait_for_service fin-s "STOPPED" 10
assert_eq "$(words /tmp/fin-s)" "start stop finish:0:0:success:exited:0 " "stop-command, then finish-command"

slinitctl --system start fin-f > /dev/null 2>&1
wait_for_service fin-f "STOPPED" 5
sleep 1
assert_eq "$(words /tmp/fin-f)" "finish:3:0:exit-code:exited:3 " "a failed start runs the finish-command only"

slinitctl --system start fin-b > /dev/null 2>&1
wait_for_service fin-b "STARTED" 5
p=$(cat /run/fin-b.pid)
kill -9 "$p"
n=0
while [ "$n" -lt 50 ] && [ "$(cat /run/fin-b.pid)" = "$p" ]; do sleep 0.2; n=$((n + 1)); done
wait_for_service fin-b "STARTED" 5
assert_eq "$(words /tmp/fin-b)" "start finish start " "the finish-command ran before the daemon's restart"
slinitctl --system stop fin-b > /dev/null 2>&1
wait_for_service fin-b "STOPPED" 10
assert_eq "$(words /tmp/fin-b)" "start finish start finish " "and after its stop"

test_summary
