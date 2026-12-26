#!/bin/sh
# Test: job-timeout-sec fails a start that `start --pin` asked for, and the
# pin goes with it. Before 4.25.0 the pin refused the stop: the log said that
# the start failed, and the service stayed STARTING.

slinitctl --system --no-wait start --pin never-ready >/dev/null 2>&1
for _ in $(seq 1 100); do
    [ "$(svc_state never-ready)" = STOPPED ] && break
    sleep 0.2
done
assert_eq "$(svc_state never-ready)" STOPPED "the pinned start ended"
slinitctl --system is-failed never-ready >/dev/null 2>&1
assert_eq "$?" 0 "the service is failed"

# Not pinned any more: a start and a stop work as usual.
slinitctl --system --no-wait start never-ready >/dev/null 2>&1
assert_service_state never-ready STARTING "started again"
slinitctl --system stop never-ready >/dev/null 2>&1
assert_service_state never-ready STOPPED "and stopped: no pin is left"

test_summary
