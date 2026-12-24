#!/bin/sh
# 598: slinit-journald on a disk that fills up. Old journal files its limits
# say to remove are removed then, not only after a rotation that worked, and
# recording goes on; where there is nothing to remove, the journal says how
# many events are missing once there is room again. Before 4.24.0 the first
# recorded nothing more and the second left a gap nobody was told of.

D=/tmp/j598
mkdir -p "$D"
mount -t tmpfs -o size=4m j598 "$D" || skip_case "cannot mount a tmpfs"
printf '%s\n' 'type = internal' > /etc/slinit.d/svc-598

has() { slinit-journalctl -D "$D" --no-pager 2>/dev/null | grep -c "$1"; }
free_kb() { df -k "$D" | awk 'END { print $4 }'; }
event() { slinitctl --system restart svc-598 > /dev/null 2>&1 || slinitctl --system start svc-598 > /dev/null 2>&1; }
# fill NAME [N]: N blocks of 4 KiB, or what is left of the disk, go to NAME.
fill() { dd if=/dev/zero of="$D/$1" bs=4k ${2:+count=$2} > /dev/null 2>&1; }

slinit-journald --dir="$D" --volatile-dir= --max-size=262144 --vacuum-keep-free=1048576 \
    --pid-file= --admin-socket= > /dev/null 2> /tmp/598.log &
jd=$!
n=0
while [ "$(has svc-598)" = 0 ] && [ "$n" -lt 100 ]; do event; sleep 0.1; n=$((n + 1)); done
[ "$(has svc-598)" != 0 ] && w=yes || w=no
assert_eq "$w" "yes" "the daemon records"

# 1. Full of old journal files, which --vacuum-keep-free covers: the oldest
# go. The last 1 MiB of them would stay.
i=1
while [ "$(free_kb)" != 0 ] && [ "$i" -lt 20 ]; do
    fill "2020-01-01.$i.journal" 128
    touch -d "2020-01-01 00:00:$(printf %02d "$i")" "$D/2020-01-01.$i.journal"
    i=$((i + 1))
done
assert_eq "$(free_kb)" "0" "the disk is full"
n=0
while [ -e "$D/2020-01-01.1.journal" ] && [ "$n" -lt 200 ]; do event; n=$((n + 1)); done
[ -e "$D/2020-01-01.1.journal" ] && w=there || w=removed
assert_eq "$w" "removed" "the oldest file made room"
before=$(has svc-598)
event; sleep 1
[ "$(has svc-598)" -gt "$before" ] && w=yes || w=no
assert_eq "$w" "yes" "the daemon goes on recording"

# 2. Full of something else.
fill other
n=0
while ! grep -q 'cannot store events' /tmp/598.log && [ "$n" -lt 200 ]; do event; n=$((n + 1)); done
assert_contains "$(cat /tmp/598.log)" "cannot store events" "the daemon says that it cannot"
rm -f "$D/other"
n=0
while [ "$(has 'events may not have been stored')" = 0 ] && [ "$n" -lt 50 ]; do event; sleep 0.2; n=$((n + 1)); done
[ "$(has 'events may not have been stored')" != 0 ] && w=yes || w=no
assert_eq "$w" "yes" "the journal tells of the gap"

kill "$jd"; wait "$jd" 2>/dev/null
cat /tmp/598.log
umount "$D"
rm -f /etc/slinit.d/svc-598
test_summary
