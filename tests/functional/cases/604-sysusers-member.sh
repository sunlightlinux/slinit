#!/bin/sh
# 604-sysusers-member: an m line for a user who is in the group already runs
# no gpasswd (since 4.24.0; before, it did at every boot, and failed on a
# read-only /etc). There is no gpasswd in this VM: running it fails the line.

T=/tmp/604
mkdir -p "$T/etc" "$T/conf"
printf 'root:x:0:0::/root:/bin/sh\nmpd:x:45:45::/:/bin/false\n' > "$T/etc/passwd"
printf 'root:x:0:\nmpd:x:45:\naudio:x:63:alice,mpd\nvideo:x:64:mp\n' > "$T/etc/group"

echo "m mpd audio" > "$T/conf/m.conf"
# The user and the group are there as well: nothing is left to be made.
echo "u mpd 45
g audio 63" > "$T/conf/a.conf"
out=$(slinit-sysusers --root="$T" --dirs="$T/conf" 2>&1); rc=$?
assert_eq "$rc" "0" "a membership that is there is left alone"
assert_not_contains "$out" "gpasswd" "without gpasswd"

echo "m mpd video" > "$T/conf/m.conf"
echo "g video 64" >> "$T/conf/a.conf"
out=$(slinit-sysusers --root="$T" --dirs="$T/conf" 2>&1); rc=$?
assert_eq "$rc" "1" "one that is not there is asked of gpasswd"
assert_contains "$out" "gpasswd" "which is missing here"

test_summary
