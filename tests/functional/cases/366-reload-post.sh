#!/bin/sh
# 366-reload-post: reload-post-command, systemd's ExecReloadPost=
# (since 4.8.0). slinitctl reload-signal of rpost-a runs its
# reload-command, then its reload-post-command with $MAINPID set to the
# main process; rpost-b's post command exits 3, which fails the reload.

mkdir -p /run/366
: > /run/366/log
for s in rpost-a rpost-b; do
    slinitctl --system start "$s" > /dev/null 2>&1
    wait_for_service "$s" "STARTED" 5
done

pid=$(slinitctl --system status rpost-a 2>/dev/null | awk '/PID:/ { print $2; exit }')
slinitctl --system reload-signal rpost-a > /dev/null 2>&1
rc=$?
assert_eq "$rc" "0" "rpost-a's reload succeeded"
assert_eq "$(cat /run/366/log | tr '\n' ' ')" "cmd post $pid " "the post command ran after the reload-command, with MAINPID"

slinitctl --system reload-signal rpost-b > /dev/null 2>&1
rc=$?
if [ "$rc" -ne 0 ]; then
    assert_eq "fail" "fail" "rpost-b's failing post command failed the reload"
else
    assert_eq "exit 0" "non-zero" "rpost-b's failing post command failed the reload"
fi

show=$(slinitctl --system show rpost-a 2>/dev/null | grep '^ExecReloadPost=')
assert_eq "$show" "ExecReloadPost=/bin/sh -c echo post \$MAINPID >> /run/366/log" "show lists ExecReloadPost"

for s in rpost-a rpost-b; do
    slinitctl --system stop "$s" > /dev/null 2>&1
done

test_summary
