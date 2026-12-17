#!/bin/sh
# 347-systemctl-script-verbs: the systemctl verbs scripts and package hooks
# use (since 4.6.0), against slinit as PID 1.
#   try-restart   restarts a started service, leaves a stopped one stopped
#   is-active     systemctl's: active/inactive/failed..., exit 0 if any is active,
#                 3 otherwise, silent under --quiet (also after the verb)
#   is-enabled    reads the waits-for.d link, no daemon needed
#   is-system-running  running once booted, degraded after a failure
#   list --failed only the failed services

cat > /etc/slinit.d/zz347 <<'SVC'
type = process
command = /bin/sleep 600
restart = false
SVC
cat > /etc/slinit.d/zz347fail <<'SVC'
type = scripted
command = /bin/false
restart = false
SVC
mkdir -p /etc/slinit.d/zz347from.d
cat > /etc/slinit.d/zz347from <<'SVC'
type = internal
waits-for.d = zz347from.d
SVC

# try-restart of a stopped service: nothing starts.
slinitctl --system try-restart zz347 > /dev/null 2>&1
assert_eq "$(svc_state zz347)" "STOPPED" "try-restart leaves a stopped service stopped"

slinitctl --system start zz347 > /dev/null 2>&1
wait_for_service zz347 STARTED 5
pid1=$(slinitctl --system status zz347 2>/dev/null | awk '/PID:/ {print $2; exit}')
slinitctl --system try-restart zz347 > /dev/null 2>&1
wait_for_service zz347 STARTED 5
pid2=$(slinitctl --system status zz347 2>/dev/null | awk '/PID:/ {print $2; exit}')
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -n "$pid1" ] && [ -n "$pid2" ] && [ "$pid1" != "$pid2" ]; then
    echo "OK: try-restart restarted the started service ($pid1 -> $pid2)"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: try-restart did not restart it (pid $pid1 -> $pid2)"
fi

out=$(slinitctl --system is-active --quiet zz347 2>&1); rc=$?
assert_eq "$rc:$out" "0:" "is-active --quiet after the verb: exit 0, no output"
assert_eq "$(slinitctl --system show -P State zz347 2>&1)" "STARTED" "show -P State prints the value alone (4.6.0)"
assert_eq "$(slinitctl --system show -p State --value zz347 2>&1)" "STARTED" "show -p State --value (4.6.0)"
assert_eq "$(slinitctl --system kill -s CONT zz347 >/dev/null 2>&1; echo rc=$?)" "rc=0" "kill -s CONT is taken as signal (4.6.0)"
slinitctl --system --no-block --no-pager try-restart zz347 > /dev/null 2>&1
assert_eq "$?" "0" "--no-block before the verb, as udev rules write it (4.21.0)"
wait_for_service zz347 STARTED 5
slinitctl --system stop zz347 > /dev/null 2>&1
slinitctl --system is-active --quiet zz347 > /dev/null 2>&1
assert_eq "$?" "3" "is-active of a stopped service exits 3, as systemctl"
assert_eq "$(slinitctl --system is-active zz347 nosuchsvc 2>&1)" "$(printf 'inactive\ninactive')" "is-active prints systemctl's word for each service"

out=$(slinitctl --system --from zz347from is-enabled zz347); rc=$?
assert_eq "$rc:$out" "1:disabled" "is-enabled before enabling"
ln -s ../zz347 /etc/slinit.d/zz347from.d/zz347
out=$(slinitctl --system --from zz347from is-enabled zz347); rc=$?
assert_eq "$rc:$out" "0:enabled" "is-enabled after the link"
slinitctl --system is-enabled zz347nosuch > /dev/null 2>&1
assert_eq "$?" "4" "is-enabled of no such service exits 4"

# The boot service has started by now (the runner is waited for, not a
# hard dependency): running, or degraded if some service already failed.
out=$(slinitctl --system is-system-running 2>/dev/null); rc=$?
case "$rc:$out" in
    0:running|1:degraded) echo "OK: is-system-running answers $out ($rc)"; _TESTS_RUN=$((_TESTS_RUN + 1)) ;;
    *) _TESTS_RUN=$((_TESTS_RUN + 1)); _TESTS_FAILED=$((_TESTS_FAILED + 1)); echo "FAIL: is-system-running: $rc:$out" ;;
esac
start=$(date +%s)
slinitctl --system -w 1 is-system-running --wait > /dev/null 2>&1; rc=$?
took=$(( $(date +%s) - start ))
_TESTS_RUN=$((_TESTS_RUN + 1))
# Exit 0 (running) or 1 (degraded) — 2 would be a usage error, which
# also returns at once and must not pass for a bounded wait.
if [ "$took" -le 4 ] && { [ "$rc" = 0 ] || [ "$rc" = 1 ]; }; then
    echo "OK: --wait returns once booted, bounded by -w ($took s)"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: --wait with -w 1 took $took s, exit $rc"
fi

slinitctl --system start zz347fail > /dev/null 2>&1
sleep 1
failed=$(slinitctl --system list --failed 2>/dev/null)
assert_contains "$failed" "zz347fail" "list --failed names the failed service"
assert_not_contains "$failed" "zz347 " "and not the stopped one"
out=$(slinitctl --system is-system-running 2>/tmp/347.err); rc=$?
assert_eq "$rc:$out" "1:degraded" "a failed service makes the system degraded, the word alone on stdout"
assert_contains "$(cat /tmp/347.err)" "zz347fail" "the failed service is named on stderr"

rm -rf /etc/slinit.d/zz347 /etc/slinit.d/zz347fail /etc/slinit.d/zz347from /etc/slinit.d/zz347from.d
test_summary
