#!/bin/sh
# 552: root's user instance does not read the kernel's messages. It did until
# 4.23.1, and sent them to the system journal, where each start of it added
# them all again.
D=/tmp/552; mkdir -p "$D/j" /etc/slinit.d/user
printf 'type = internal\n' > /etc/slinit.d/user/boot
slinit-journald --format=jsonl --dir="$D/j" --pid-file="$D/pid" --admin-socket="$D/ctl" > /dev/null 2> "$D/err" & jd=$!
n=0; while [ ! -s "$D/pid" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done

count() { cat "$D"/j/*.jsonl 2> /dev/null | grep -c "\"msg\":\"$1"; }
wait_msg() { n=0; while [ "$(count "$1")" = 0 ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done; }
echo "first-552" > /dev/kmsg
wait_msg first-552
assert_eq "$(count first-552)" 1 "a kernel message is in the journal"

mkdir -p /run/user/0
slinitctl --system start user-manager@0 > /dev/null 2>&1
wait_for_service "user-manager@0" "STARTED" 10
n=0; while [ ! -S /run/user/0/slinitctl ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$([ -S /run/user/0/slinitctl ] && echo yes)" yes "its control socket is there"
um=$(slinitctl --system status user-manager@0 2> /dev/null | awk '/PID:/ { print $2; exit }')
assert_eq "$(tr '\0' ' ' < "/proc/$um/cmdline" 2> /dev/null)" "/sbin/slinit --user " "root's user instance runs"

# The device is opened before the control socket is there.
reads() { ls -l "/proc/$1/fd" 2> /dev/null | grep -c '/dev/kmsg$'; }
assert_eq "$(reads 1)" 1 "PID 1 reads the kernel's messages"
assert_eq "$(reads "$um")" 0 "the user instance does not"

echo "second-552" > /dev/kmsg
wait_msg second-552
assert_eq "$(count second-552)" 1 "a later message is there once"
assert_eq "$(count first-552)" 1 "and the first was not added again"

slinitctl --system stop user-manager@0 > /dev/null 2>&1
wait_for_service "user-manager@0" "STOPPED" 10
kill "$jd"; wait "$jd" 2> /dev/null; cat "$D/err"
rm -rf "$D"
test_summary
