#!/bin/sh
# Test: a mount has the conditions of a skipped start-on-mount service
# checked again (4.23.0). It was left STARTED, with nothing running, at
# every later mount until it was stopped by hand.

mkdir -p /mnt/t517
rm -f /run/t517.gate
printf '%s\n' 'type = process' 'command = /bin/sleep 600' 'manual = yes' \
	'start-on-mount = /mnt/t517' 'condition-path-exists = /run/t517.gate' > /etc/slinit.d/test-517
slinitctl --system status test-517 >/dev/null 2>&1

skipped() { slinitctl --system show test-517 2>/dev/null | grep -qx 'StartSkipped=yes'; }
pid() { slinitctl --system status test-517 2>/dev/null | awk '/PID:/ { print $2; exit }'; }

assert_service_state test-517 "STOPPED" "loading the service starts nothing"
mount -t tmpfs none /mnt/t517
i=0
until skipped || [ $i -ge 100 ]; do sleep 0.1; i=$((i + 1)); done
assert_eq "$(skipped && echo yes)" "yes" "the first mount: its condition skipped the start"

touch /run/t517.gate
umount /mnt/t517
# The watcher reads the mount table once a second at least: it has to see
# the path unmounted for the next mount to be one.
sleep 2
mount -t tmpfs none /mnt/t517
i=0
until [ -n "$(pid)" ] || [ $i -ge 100 ]; do sleep 0.1; i=$((i + 1)); done
assert_eq "$([ -n "$(pid)" ] && echo yes)" "yes" "the next mount: the condition holds, and the service runs"

slinitctl --system stop test-517 >/dev/null 2>&1
umount /mnt/t517
rm -f /etc/slinit.d/test-517 /run/t517.gate

test_summary
