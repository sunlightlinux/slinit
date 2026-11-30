#!/bin/sh
# 368-job-running-timeout: job-running-timeout-sec, systemd's
# JobRunningTimeoutSec= (since 4.8.0), counts from when the start runs,
# its dependency up, where job-timeout-sec counts from the request. Both
# services wait 3s for a dependency and then never finish starting:
# jr-queued (job-timeout-sec = 1) fails while it still waits, jr-svc
# (job-running-timeout-sec = 1) only once its dependency is up.

state_of() {
    slinitctl --system status "$1" 2>/dev/null | awk '/State:/ { print $2; exit }'
}

slinitctl --system --no-wait start jr-svc > /dev/null 2>&1
slinitctl --system --no-wait start jr-queued > /dev/null 2>&1
sleep 2
assert_eq "$(state_of jr-svc)" "STARTING" "jr-svc still starts while its dependency does (the running timeout has not begun)"
case "$(state_of jr-queued)" in
    STOPPED|FAILED) assert_eq "stopped" "stopped" "jr-queued failed while it waited (job-timeout-sec counts from the request)" ;;
    *) assert_eq "$(state_of jr-queued)" "STOPPED" "jr-queued failed while it waited (job-timeout-sec counts from the request)" ;;
esac
sleep 4
case "$(state_of jr-svc)" in
    STOPPED|FAILED) assert_eq "stopped" "stopped" "jr-svc failed a second after its dependency came up" ;;
    *) assert_eq "$(state_of jr-svc)" "STOPPED" "jr-svc failed a second after its dependency came up" ;;
esac

for s in jr-svc jr-queued jr-dep jr-dep2; do
    slinitctl --system stop "$s" > /dev/null 2>&1
done
test_summary
