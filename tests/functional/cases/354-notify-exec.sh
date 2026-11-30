#!/bin/sh
# 354-notify-exec: slinit-notify --exec (since 4.6.0), as systemd-notify's.
# The service's command is slinit-notify itself: it reports READY=1 and a
# status, then replaces itself with the daemon, so the main process the
# service ends up with is the daemon's (same pid). Before 4.6.0 --exec
# was an unknown option and the service never became ready.

notify=$(command -v slinit-notify)
cat > /etc/slinit.d/zz354 <<SVC
type = process
command = $notify --ready --status=serving --exec ; /bin/sleep 1000
ready-notification = sd-notify
start-timeout = 10
SVC

slinitctl --system --no-wait start zz354 > /dev/null 2>&1
wait_for_service zz354 STARTED 10

_TESTS_RUN=$((_TESTS_RUN + 3))
assert_ok() { echo "OK: $1"; }
st=$(slinitctl --system status zz354 2>/dev/null)
if echo "$st" | grep -c "State: *STARTED" > /dev/null; then
    assert_ok "the service is ready"
else
    echo "FAIL: not STARTED: $st"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
pid=$(echo "$st" | awk '/PID:/ { print $2 }')
comm=$(cat /proc/"$pid"/comm 2>/dev/null)
if [ "$comm" = sleep ]; then
    assert_ok "the main process became the daemon (pid $pid is $comm)"
else
    echo "FAIL: pid $pid is '$comm', want sleep"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if slinitctl --system show zz354 2>/dev/null | grep -cx 'StatusText=serving' > /dev/null; then
    assert_ok "the status sent before the exec is kept"
else
    echo "FAIL: StatusText: $(slinitctl --system show zz354 2>&1 | grep ^Status)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system stop zz354 > /dev/null 2>&1
rm -f /etc/slinit.d/zz354
test_summary
