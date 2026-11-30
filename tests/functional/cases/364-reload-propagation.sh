#!/bin/sh
# 364-reload-propagation: propagates-reload-to / reload-propagated-from,
# systemd's PropagatesReloadTo= / ReloadPropagatedFrom= (since 4.7.0).
# reload-signal of rp-a reloads rp-a, rp-b (rp-a names it) and rp-c
# (it names rp-a); rp-d names rp-a too but is stopped, and a reload does
# not start it (systemd's try-reload). A reload of rp-b reaches nothing:
# propagation goes one way.

mkdir -p /run/364
: > /run/364/hits
for s in rp-a rp-b rp-c; do
    slinitctl --system start "$s" > /dev/null 2>&1
    wait_for_service "$s" "STARTED" 5
done

slinitctl --system reload-signal rp-a > /dev/null 2>&1
# busybox sh runs a trap once the running sleep returns (up to 1s).
n=0
while [ "$(wc -l < /run/364/hits)" -lt 3 ] && [ "$n" -lt 40 ]; do
    sleep 0.1; n=$((n + 1))
done
sleep 1.5
assert_eq "$(sort /run/364/hits | tr '\n' ' ')" "a b c " "rp-a's reload reached rp-b and rp-c, once each"
assert_service_state "rp-d" "STOPPED" "the stopped rp-d was not started by the reload"

: > /run/364/hits
slinitctl --system reload-signal rp-b > /dev/null 2>&1
sleep 2.5
assert_eq "$(sort /run/364/hits | tr '\n' ' ')" "b " "rp-b's reload went nowhere else"

test_summary
