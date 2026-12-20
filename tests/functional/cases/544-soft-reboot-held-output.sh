#!/bin/sh
# 544: a soft reboot with a process that holds PID 1's stdout, and one that
# is stopped (4.23.0). The first kept the soft reboot waiting for ever: it
# waited for the end of that pipe before it killed what was left. The
# second did not see its SIGTERM and was killed with its work unsaved.

D=/544
if [ -e $D/first ]; then
    assert_eq "$(cat /proc/sys/kernel/random/boot_id)" "$(cat $D/bootid)" "the kernel did not restart"
    assert_contains "$(tr '\0' ' ' < /proc/1/cmdline)" "restore-from-snapshot" "PID 1 was executed again"
    assert_eq "$(ps -o args | grep -c '^sleep 54400')" "0" "the process that held the pipe is gone"
    assert_eq "$(cat $D/saved 2>/dev/null)" "saved" "the stopped process acted on its SIGTERM"
    test_summary
    return $?
fi

mkdir -p $D
cat /proc/sys/kernel/random/boot_id > $D/bootid
setsid sleep 54400 < /dev/null > /proc/1/fd/1 2>&1 &
cat > $D/stopped.sh <<'EOF'
trap 'echo saved > /544/saved; exit 0' TERM
echo $$ > /544/pid
kill -STOP $$
while :; do sleep 1; done
EOF
setsid sh $D/stopped.sh < /dev/null > /dev/null 2>&1 &
n=0
while ! grep -q '^State:[[:space:]]*T' "/proc/$(cat $D/pid 2>/dev/null)/status" 2>/dev/null && [ $n -lt 100 ]; do
    sleep 0.2; n=$((n + 1))
done
assert_contains "$(grep '^State:' "/proc/$(cat $D/pid)/status")" "T" "the second process is stopped"
touch $D/first
out=$(slinitctl --system soft-reboot 2>&1)
sleep 60
assert_eq "the same image" "a new one" "soft-reboot ($out)"
test_summary
