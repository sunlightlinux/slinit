#!/bin/sh
# Test: bus-name / bus-policy / bus-name-scope on a system without a bus
# and without dbus-send (4.24.0). Both services parse and start, wait for
# their name and fail at the start-timeout, as Type=dbus does in systemd;
# they were STARTED at once. An empty bus-name waits for nothing.

wait_for_service "dbus-none" "STARTED" 10
assert_service_state "dbus-none" "STARTED" "an empty bus-name waits for nothing"

for svc in dbus-svc dbus-session-svc; do
    wait_for_service "$svc" "STOPPED" 30
    slinitctl --system is-failed "$svc" >/dev/null 2>&1; rc=$?
    assert_eq "$rc" "0" "$svc failed: its name never appeared"
done
assert_eq "$(pgrep -f 'wait-bus-name' | wc -l | tr -d ' ')" "0" "nothing waits for a name any more"

test_summary
