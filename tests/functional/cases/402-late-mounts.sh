#!/bin/sh
# 402: file systems the boot mounts after the services are loaded. A path
# on one of them was watched under the mount, where nothing happens, and
# the record of a persistent timer on one was not there when it was looked
# for, so no missed time was caught up (until 4.21.1). Both are looked at
# again once the boot is over; a timer with no record then gets one.

_w=0
while [ "$_w" -lt 40 ] && [ ! -e /var/lib/slinit/cron/calendar/test-402-new ]; do
    sleep 0.25
    _w=$((_w + 1))
done
wait_for_service test-402-path "STARTED" 10
assert_service_state test-402-path "STARTED" "a path on a file system mounted during the boot is found"
wait_for_service test-402-missed "STARTED" 10
assert_service_state test-402-missed "STARTED" "a time missed since a record mounted during the boot is caught up"
assert_exit_code "test -s /var/lib/slinit/cron/calendar/test-402-new" 0 "a persistent timer that has never run has a record"
assert_service_state test-402-new "STOPPED" "and was not started for it"

test_summary
