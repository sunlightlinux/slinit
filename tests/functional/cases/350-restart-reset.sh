#!/bin/sh
# 350-restart-reset: sd_notify's RESTART_RESET=1 (since 4.6.0). A service
# that fails right after READY=1 is restarted with a delay growing by
# 2 s each time (restart-delay = 0.5, restart-delay-step = 2): 0.5, 2.5,
# 4.5... Its third run sends RESTART_RESET=1 before failing, so the wait
# before the fourth run is back to 0.5 s, not 4.5. Before 4.6.0 the
# request was ignored.

rm -f /tmp/350-starts
cat > /etc/slinit.d/zz350 <<'SVC'
type = process
command = /bin/sh -c "cut -d' ' -f1 /proc/uptime >> /tmp/350-starts; n=$$(wc -l < /tmp/350-starts); slinit-notify --ready; sleep 0.3; if [ $$n -eq 3 ]; then slinit-notify RESTART_RESET=1; fi; exit 1"
ready-notification = sd-notify
restart = on-failure
restart-delay = 0.5
restart-delay-step = 2
restart-limit-count = 100
SVC

slinitctl --system --no-wait start zz350 > /dev/null 2>&1
_i=0
while [ "$(wc -l < /tmp/350-starts 2>/dev/null || echo 0)" -lt 4 ] && [ $_i -lt 30 ]; do
    sleep 1; _i=$((_i + 1))
done
slinitctl --system stop zz350 > /dev/null 2>&1

_TESTS_RUN=$((_TESTS_RUN + 2))
_gaps=$(awk 'NR > 1 { printf "%.2f ", $1 - prev } { prev = $1 }' /tmp/350-starts)
echo "  gaps between starts: $_gaps"
_g2=$(echo "$_gaps" | awk '{ print $2 }')
_g3=$(echo "$_gaps" | awk '{ print $3 }')
if [ -n "$_g2" ] && awk -v g="$_g2" 'BEGIN { exit !(g >= 2.3) }'; then
    echo "OK: the delay grew before the reset (second gap $_g2 s)"
else
    echo "FAIL: second gap '$_g2', want >= 2.3 s (restart-delay-step not applied?)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -n "$_g3" ] && awk -v g="$_g3" 'BEGIN { exit !(g < 2.3) }'; then
    echo "OK: RESTART_RESET=1 brought the delay back (third gap $_g3 s)"
else
    echo "FAIL: third gap '$_g3', want < 2.3 s after RESTART_RESET=1"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

rm -f /etc/slinit.d/zz350 /tmp/350-starts
test_summary
