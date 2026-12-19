#!/bin/sh
# 447-notify-getopt: slinit-notify reads its command line as getopt_long does:
# `--status serving` (the value as the next word) is the status, as in
# systemd-notify. Before 4.22.0 the command was refused as an unknown
# option `--status` and the service never became ready.

notify=$(command -v slinit-notify)
cat > /etc/slinit.d/zz447 <<SVC
type = process
command = $notify --status serving --ready --exec ; /bin/sleep 1000
ready-notification = sd-notify
start-timeout = 10
SVC

slinitctl --system --no-wait start zz447 > /dev/null 2>&1
wait_for_service zz447 STARTED 10

_TESTS_RUN=$((_TESTS_RUN + 3))
assert_ok() { echo "OK: $1"; }
st=$(slinitctl --system status zz447 2>/dev/null)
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
if slinitctl --system show zz447 2>/dev/null | grep -cx 'StatusText=serving' > /dev/null; then
    assert_ok "the status sent before the exec is kept"
else
    echo "FAIL: StatusText: $(slinitctl --system show zz447 2>&1 | grep ^Status)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system stop zz447 > /dev/null 2>&1
rm -f /etc/slinit.d/zz447
test_summary
