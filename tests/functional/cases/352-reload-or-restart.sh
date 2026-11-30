#!/bin/sh
# 352-reload-or-restart: systemctl's reload-or-restart family (since 4.6.0).
# zz352r has a reload-signal: reload-or-restart sends it (the trap writes
# a marker) and the pid stays. zz352n has none: reload-or-restart restarts
# it (new pid). try-reload-or-restart leaves a stopped service stopped;
# reload-or-restart starts it. daemon-reload is reload-all.

cat > /etc/slinit.d/zz352r <<'SVC'
type = process
command = /bin/sh -c "trap 'echo reloaded > /tmp/352-reloaded' HUP; while :; do sleep 1 & wait $$!; done"
reload-signal = HUP
SVC
cat > /etc/slinit.d/zz352n <<'SVC'
type = process
command = /bin/sleep 1000
SVC
rm -f /tmp/352-reloaded
slinitctl --system start zz352r > /dev/null 2>&1
slinitctl --system start zz352n > /dev/null 2>&1
wait_for_service zz352r STARTED 10
wait_for_service zz352n STARTED 10

pid_of() { slinitctl --system status "$1" 2>/dev/null | awk '/PID:/ { print $2 }'; }

_TESTS_RUN=$((_TESTS_RUN + 5))
p1=$(pid_of zz352r)
slinitctl --system reload-or-restart zz352r > /dev/null 2>&1
sleep 1
p2=$(pid_of zz352r)
if [ -f /tmp/352-reloaded ] && [ -n "$p1" ] && [ "$p1" = "$p2" ]; then
    echo "OK: a service with reload-signal is reloaded, not restarted (pid $p1)"
else
    echo "FAIL: zz352r: marker=$( [ -f /tmp/352-reloaded ] && echo yes || echo no) pid $p1 -> $p2"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

p1=$(pid_of zz352n)
slinitctl --system reload-or-restart zz352n > /dev/null 2>&1
wait_for_service zz352n STARTED 10
p2=$(pid_of zz352n)
if [ -n "$p1" ] && [ -n "$p2" ] && [ "$p1" != "$p2" ]; then
    echo "OK: a service without a reload is restarted (pid $p1 -> $p2)"
else
    echo "FAIL: zz352n not restarted: pid $p1 -> $p2"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system stop zz352n > /dev/null 2>&1
slinitctl --system try-reload-or-restart zz352n > /dev/null 2>&1; rc=$?
sleep 1
if [ $rc -eq 0 ] && [ "$(slinitctl --system status zz352n 2>/dev/null | awk '/State:/ { print $2 }')" = "STOPPED" ]; then
    echo "OK: try-reload-or-restart leaves a stopped service stopped"
else
    echo "FAIL: try-reload-or-restart on a stopped service: rc=$rc"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system reload-or-restart zz352n > /dev/null 2>&1
wait_for_service zz352n STARTED 10
if [ "$(slinitctl --system status zz352n 2>/dev/null | awk '/State:/ { print $2 }')" = "STARTED" ]; then
    echo "OK: reload-or-restart starts a stopped service"
else
    echo "FAIL: reload-or-restart did not start a stopped service"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

if slinitctl --system daemon-reload > /dev/null 2>&1; then
    echo "OK: daemon-reload is accepted (reload-all)"
else
    echo "FAIL: daemon-reload: $(slinitctl --system daemon-reload 2>&1)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

for n in r n; do
    slinitctl --system stop zz352$n > /dev/null 2>&1
    rm -f /etc/slinit.d/zz352$n
done
rm -f /tmp/352-reloaded
test_summary
