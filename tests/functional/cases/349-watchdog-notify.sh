#!/bin/sh
# 349-watchdog-notify: sd_notify's WATCHDOG=trigger and WATCHDOG_USEC=
# (since 4.6.0). All three services have watchdog-timeout = 60 and send
# no keepalive after READY=1:
#   zz349trig sends WATCHDOG=trigger 2 s after ready: restarted at once;
#   zz349usec sends WATCHDOG_USEC=2000000: restarted after 2 s, not 60;
#   zz349none sends neither: not restarted within the test.
# Before 4.6.0 both requests were ignored and nothing restarted.

rm -f /tmp/349-*
for n in trig usec none; do
    case $n in
        trig) extra="sleep 2; slinit-notify WATCHDOG=trigger;" ;;
        usec) extra="slinit-notify WATCHDOG_USEC=2000000;" ;;
        none) extra="" ;;
    esac
    cat > /etc/slinit.d/zz349$n <<SVC
type = process
command = /bin/sh -c "echo start >> /tmp/349-$n; slinit-notify --ready; $extra exec sleep 1000"
ready-notification = sd-notify
watchdog-timeout = 60
restart = yes
restart-delay = 1
SVC
    slinitctl --system --no-wait start zz349$n > /dev/null 2>&1
done

sleep 10
for n in trig usec none; do
    eval "starts_$n=\$(wc -l < /tmp/349-$n 2>/dev/null || echo 0)"
done
_TESTS_RUN=$((_TESTS_RUN + 3))
if [ "$starts_trig" -ge 2 ]; then echo "OK: WATCHDOG=trigger restarted the service (starts=$starts_trig)"
else echo "FAIL: WATCHDOG=trigger: starts=$starts_trig, want >= 2"; _TESTS_FAILED=$((_TESTS_FAILED + 1)); fi
if [ "$starts_usec" -ge 2 ]; then echo "OK: WATCHDOG_USEC=2 s shortened the watchdog (starts=$starts_usec)"
else echo "FAIL: WATCHDOG_USEC=: starts=$starts_usec, want >= 2"; _TESTS_FAILED=$((_TESTS_FAILED + 1)); fi
if [ "$starts_none" -eq 1 ]; then echo "OK: the 60 s watchdog alone did not fire (starts=1)"
else echo "FAIL: control service: starts=$starts_none, want 1"; _TESTS_FAILED=$((_TESTS_FAILED + 1)); fi

for n in trig usec none; do
    slinitctl --system stop zz349$n > /dev/null 2>&1
    rm -f /etc/slinit.d/zz349$n
done
test_summary
