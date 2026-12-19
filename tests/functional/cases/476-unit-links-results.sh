#!/bin/sh
# 476: systemd units whose links, sockets and ends slinit used to misread or
# to pass over without a word:
#  - al476@3.service -> yu476@3.service, an instance only its template
#    describes, is that instance and not one of al476@.service;
#  - a link in NAME.service.wants/, and the socket of a Type=oneshot
#    service, are warned about; a missing EnvironmentFile=-PATH is not;
#  - slinit-check looks at the command of a unit;
#  - OOMPolicy=kill ends the run with the result oom-kill, whether the
#    kernel took a child (oom476) or the main process (oommain476);
#  - list-timers shows the start that waits for its randomized delay.
prop() { timeout 10 slinitctl --system show -P "$2" "$1" 2>/dev/null; }
log=/run/slinit/catch-all.log

# Made here and not kept in the .d directory: its target is no file, and
# GitHub cannot unpack a repository with such a link for a workflow that uses
# an action of it.
ln -s yu476@3.service /etc/systemd/system/al476@3.service

assert_exit_code "timeout 20 slinitctl --system start al476@3" 0 "the linked instance starts"
m=$(prop yu476@3 MainPID)
assert_contains "$(tr '\0' ' ' < "/proc/${m:-0}/cmdline" 2>/dev/null)" "sleep 4761" "and is the instance the link names"
assert_eq "$(prop al476@3 MainPID)" "$m" "under both names"

assert_exit_code "timeout 20 slinitctl --system start wants476 once476" 0 "the two warned about start"
assert_contains "$(cat $log)" "waits-for: other476" "the link in .wants is warned about"
assert_contains "$(cat $log)" "once476.socket are not opened" "so are the sockets of a oneshot"
assert_not_contains "$(cat $log)" "none476" "an optional file that is missing is not logged"

assert_contains "$(slinit-check noexe476 2>&1)" "/opt/missing476" "slinit-check looks at a unit's command"

if [ -e /sys/fs/cgroup/cgroup.controllers ]; then
    for s in oom476 oommain476; do
        assert_exit_code "timeout 20 slinitctl --system start $s" 0 "$s, that is to run out of memory, starts"
        n=0
        while [ ! -s /run/$s ] && [ "$n" -lt 200 ]; do sleep 0.1; n=$((n + 1)); done
        assert_eq "$(cat /run/$s 2>/dev/null)" "oom-kill" "the result of $s is oom-kill"
    done
fi

# The time named, 00:10, goes by with the clock; the start is up to 22 hours
# later. Until it is made, NEXT is today's: a step over it would run it.
date -s "$(date +%Y-%m-%d) 00:09:58" > /dev/null
timeout 10 slinitctl --system load late476 > /dev/null 2>&1 || timeout 10 slinitctl --system status late476 > /dev/null 2>&1
today=$(date +%Y-%m-%d)
assert_contains "$(slinitctl --system list-timers late476)" "$today 00:10:00" "before the time named it is the next"
n=0
while [ -z "$(prop late476 OnCalendarPendingTimestamp)" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
assert_contains "$(slinitctl --system list-timers late476)" " $today " "after it, the delayed start is"
test_summary
