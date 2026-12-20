#!/bin/sh
# Test: a running service reloaded with a run-as that does not resolve is not
# launched again by smooth recovery (4.23.0): its run ends as failed. Once the
# user resolves, a start runs the process as that user.

svc() {
	printf '%s\n' 'type = process' 'command = /bin/sleep 600' \
		'smooth-recovery = yes' 'restart = no' "$@" > /etc/slinit.d/test-533
}
pid() { slinitctl --system status test-533 2>/dev/null | awk '/PID:/ { print $2; exit }'; }

svc
slinitctl --system start test-533 >/dev/null 2>&1
wait_for_service test-533 STARTED 5
first=$(pid)
svc 'run-as = t533none'
slinitctl --system reload test-533 >/dev/null 2>&1
assert_eq "$(pid)" "$first" "the reload leaves the process alone"
kill -9 "$first"
wait_for_service test-533 STOPPED 10
assert_service_state test-533 "STOPPED" "no new process without its user"

svc 'run-as = 1:1'
slinitctl --system reload test-533 >/dev/null 2>&1
slinitctl --system start test-533 >/dev/null 2>&1
wait_for_service test-533 STARTED 5
assert_eq "$(awk '/^Uid:/ { print $2 }' "/proc/$(pid)/status")" "1" "the start runs as the user"

slinitctl --system stop test-533 >/dev/null 2>&1
rm -f /etc/slinit.d/test-533

test_summary
