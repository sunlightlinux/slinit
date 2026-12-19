#!/bin/sh
# 371-private-pids: private-pids (systemd's PrivatePIDs=, since 4.10.0).
# pp-on is PID 1 of its own PID namespace and its /proc lists only that
# namespace's processes, while the host's /proc is untouched. pp-tun adds
# protect-kernel-tunables, which must act on the service's /proc: its
# /proc/sys is read-only. A bgprocess with it is refused at load.

base=$(awk '$5 == "/proc"' /proc/self/mountinfo | wc -l)
slinitctl --system start pp-on > /dev/null 2>&1
wait_for_service pp-on STARTED 10
n=0
while [ ! -s /run/371/count ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /run/371/self 2>/dev/null)" "1" "the service is PID 1 of its namespace"
c=$(cat /run/371/count 2>/dev/null)
assert_eq "$([ -n "$c" ] && [ "$c" -le 3 ] && echo few || echo "$c")" "few" "its /proc lists only the namespace's processes"
h=$(ls /proc | grep -c '^[0-9]')
assert_eq "$([ "$h" -gt 10 ] && echo many || echo "$h")" "many" "the host's /proc still lists every process"
assert_eq "$(awk '$5 == "/proc"' /proc/self/mountinfo | wc -l)" "$base" "no /proc was mounted on the host"

slinitctl --system reload-signal pp-on > /dev/null 2>&1
r=$(cat /run/371/reload 2>/dev/null)
assert_eq "$(echo "$r" | awk '{ print $1 }')" "found" "a reload-command finds \$MAINPID: it runs in the host's PID namespace"
assert_eq "$(echo "$r" | awk '$2 == 1 { print "pid1" }')" "" "and is not PID 1 of a namespace of its own"

slinitctl --system start pp-tun > /dev/null 2>&1
wait_for_service pp-tun STARTED 10
n=0
while [ ! -s /run/371/tcount ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /run/371/tun 2>/dev/null)" "read-only" "protect-kernel-tunables applies to the service's /proc"
c=$(cat /run/371/tcount 2>/dev/null)
assert_eq "$([ -n "$c" ] && [ "$c" -le 3 ] && echo few || echo "$c")" "few" "and that /proc is the namespace's"
assert_eq "$(cat /proc/sys/kernel/domainname)" "$(cat /proc/sys/kernel/domainname | grep -v '^371$')" "the host's domainname was not changed"

slinitctl --system start pp-once > /dev/null 2>&1
wait_for_service pp-once STARTED 10
assert_eq "$(cat /run/371/once 2>/dev/null)" "1" "so does the start command of a scripted service"

out=$(slinitctl --system start pp-bg 2>&1)
assert_eq "$(echo "$out" | grep -c 'could not be loaded')" "1" "a bgprocess with private-pids is refused"
assert_eq "$(slinit-check -d /etc/slinit.d pp-bg 2>&1 | grep -c 'private-pids is not supported for type = bgprocess')" "1" "and slinit-check says why"

slinitctl --system stop pp-on > /dev/null 2>&1
slinitctl --system stop pp-tun > /dev/null 2>&1
test_summary
