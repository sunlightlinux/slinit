#!/bin/sh
# Test: `slinitctl --force stop` of a start-pinned service is refused
# (4.14.0).
#
# A start pin defers the service's stop until the unpin. --force used to
# skip the pin check: the stop was ACKed, nothing stopped, and slinitctl
# waited for good for a Stopped event (no --timeout by default). Now the
# forced stop is refused at once, with a message that says to unpin,
# and the service stays up. The same holds for a service whose
# dependent is the pinned one. After an unpin a forced stop works.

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
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ "$rc" = 124 ]; then
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: --force stop of a pinned service hung (killed after 10 s)"
elif [ "$rc" = 0 ]; then
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: --force stop of a pinned service exited 0: $out"
else
    echo "OK: --force stop of a pinned service refused promptly (exit $rc)"
fi
assert_contains "$out" "unpin" "the refusal says to unpin"
assert_service_state test-380 "STARTED" "the pinned service is still STARTED"

# The pin held by a dependent: test-380-top pinned, test-380 under it.
slinitctl --system unpin test-380 >/dev/null 2>&1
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
