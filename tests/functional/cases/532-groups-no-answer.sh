#!/bin/sh
# Test: supplementary-groups and a group database that does not answer
# (4.23.0). A FIFO for /etc/group, which nobody writes to, stands for the
# server that is gone: the load leaves the groups to the start, which waits for
# them while another service starts, and a stop ends the wait. With the
# database back the process has its groups.

cp -p /etc/group /run/t532.group
echo 't532a:x:4532:' >> /run/t532.group
mount --bind /run/t532.group /etc/group || skip_case "no bind mount"
mkfifo /run/t532.fifo || skip_case "no mkfifo"
printf '%s\n' 'type = process' 'command = /bin/sleep 600' 'run-as = 1:1' \
	'supplementary-groups = t532a 4533' > /etc/slinit.d/test-532
printf '%s\n' 'type = internal' > /etc/slinit.d/test-532other

mount --bind /run/t532.fifo /etc/group
slinitctl --system --no-wait start test-532 >/dev/null 2>&1
slinitctl --system start test-532other >/dev/null 2>&1
assert_service_state test-532 "STARTING" "the start waits for the groups"
assert_service_state test-532other "STARTED" "another service starts"
slinitctl --system stop test-532 >/dev/null 2>&1
wait_for_service test-532 STOPPED 5
assert_service_state test-532 "STOPPED" "a stop ends the wait"

# A reader that waits keeps the mount busy. Both ends are opened, so that this
# does not wait itself: the readers get their EOF.
i=0
until umount /etc/group 2>/dev/null || [ $i -ge 50 ]; do
	: <> /run/t532.fifo
	sleep 0.1
	i=$((i + 1))
done
assert_eq "$([ -p /etc/group ] && echo fifo)" "" "the database is back"
slinitctl --system start test-532 >/dev/null 2>&1
wait_for_service test-532 STARTED 10
assert_service_state test-532 "STARTED" "the database is back: the service starts"
pid=$(slinitctl --system status test-532 2>/dev/null | awk '/PID:/ { print $2; exit }')
assert_eq "$(awk '/^Groups:/ { print $2, $3 }' "/proc/$pid/status")" "4532 4533" "with its groups"

slinitctl --system stop test-532 >/dev/null 2>&1
slinitctl --system stop test-532other >/dev/null 2>&1
umount /etc/group
rm -f /etc/slinit.d/test-532* /run/t532.*

test_summary
