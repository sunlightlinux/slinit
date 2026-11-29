#!/bin/sh
# 349-watchdog-notify: sd_notify's WATCHDOG=trigger and WATCHDOG_USEC=
# (since 4.6.0). None of the services sends a keepalive after READY=1.
#   trig      watchdog-timeout 60, WATCHDOG=trigger 2 s after ready: restarted
#   trignowd  no watchdog-timeout, the same: restarted (systemd needs no
#             WatchdogSec= for trigger)
#   usec      watchdog-timeout 60, READY=1 and WATCHDOG_USEC=2000000 in ONE
#             datagram: restarted after 2 s, not 60
#   usecnowd  no watchdog-timeout, WATCHDOG_USEC=2000000 after ready: a
#             watchdog is armed, restarted
#   off       watchdog-timeout 3, WATCHDOG_USEC=0 with ready: never fires
#   none      watchdog-timeout 60, nothing sent: not restarted
# Before 4.6.0 both messages were ignored and only "off" restarted.

rm -f /tmp/349-*
for n in trig trignowd usec usecnowd off none; do
    wd="watchdog-timeout = 60"
    case $n in
        trig)     body="slinit-notify --ready; sleep 2; slinit-notify WATCHDOG=trigger;" ;;
        trignowd) body="slinit-notify --ready; sleep 2; slinit-notify WATCHDOG=trigger;"; wd="" ;;
        usec)     body="slinit-notify --ready WATCHDOG_USEC=2000000;" ;;
        usecnowd) body="slinit-notify --ready; slinit-notify WATCHDOG_USEC=2000000;"; wd="" ;;
        off)      body="slinit-notify --ready WATCHDOG_USEC=0;"; wd="watchdog-timeout = 3" ;;
        none)     body="slinit-notify --ready;" ;;
    esac
    cat > /etc/slinit.d/zz349$n <<SVC
type = process
command = /bin/sh -c "echo start >> /tmp/349-$n; $body exec sleep 1000"
ready-notification = sd-notify
$wd
restart = yes
restart-delay = 1
SVC
    slinitctl --system --no-wait start zz349$n > /dev/null 2>&1
done

sleep 10
check() { # name, want ("restarted" or "once")
    _s=$(wc -l < /tmp/349-$1 2>/dev/null || echo 0)
    _TESTS_RUN=$((_TESTS_RUN + 1))
    if { [ "$2" = restarted ] && [ "$_s" -ge 2 ]; } || { [ "$2" = once ] && [ "$_s" -eq 1 ]; }; then
        echo "OK: $1 $2 (starts=$_s)"
    else
        echo "FAIL: $1: starts=$_s, want $2"
        _TESTS_FAILED=$((_TESTS_FAILED + 1))
    fi
}
check trig restarted
check trignowd restarted
check usec restarted
check usecnowd restarted
check off once
check none once

for n in trig trignowd usec usecnowd off none; do
    slinitctl --system stop zz349$n > /dev/null 2>&1
    rm -f /etc/slinit.d/zz349$n
done
test_summary
