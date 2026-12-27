#!/bin/sh
# Test: mount units in a .service's After=, Requires= and Wants= (4.25.0).
#
# The names were dropped with a note, and the service started without the
# mount. One of /etc is started and waited for now; a package's is waited
# for where something else starts it, and not started for the service.

mnt() { awk -v t="$1" '$2 == t' /proc/mounts; }
U=/etc/systemd/system V=/usr/lib/systemd/system
mkdir -p $U $V /srv/t671 /srv/t671pkg
echo live > /srv/t671pkg/live
printf '[Mount]\nWhat=tmpfs\nType=tmpfs\n' > $U/srv-t671.mount
printf '[Mount]\nWhat=tmpfs\nType=tmpfs\n' > $V/srv-t671pkg.mount
ONCE='[Service]\nType=oneshot\nRemainAfterExit=yes\n'
printf "[Unit]\nRequires=srv-t671.mount\nAfter=srv-t671.mount\n${ONCE}ExecStart=/bin/touch /srv/t671/f\n" > $U/test-671.service
printf "[Unit]\nRequires=srv-t671pkg.mount\nAfter=srv-t671pkg.mount\n${ONCE}ExecStart=/bin/touch /srv/t671pkg/f\n" > $U/test-671pkg.service
printf "[Unit]\nRequires=srv-t671none.mount -.mount\nAfter=srv-t671none.mount -.mount\n${ONCE}ExecStart=/bin/true\n" > $U/test-671none.service

timeout 20 slinitctl --system start test-671 2>&1
assert_service_state test-671 STARTED "the service that requires a mount unit started"
assert_service_state srv-t671.mount STARTED "and the mount unit for it"
assert_contains "$(mnt /srv/t671)" "tmpfs" "the filesystem is mounted"
assert_exit_code "test -e /srv/t671/f" 0 "and the service wrote on it"
timeout 20 slinitctl --system stop test-671 2>&1
wait_for_service test-671 STOPPED 10
assert_contains "$(mnt /srv/t671)" "tmpfs" "the mount stays when the service stops"
timeout 20 slinitctl --system stop srv-t671.mount 2>&1
wait_for_service srv-t671.mount STOPPED 10
assert_exit_code "test -e /srv/t671/f" 1 "nothing was written under it"

timeout 20 slinitctl --system start test-671pkg 2>&1
assert_service_state test-671pkg STARTED "a service that requires a package's mount unit started"
assert_eq "$(mnt /srv/t671pkg)" "" "without mounting it"
assert_eq "$(cat /srv/t671pkg/live)" "live" "what is in the directory is still seen"
timeout 20 slinitctl --system stop test-671pkg 2>&1
wait_for_service test-671pkg STOPPED 10
rm -f /srv/t671pkg/f
printf 'type = internal\nwaits-for: test-671pkg\nwaits-for: srv-t671pkg.mount\n' > /etc/slinit.d/test-671both
timeout 20 slinitctl --system start test-671both 2>&1
assert_service_state test-671both STARTED "something else starts the mount and the service"
assert_exit_code "test -e /srv/t671pkg/f" 0 "the service ran"
timeout 20 slinitctl --system stop test-671both 2>&1
timeout 20 slinitctl --system stop srv-t671pkg.mount 2>&1
wait_for_service srv-t671pkg.mount STOPPED 10
assert_exit_code "test -e /srv/t671pkg/f" 1 "after the mount, not before it"

timeout 20 slinitctl --system start test-671none 2>&1
assert_service_state test-671none STARTED "names no unit loads for keep no service from starting"

rm -f $U/srv-t671.mount $V/srv-t671pkg.mount $U/test-671*.service /etc/slinit.d/test-671both
test_summary
