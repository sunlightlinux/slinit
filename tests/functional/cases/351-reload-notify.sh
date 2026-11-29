#!/bin/sh
# 351-reload-notify: reload-notify (Type=notify-reload, since 4.6.0).
# zz351ok answers its reload-signal (HUP) with RELOADING=1 after 2 s and
# READY=1 a second later: slinitctl reload-signal waits for it (>= 2.5 s)
# and succeeds. zz351mute never reports: with -w 2 the wait fails after
# about 2 s. --no-wait returns at once. Before 4.6.0 reload-signal
# returned as soon as the signal was sent, and the directive did not
# exist.

uptime_s() { cut -d' ' -f1 /proc/uptime; }

for n in ok mute; do
    case $n in
        ok)   trap_body="sleep 2; slinit-notify --reloading; sleep 1; slinit-notify --ready" ;;
        mute) trap_body=":" ;;
    esac
    cat > /etc/slinit.d/zz351$n <<SVC
type = process
command = /bin/sh -c "trap '$trap_body' HUP; slinit-notify --ready; while :; do sleep 1 & wait \$\$!; done"
ready-notification = sd-notify
reload-signal = HUP
reload-notify = yes
SVC
    slinitctl --system start zz351$n > /dev/null 2>&1
done
wait_for_service zz351ok STARTED 10
wait_for_service zz351mute STARTED 10

_TESTS_RUN=$((_TESTS_RUN + 4))
t0=$(uptime_s)
out=$(slinitctl --system reload-signal zz351ok 2>&1); rc=$?
t1=$(uptime_s)
el=$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.2f", b - a }')
if [ $rc -eq 0 ] && awk -v e="$el" 'BEGIN { exit !(e >= 2.5) }'; then
    echo "OK: reload-signal waited for RELOADING=1 then READY=1 (${el} s)"
else
    echo "FAIL: reload-signal zz351ok: rc=$rc after ${el} s, want 0 after >= 2.5 s: $out"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if slinitctl --system show zz351ok 2>/dev/null | grep -cx 'ReloadState=done' > /dev/null; then
    echo "OK: show says ReloadState=done"
else
    echo "FAIL: show: $(slinitctl --system show zz351ok 2>&1 | grep '^Reload')"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

t0=$(uptime_s)
out=$(slinitctl --system -w 2 reload-signal zz351mute 2>&1); rc=$?
t1=$(uptime_s)
el=$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.2f", b - a }')
if [ $rc -ne 0 ] && awk -v e="$el" 'BEGIN { exit !(e >= 1.8 && e < 6) }'; then
    echo "OK: a service that never reports fails the wait after -w 2 (${el} s)"
else
    echo "FAIL: reload-signal zz351mute: rc=$rc after ${el} s, want non-zero after ~2 s: $out"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

t0=$(uptime_s)
slinitctl --system --no-wait reload-signal zz351ok > /dev/null 2>&1; rc=$?
t1=$(uptime_s)
el=$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.2f", b - a }')
if [ $rc -eq 0 ] && awk -v e="$el" 'BEGIN { exit !(e < 1.5) }'; then
    echo "OK: --no-wait returns at once (${el} s)"
else
    echo "FAIL: --no-wait reload-signal: rc=$rc after ${el} s"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

for n in ok mute; do
    slinitctl --system stop zz351$n > /dev/null 2>&1
    rm -f /etc/slinit.d/zz351$n
done
test_summary
