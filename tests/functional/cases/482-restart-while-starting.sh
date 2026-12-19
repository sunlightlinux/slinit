#!/bin/sh
# 482: slinitctl restart of a service that is still starting. Its command
# runs again, and a dependent that waits for it goes on waiting and comes up
# with it. Until 4.22.0 the dependent was left down.

rm -f /tmp/482-ready /tmp/482-runs
slinitctl --system --no-wait start front
n=0
while [ ! -s /tmp/482-runs ] && [ $n -lt 50 ]; do sleep 0.2; n=$((n + 1)); done
assert_service_state slow STARTING "the service is starting"
assert_service_state front STARTING "its dependent waits for it"

slinitctl --system --no-wait restart slow; rc=$?
assert_eq "$rc" "0" "restart succeeds"
n=0
while [ "$(wc -l < /tmp/482-runs)" -lt 2 ] && [ $n -lt 50 ]; do sleep 0.2; n=$((n + 1)); done
assert_eq "$(wc -l < /tmp/482-runs | tr -d ' ')" "2" "its command runs again"
assert_service_state front STARTING "its dependent still waits"

touch /tmp/482-ready
wait_for_service slow STARTED 10
wait_for_service front STARTED 10
assert_service_state slow STARTED "the service is up"
assert_service_state front STARTED "its dependent is up"
test_summary
