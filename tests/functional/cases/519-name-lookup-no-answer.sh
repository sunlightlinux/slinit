#!/bin/sh
# Test: a start that has to look a user up, and gets no answer, does not hold
# up the rest of slinit (4.23.0). A FIFO for /etc/passwd, which nobody writes
# to, stands for the server that is gone: until then no other service started
# or stopped and slinitctl got no answer.

printf '%s\n' 'type = process' 'command = /bin/sleep 600' \
	'run-as = t519late' > /etc/slinit.d/test-519runas
printf '%s\n' 'type = scripted' 'command = /bin/true' \
	'condition-user = t519cond' > /etc/slinit.d/test-519cond
printf '%s\n' 'type = internal' > /etc/slinit.d/test-519other
# Loaded while the database answers: there is no such user, so far.
slinitctl --system start test-519runas >/dev/null 2>&1
wait_for_service test-519runas STOPPED 5
assert_service_state test-519runas "STOPPED" "no user, no start"

cp -p /etc/passwd /run/t519.passwd
mkfifo /run/t519.fifo || skip_case "no mkfifo"
mount --bind /run/t519.fifo /etc/passwd || skip_case "no bind mount"

slinitctl --system --no-wait start test-519runas >/dev/null 2>&1
slinitctl --system --no-wait start test-519cond >/dev/null 2>&1
t0=$(cut -d. -f1 /proc/uptime)
slinitctl --system start test-519other >/dev/null 2>&1
t=$(($(cut -d. -f1 /proc/uptime) - t0))
echo "INFO: another service started in $t s"
assert_service_state test-519runas "STARTING" "run-as waits for its user"
assert_service_state test-519cond "STARTING" "so does condition-user"
assert_service_state test-519other "STARTED" "another service starts"
assert_eq "$([ $t -le 3 ] && echo yes)" "yes" "it does not wait for the look-up"
for s in test-519runas test-519cond; do
	slinitctl --system stop $s >/dev/null 2>&1
	wait_for_service $s STOPPED 5
	assert_service_state $s "STOPPED" "a stop ends the wait of $s"
done

# A reader that waits keeps the mount busy. Both ends are opened, so that this
# does not wait itself: the readers get their EOF.
i=0
until umount /etc/passwd 2>/dev/null || [ $i -ge 50 ]; do
	: <> /run/t519.fifo
	sleep 0.1
	i=$((i + 1))
done
assert_eq "$([ -p /etc/passwd ] && echo fifo)" "" "the database is back"
slinitctl --system stop test-519other >/dev/null 2>&1
rm -f /etc/slinit.d/test-519* /run/t519.*

test_summary
