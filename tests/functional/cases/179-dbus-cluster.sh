#!/bin/sh
# Test: bus-name / bus-policy / bus-name-scope on a system with nothing of
# D-Bus. The services parse and are STARTED at once: no bus can come. One
# that has a bus address waits for it and fails at its start-timeout, as
# Type=dbus does in systemd (4.24.0); it was STARTED too.

for svc in dbus-none dbus-svc dbus-session-svc; do
    wait_for_service "$svc" "STARTED" 10
    assert_service_state "$svc" "STARTED" "$svc starts on a system without D-Bus"
done

wait_for_service "dbus-addr-svc" "STOPPED" 30
slinitctl --system is-failed dbus-addr-svc >/dev/null 2>&1; rc=$?
assert_eq "$rc" "0" "dbus-addr-svc failed: its bus never came"
assert_eq "$(pgrep -f 'wait-bus-name' | wc -l | tr -d ' ')" "0" "nothing waits for a name any more"

test_summary
