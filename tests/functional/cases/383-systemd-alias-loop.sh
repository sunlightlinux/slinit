#!/bin/sh
# Test: a systemd alias loop is refused, PID 1 survives (4.14.0).
#
# /etc/systemd/system/test-383a.service is a link to
# /usr/lib/systemd/system/test-383b.service and test-383b.service a link
# to .../test-383a.service, both targets regular files: each name is an
# alias of the other. Loading either redirected for ever - a stack
# overflow, which in PID 1 is a kernel panic. Now `slinitctl start`
# fails, saying why (the load-error reply carries the reason since
# 4.14.0), PID 1 logs the alias loop with its chain, and goes on
# answering and loading. A plain alias (test-383x -> test-383y) still
# loads as its target.

# The unit files, and both directories, come from .d/rootfs: slinit
# searches the unit directories that exist when it boots.
lib=/usr/lib/systemd/system
etc=/etc/systemd/system
ln -sf "$lib/test-383b.service" "$etc/test-383a.service"
ln -sf "$lib/test-383a.service" "$etc/test-383b.service"
ln -sf "$lib/test-383y.service" "$etc/test-383x.service"

out=$(timeout 10 slinitctl --system start test-383a 2>&1); rc=$?
case "$rc" in 124|143) rc=timeout ;; esac
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ "$rc" != 0 ] && [ "$rc" != timeout ]; then
    echo "OK: start of a looping alias failed (exit $rc)"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: start of a looping alias: exit $rc ($out)"
fi
assert_contains "$out" "could not be loaded: " "slinitctl says the service could not be loaded"
assert_contains "$out" "alias loop" "and why: the reply carries the reason"
log=$(cat /run/slinit/catch-all.log 2>/dev/null)
assert_contains "$log" "systemd alias loop: test-383a leads back to itself (test-383a -> test-383b -> test-383a)" \
    "PID 1 logs the alias loop and its chain"
assert_contains "$(tr '\0' ' ' < /proc/1/cmdline)" "init" "PID 1 is still there"
out=$(timeout 10 slinitctl --system start test-383b 2>&1)
assert_contains "$out" "could not be loaded" "the other name of the loop is refused the same way"
log=$(cat /run/slinit/catch-all.log 2>/dev/null)
assert_contains "$log" "systemd alias loop: test-383b leads back to itself" "and logged as a loop"

# PID 1 answers and loads afterwards.
assert_service_state test-runner "STARTED" "PID 1 still answers status"
out=$(timeout 10 slinitctl --system start test-383x 2>&1); rc=$?
assert_eq "$rc" "0" "a plain alias starts"
wait_for_service test-383y "STARTED" 10
assert_service_state test-383y "STARTED" "as its target, test-383y"

slinitctl --system stop test-383y >/dev/null 2>&1
rm -f "$etc/test-383a.service" "$etc/test-383b.service" "$etc/test-383x.service" \
    "$lib/test-383a.service" "$lib/test-383b.service" "$lib/test-383y.service"
test_summary
