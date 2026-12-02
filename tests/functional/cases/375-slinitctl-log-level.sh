#!/bin/sh
# Test: slinitctl log-level on PID 1, and status with no service (4.14.0).
#
# PID 1's console log reaches /run/slinit/catch-all.log. At the boot
# level (warn on the console, from "quiet") the reaping of an orphan is not logged; after
# `slinitctl log-level debug` it is ("Reaped orphan process N"), and
# after `log-level info` it is not again. The level is read back each
# time. A bad name is a usage error (2) and changes nothing.
#
# `slinitctl status` with no service prints the system's overview: its
# state, the failed services by name, and how many are loaded.

LOG=/run/slinit/catch-all.log

# orphan: a child whose parent exits at once, so PID 1 reaps it. Prints
# its pid.
orphan() {
    sh -c 'sleep 0.3 >/dev/null 2>&1 & echo $!'
}
# logged PID: did PID 1's log mention reaping PID?
logged() {
    grep -c "Reaped orphan process $1 " "$LOG" 2>/dev/null
}

# The VM boots with "quiet": the console at warn, the main log at info.
assert_eq "$(slinitctl --system log-level 2>&1)" "warn (main log: info)" \
    "log-level reads the boot levels, the main log's when it differs"

o1=$(orphan)
sleep 1.5
assert_eq "$(logged "$o1")" "0" "at the boot level, reaping an orphan is not logged"

assert_exit_code "slinitctl --system log-level debug" 0 "log-level debug is accepted"
assert_eq "$(slinitctl --system log-level 2>&1)" "debug" "log-level reads debug back"
o2=$(orphan)
n=0
i=0
while [ $i -lt 15 ]; do
    n=$(logged "$o2")
    [ "${n:-0}" -ge 1 ] && break
    sleep 0.2
    i=$((i + 1))
done
assert_eq "$n" "1" "at debug, PID 1 logs reaping orphan $o2"

assert_exit_code "slinitctl --system log-level loud" 2 "an unknown level is a usage error"
assert_eq "$(slinitctl --system log-level 2>&1)" "debug" "and left the level alone"

assert_exit_code "slinitctl --system log-level info" 0 "log-level info is accepted"
assert_eq "$(slinitctl --system log-level 2>&1)" "info" "log-level reads info again"
o3=$(orphan)
sleep 1.5
assert_eq "$(logged "$o3")" "0" "back at info, reaping is not logged again"

# status with no service: the overview.
cat > /etc/slinit.d/test-375-bad <<'SVC'
type = process
command = /bin/false
SVC
slinitctl --system start test-375-bad >/dev/null 2>&1
ov=$(slinitctl --system status 2>&1)
rc=$?
assert_eq "$rc" "0" "status with no service succeeds"
assert_contains "$ov" "State:" "the overview has the system's state"
_TESTS_RUN=$((_TESTS_RUN + 1))
if echo "$ov" | grep -q '^ *Failed: .*test-375-bad'; then
    echo "OK: the overview names the failed service"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: the overview does not name test-375-bad as failed:"; echo "$ov"
fi
loaded=$(echo "$ov" | sed -n 's/^ *Services: \([0-9]*\) loaded.*/\1/p')
want=$(slinitctl --system list 2>/dev/null | grep -c .)
assert_eq "${loaded:-none}" "$want" "the loaded count is the number of services list shows"

test_summary
