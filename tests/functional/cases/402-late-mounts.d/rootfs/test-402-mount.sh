#!/bin/sh
# The directories are there first, and the services loaded, so that the path
# watch has gone down to /srv402 when the file system is mounted over it.
# Not by the boot service: it would wait for good for a manual one.
mkdir -p /srv402 /var/lib/slinit/cron
for s in test-402-path test-402-missed test-402-new; do
    n=0
    until slinitctl --system status "$s" > /dev/null 2>&1; do
        n=$((n + 1)); [ "$n" -lt 50 ] || exit 1
        sleep 0.1
    done
done
sleep 1
mount -t tmpfs none /srv402 || exit 1
mkdir /srv402/spool
touch /srv402/spool/flag
mount -t tmpfs none /var/lib/slinit/cron || exit 1
mkdir /var/lib/slinit/cron/calendar
echo 2020-01-01T03:00:00Z > /var/lib/slinit/cron/calendar/test-402-missed
