#!/bin/sh
# 401: a real soft reboot: PID 1 executes itself on the same kernel, and
# this script runs a second time. What slinit logged after slinit-journald
# had stopped was only in PID 1's memory and was lost at the exec (4.21.1).

D=/401
state_of() { slinitctl --system status "$1" 2>/dev/null | awk '/State:/ {print $2; exit}'; }

if [ -e $D/first ]; then
    assert_eq "$(cat /proc/sys/kernel/random/boot_id)" "$(cat $D/bootid)" "the kernel did not restart"
    # A second run of this script by the same PID 1 is no soft reboot.
    assert_contains "$(tr '\0' ' ' < /proc/1/cmdline)" "restore-from-snapshot" "PID 1 was executed again"
    assert_eq "$(ps -o args | grep -c '^sleep 40100')" "0" "no process from before is left"
    wait_for_service hand-401 STARTED 10
    assert_eq "$(state_of hand-401)" "STARTED" "the service started by hand is up again"
    assert_eq "$(state_of late-401)" "STOPPED" "the one that was stopped is not"
    out=$(slinit-journalctl -D $D/j --no-pager 2>&1)
    assert_contains "$out" "late-401" "what was logged after slinit-journald stopped is in the journal"
    test_summary
    return $?
fi

mkdir -p $D/j
cat /proc/sys/kernel/random/boot_id > $D/bootid
for s in hand-401 late-401; do
    printf 'type = process\ncommand = /bin/sleep 40101\n' > /etc/slinit.d/$s
done
slinitctl --system start hand-401 > /dev/null 2>&1
slinit-journald --dir=$D/j --pid-file=$D/pid > /dev/null 2> $D/err &
n=0
while [ "$(slinit-journalctl -D $D/j --no-pager 2>/dev/null | wc -l)" = 0 ] && [ $n -lt 50 ]; do
    sleep 0.2; n=$((n + 1))
done
kill "$(cat $D/pid)"; wait
slinitctl --system start late-401 > /dev/null 2>&1
slinitctl --system stop late-401 > /dev/null 2>&1
case $(slinit-journalctl -D $D/j --no-pager 2>/dev/null) in
*late-401*) skip_case "late-401 reached the journal with no daemon" ;;
esac
setsid sleep 40100 > /dev/null 2>&1 < /dev/null &
touch $D/first
out=$(slinitctl --system soft-reboot 2>&1)
sleep 40
assert_eq "the same image" "a new one" "soft-reboot ($out)"
test_summary
