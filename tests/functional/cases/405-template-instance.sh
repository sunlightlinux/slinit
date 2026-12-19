#!/bin/sh
# Test: an instance of a systemd template unit (4.22).
#
# There is no file test-405@a-b.service, only test-405@.service: the
# instance is read from the template, %i, %I and %p are its own, and the
# instance its Wants= names is started too. Before 4.22 the service was
# not found.

slinitctl --system start test-405@a-b >/dev/null 2>&1
wait_for_service test-405@a-b "STARTED" 10
assert_service_state test-405@a-b "STARTED" "the instance started"
assert_eq "$(cat /run/test-405.a-b 2>/dev/null)" "a-b a/b test-405" "the specifiers are the instance's"
assert_exit_code "test -e /run/test-405.dep-a-b" 0 "the instance named in Wants= was started"
assert_exit_code "! slinitctl --system start test-405@" 0 "the template itself is no service"

# A second instance, under its systemd name, is another service.
slinitctl --system start test-405@two.service >/dev/null 2>&1
wait_for_service test-405@two "STARTED" 10
assert_service_state test-405@two "STARTED" "the second instance started"
slinitctl --system stop test-405@two >/dev/null 2>&1
wait_for_service test-405@two "STOPPED" 10
assert_service_state test-405@a-b "STARTED" "the first is still started"
slinitctl --system stop test-405@a-b >/dev/null 2>&1

test_summary
