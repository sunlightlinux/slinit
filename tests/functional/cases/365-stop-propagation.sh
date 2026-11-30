#!/bin/sh
# 365-stop-propagation: propagates-stop-to / stop-propagated-from,
# systemd's PropagatesStopTo= / StopPropagatedFrom= (since 4.7.0).
# A stop of sp-x stops sp-y (it names it) and sp-z (it names sp-x); a
# stop of sp-y leaves sp-x up (one way). A crash of sp-c, which restarts
# on its own, stops sp-d for good; a crash of sp-e, restart-mode =
# direct, leaves sp-f up.

svc_pid() {
    slinitctl --system status "$1" 2>/dev/null | awk '/PID:/ { print $2; exit }'
}

start_all() {
    for s in "$@"; do
        slinitctl --system start "$s" > /dev/null 2>&1
        wait_for_service "$s" "STARTED" 5
    done
}

start_all sp-y sp-z sp-x
slinitctl --system stop sp-x > /dev/null 2>&1
wait_for_service sp-y "STOPPED" 5
wait_for_service sp-z "STOPPED" 5
assert_service_state "sp-y" "STOPPED" "sp-x's stop reached sp-y, which it names"
assert_service_state "sp-z" "STOPPED" "sp-x's stop reached sp-z, which names it"

start_all sp-y sp-z sp-x
slinitctl --system stop sp-y > /dev/null 2>&1
slinitctl --system stop sp-z > /dev/null 2>&1
wait_for_service sp-y "STOPPED" 5
sleep 1
assert_service_state "sp-x" "STARTED" "a stop of sp-y or sp-z did not reach sp-x"
slinitctl --system stop sp-x > /dev/null 2>&1

start_all sp-d sp-c sp-f sp-e
c_pid=$(svc_pid sp-c)
e_pid=$(svc_pid sp-e)
kill -9 "$c_pid" "$e_pid"
n=0
while [ "$n" -lt 50 ]; do
    c2=$(svc_pid sp-c); e2=$(svc_pid sp-e)
    [ -n "$c2" ] && [ "$c2" != "$c_pid" ] && [ -n "$e2" ] && [ "$e2" != "$e_pid" ] && break
    sleep 0.1; n=$((n + 1))
done
sleep 1
assert_service_state "sp-c" "STARTED" "sp-c came back after its crash"
assert_service_state "sp-d" "STOPPED" "sp-c's crash stopped sp-d, and its restart did not bring it back"
assert_service_state "sp-e" "STARTED" "sp-e came back after its crash"
assert_service_state "sp-f" "STARTED" "sp-e's direct restart left sp-f up"

for s in sp-c sp-e sp-f; do
    slinitctl --system stop "$s" > /dev/null 2>&1
done

test_summary
