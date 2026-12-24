#!/bin/sh
# 579: a service of root's user instance is told from the system's of the
# same name in the system journal: it has _SLINIT_USER_UNIT, which
# --user-unit and a match pick; -u shows both (since 4.24.0).
D=/tmp/579; mkdir -p "$D/j" /etc/slinit.d/user
printf 'type = internal\n' > /etc/slinit.d/user/boot
printf 'type = internal\n' > /etc/slinit.d/user/zz579
printf 'type = internal\n' > /etc/slinit.d/zz579
slinit-journald --format=jsonl --dir="$D/j" --pid-file="$D/pid" --admin-socket="$D/ctl" > /dev/null 2> "$D/err" & jd=$!
n=0; while [ ! -s "$D/pid" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done

mkdir -p /run/user/0
slinitctl --system start user-manager@0 > /dev/null 2>&1
wait_for_service "user-manager@0" "STARTED" 10
n=0; while [ ! -S /run/user/0/slinitctl ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
um=$(slinitctl --system status user-manager@0 2> /dev/null | awk '/PID:/ { print $2; exit }')

slinitctl --system start zz579 > /dev/null 2>&1
slinitctl --socket-path /run/user/0/slinitctl start zz579 > /dev/null 2>&1
# The PIDs that sent the STARTED entries, sorted, on one line.
pids() { slinit-journalctl --directory "$D/j" -o export "$@" SLINIT_EVENT=STARTED 2> /dev/null | sed -n 's/^_PID=//p' | sort -n | tr '\n' ' '; }
n=0; while [ "$(pids -u zz579 | wc -w)" -lt 2 ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done

assert_eq "$(pids -u zz579)" "1 $um " "-u shows the system's and the user instance's"
assert_eq "$(pids --user-unit zz579)" "$um " "--user-unit shows the user instance's"
assert_eq "$(pids _SLINIT_USER_UNIT=zz579)" "$um " "and so does the match"

slinitctl --system stop user-manager@0 > /dev/null 2>&1
wait_for_service "user-manager@0" "STOPPED" 10
slinitctl --system stop zz579 > /dev/null 2>&1
kill "$jd"; wait "$jd" 2> /dev/null; cat "$D/err"
rm -rf "$D" /etc/slinit.d/zz579 /etc/slinit.d/user/zz579
test_summary
