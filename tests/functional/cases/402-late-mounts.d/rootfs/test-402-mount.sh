#!/bin/sh
# The directories are there first, so that the path watch has gone down to
# /srv402 when the file system is mounted over it.
mkdir -p /srv402 /var/lib/slinit/cron
sleep 1
mount -t tmpfs none /srv402 || exit 1
mkdir /srv402/spool
touch /srv402/spool/flag
mount -t tmpfs none /var/lib/slinit/cron || exit 1
mkdir /var/lib/slinit/cron/calendar
echo 2020-01-01T03:00:00Z > /var/lib/slinit/cron/calendar/test-402-missed
