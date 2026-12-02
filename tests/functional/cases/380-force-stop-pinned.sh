#!/bin/sh
# Test: `slinitctl --force stop` of a start-pinned service (4.14.0).
#
# A start pin defers the service's stop until the unpin. --force used to
# skip the pin check in the daemon: the stop was ACKed, nothing stopped,
# and slinitctl waited for good for a Stopped event. Now the daemon
# refuses a forced stop of a pinned service, as dinit does, and
# slinitctl's --force answers that by unpinning the service and
# stopping it - promptly, and saying so. A pin carried down from a
# pinned dependent is that dependent's: it is not removed, the forced
# stop is refused and says so. After that unpin a forced stop works.

cat > /etc/slinit.d/test-380 <<'SVC'
type = process
command = /bin/sleep 1000
SVC
cat > /etc/slinit.d/test-380-top <<'SVC'
type = process
command = /bin/sleep 1000
depends-on: test-380
SVC

# stop_forced SVC: a bounded forced stop; sets rc and out. A stop
# killed by timeout is rc 124 (BusyBox's timeout: 143, its SIGTERM), and
# both are turned into 124 here.
stop_forced() {
    out=$(timeout 10 slinitctl --system --force stop "$1" 2>&1)
    rc=$?
    case "$rc" in 124|143) rc=124 ;; esac
}

slinitctl --system --pin start test-380 >/dev/null 2>&1
wait_for_service test-380 "STARTED" 10
stop_forced test-380
assert_eq "$rc" "0" "--force stop of a pinned service succeeds, promptly (124 = hung)"
assert_contains "$out" "unpinned (--force)" "and says it removed the pin"
wait_for_service test-380 "STOPPED" 10
assert_service_state test-380 "STOPPED" "the pinned service is STOPPED"
# The pin is gone, not just stepped over: a plain stop after a start works.
slinitctl --system start test-380 >/dev/null 2>&1
wait_for_service test-380 "STARTED" 10
assert_exit_code "timeout 10 slinitctl --system stop test-380" 0 "no pin left: a plain stop works"
wait_for_service test-380 "STOPPED" 10

# The pin held by a dependent: test-380-top pinned, test-380 under it.
slinitctl --system start test-380 >/dev/null 2>&1
slinitctl --system --pin start test-380-top >/dev/null 2>&1
wait_for_service test-380-top "STARTED" 10
stop_forced test-380
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ "$rc" != 0 ] && [ "$rc" != 124 ]; then
    echo "OK: --force stop under a pinned dependent refused promptly (exit $rc)"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: --force stop under a pinned dependent: exit $rc ($out)"
fi
assert_contains "$out" "depending on it" "the refusal names the dependent's pin"
assert_service_state test-380 "STARTED" "test-380 still STARTED"
assert_service_state test-380-top "STARTED" "its pinned dependent still STARTED"

# Unpinned, the forced stop goes through.
slinitctl --system unpin test-380-top >/dev/null 2>&1
stop_forced test-380
assert_eq "$rc" "0" "after the unpin, --force stop succeeds"
wait_for_service test-380 "STOPPED" 10
assert_service_state test-380 "STOPPED" "and test-380 is STOPPED"
assert_service_state test-380-top "STOPPED" "its dependent stopped with it"

rm -f /etc/slinit.d/test-380 /etc/slinit.d/test-380-top
test_summary
