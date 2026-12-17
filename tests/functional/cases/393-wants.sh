#!/bin/sh
# 393-wants: wants:, systemd's Wants= without After= (since 4.21.0).
# wnt-a starts wnt-b beside itself, and wnt-c after itself (before: on
# the same service); what it started stops with it. The failure of a
# wanted service is nothing to the one that wants it, and two services
# that want each other are refused. A systemd unit with Wants= and
# Before= on one service starts first; it used to start second, with the
# Before= dropped.

rm -f /tmp/wnt-native /tmp/wnt-units

slinitctl --system start wnt-a > /dev/null 2>&1
wait_for_service wnt-c "STARTED" 10
assert_eq "$(tr '\n' ' ' < /tmp/wnt-native)" "b a c " "wnt-b started beside wnt-a, wnt-c after it"
assert_service_state "wnt-a" "STARTED" "wnt-a is up"
slinitctl --system stop wnt-a > /dev/null 2>&1
wait_for_service wnt-c "STOPPED" 10
assert_service_state "wnt-b" "STOPPED" "wnt-b, wanted by nothing else, stopped with wnt-a"
assert_service_state "wnt-c" "STOPPED" "wnt-c, ordered after wnt-a, stopped with it"

slinitctl --system start wnt-f > /dev/null 2>&1
wait_for_service wnt-f "STARTED" 5
sleep 1
assert_service_state "wnt-bad" "STOPPED" "wnt-bad failed"
assert_service_state "wnt-f" "STARTED" "its failure did not reach wnt-f, which wants it"

out=$(slinitctl --system start wnt-l1 2>&1); rc=$?
assert_eq "$([ "$rc" != 0 ] && echo refused)" "refused" "two services that want each other are refused ($out)"

slinitctl --system start test-393u > /dev/null 2>&1
wait_for_service test-393v "STARTED" 10
assert_eq "$(tr '\n' ' ' < /tmp/wnt-units)" "u v " "a unit's Wants= with Before= started the wanted one second"

# A unit fails: what it wants and comes before starts all the same.
slinitctl --system start test-393x > /dev/null 2>&1
wait_for_service test-393y "STARTED" 10
assert_service_state "test-393x" "STOPPED" "the unit that wants it failed"
slinitctl --system stop test-393y > /dev/null 2>&1
wait_for_service test-393y "STOPPED" 5
assert_service_state "test-393y" "STOPPED" "a stop ends the wanted one: nothing holds it"

for s in wnt-f test-393u; do
    slinitctl --system stop "$s" > /dev/null 2>&1
done

test_summary
