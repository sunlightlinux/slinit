#!/bin/sh
# Test: a systemd .path unit, and a path under missing directories (4.14.0).
#
# test-376-unit.service has a test-376-unit.path beside it in
# /etc/systemd/system (from the .d/systemd fixture) with
# PathExists=/run/test-376-unit.trigger: loading the service reads the
# .path unit with it, the service stays stopped (no [Install], so it is
# manual), and creating the path starts it. Before 4.14.0 the .path
# unit was not read and nothing started the service.
#
# test-376-deep has start-on-path-exists on /run/test-376/a/b/ready,
# where /run/test-376 does not exist when it loads: slinit watches the
# nearest existing ancestor (/run) and walks down as the directories
# appear. Before, a missing parent was refused at load and the path
# never watched.

rm -f /run/test-376-unit.trigger /run/test-376-unit.ran
slinitctl --system status test-376-unit >/dev/null 2>&1
sleep 1
assert_service_state test-376-unit "STOPPED" "loading the service with its .path unit starts nothing"
assert_exit_code "test -e /run/test-376-unit.ran" 1 "the service has not run"
touch /run/test-376-unit.trigger
wait_for_service test-376-unit "STARTED" 10
assert_service_state test-376-unit "STARTED" "creating PathExists= started the service"
assert_exit_code "test -e /run/test-376-unit.ran" 0 "the service ran its ExecStart"
slinitctl --system stop test-376-unit >/dev/null 2>&1

rm -rf /run/test-376 /run/test-376-deep.ran
cat > /etc/slinit.d/test-376-deep <<'SVC'
type = process
command = /bin/sh -c "touch /run/test-376-deep.ran; exec sleep 1000"
start-on-path-exists = /run/test-376/a/b/ready
manual = yes
SVC
slinitctl --system status test-376-deep >/dev/null 2>&1
sleep 1
assert_service_state test-376-deep "STOPPED" "a path under missing directories: not started at load"
# Step by step, with pauses, so each level is a separate event: the
# watch has to move down /run -> /run/test-376 -> a -> b.
mkdir /run/test-376
sleep 0.3
mkdir /run/test-376/a
sleep 0.3
mkdir /run/test-376/a/b
sleep 0.3
assert_service_state test-376-deep "STOPPED" "the directories alone do not start it"
touch /run/test-376/a/b/ready
wait_for_service test-376-deep "STARTED" 10
assert_service_state test-376-deep "STARTED" "the path, created under new directories, started the service"
assert_exit_code "test -e /run/test-376-deep.ran" 0 "the service ran"
slinitctl --system stop test-376-deep >/dev/null 2>&1

test_summary
