#!/bin/sh
# Test: the exec-condition of a scripted or bgprocess service does not hold up
# the rest of slinit while its command runs (4.23.0): another service starts,
# slinitctl is answered, and a stop ends the command.

printf '%s\n' 'type = scripted' 'command = /bin/touch /run/t521.ran' \
	'exec-condition = echo $$ > /run/t521.s; exec sleep 600' > /etc/slinit.d/test-521s
printf '%s\n' 'type = bgprocess' 'command = /bin/touch /run/t521.ran' 'pid-file = /run/t521.pid' \
	'exec-condition = echo $$ > /run/t521.b; exec sleep 600' > /etc/slinit.d/test-521b
printf '%s\n' 'type = internal' > /etc/slinit.d/test-521other
rm -f /run/t521.*

for x in s b; do
	slinitctl --system --no-wait start test-521$x >/dev/null 2>&1
	i=0
	until [ -s /run/t521.$x ] || [ $i -ge 50 ]; do sleep 0.1; i=$((i + 1)); done
	assert_eq "$([ -s /run/t521.$x ] && echo yes)" "yes" "the exec-condition of test-521$x runs"
	t0=$(cut -d. -f1 /proc/uptime)
	slinitctl --system start test-521other >/dev/null 2>&1
	assert_service_state test-521$x "STARTING" "test-521$x waits for its exec-condition"
	assert_service_state test-521other "STARTED" "another service starts"
	slinitctl --system stop test-521other >/dev/null 2>&1
	slinitctl --system stop test-521$x >/dev/null 2>&1
	wait_for_service test-521$x STOPPED 5
	t=$(($(cut -d. -f1 /proc/uptime) - t0))
	assert_service_state test-521$x "STOPPED" "a stop ends the exec-condition"
	# The limit of an exec-condition is 10 seconds.
	assert_eq "$([ $t -le 6 ] && echo yes)" "yes" "nothing waited for it ($t s)"
	assert_eq "$(kill -0 "$(cat /run/t521.$x)" 2>/dev/null && echo alive)" "" "its command is gone"
done
assert_eq "$([ -e /run/t521.ran ] && echo ran)" "" "neither start went on"

rm -f /etc/slinit.d/test-521* /run/t521.*

test_summary
