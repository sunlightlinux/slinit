#!/bin/sh
# Test: bus-name on a real system bus (4.24.0). A service is STARTED when
# its name appears on the bus and not before, what depends on it waits as
# long, a bus that comes later is waited for, and a name that never
# appears fails the start at the start-timeout.

echo "messagebus:x:81:81:messagebus:/:/bin/sh" >> /etc/passwd
echo "messagebus:x:81:" >> /etc/group
echo 0123456789abcdef0123456789abcdef > /etc/machine-id

slinitctl --system --no-wait start after
slinitctl --system --no-wait start wrong
sleep 2
assert_service_state "hostnamed" "STARTING" "no bus yet: the service waits"
assert_service_state "after" "STARTING" "and so does what depends on it"
assert_eq "$(pgrep -f 'wait-bus-name org.freedesktop.hostname1' | wc -l | tr -d ' ')" "1" "one process waits for the name"

slinitctl --system --no-wait start dbus
wait_for_service "dbus" "STARTED" 20
sleep 1
assert_service_state "hostnamed" "STARTING" "the bus is up, the name is not"
touch /run/go
wait_for_service "hostnamed" "STARTED" 20
assert_service_state "hostnamed" "STARTED" "the name is on the bus"
wait_for_service "after" "STARTED" 10
assert_service_state "after" "STARTED" "and what depends on it follows"

wait_for_service "wrong" "STOPPED" 60
slinitctl --system is-failed wrong >/dev/null 2>&1; rc=$?
assert_eq "$rc" "0" "a name that never appears fails the start"

test_summary
