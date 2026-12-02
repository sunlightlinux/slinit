#!/bin/sh
# Test: sd_notify MAINPID= under PID 1 (4.14.0).
#
# test-373's launcher forks a daemon, tells slinit with
# `slinit-notify --pid=<daemon> --ready` that the daemon is the main
# process, and exits. The launcher's exit must then be only logged: the
# service stays STARTED, `slinitctl status` shows the daemon's pid, and
# the daemon (re-parented to PID 1 when its launcher exits) is
# supervised: killing it is the service's exit, the restart policy
# relaunches, and the new daemon is the main process. Before 4.14.0
# MAINPID= was dropped and the launcher's exit was the service's.

cat > /run/test-373-launch <<'EOF'
#!/bin/sh
sleep 1000 &
echo $! > /run/test-373.daemon
slinit-notify --pid=$! --ready
echo launched >> /run/test-373.launches
exit 0
EOF
chmod +x /run/test-373-launch
rm -f /run/test-373.daemon /run/test-373.launches

cat > /etc/slinit.d/test-373 <<'SVC'
type = process
command = /run/test-373-launch
ready-notification = sd-notify
restart = yes
restart-delay = 0.2
start-timeout = 20
SVC

slinitctl --system start test-373 >/dev/null 2>&1
wait_for_service test-373 "STARTED" 15
d1=$(cat /run/test-373.daemon 2>/dev/null)
# Long enough for the launcher's exit to have been handled.
sleep 2
assert_service_state test-373 "STARTED" "the launcher's exit after MAINPID= did not end the service"
assert_eq "$(wc -l < /run/test-373.launches 2>/dev/null | tr -d ' ')" "1" "the launcher ran once (no restart on its exit)"
p1=$(slinitctl --system status test-373 2>/dev/null | awk '/PID:/{print $2; exit}')
assert_eq "${p1:-none}" "${d1:-unset}" "status shows the daemon's pid as the service's"
# (Its re-parenting to PID 1 proves nothing: an orphan is re-parented
# whether slinit adopted it or not. The restart below is the proof.)

# The daemon's death is the service's exit: restarted, a new daemon.
kill -9 "${d1:-0}" 2>/dev/null
d2=""
p2=""
i=0
while [ $i -lt 50 ]; do
    d2=$(cat /run/test-373.daemon 2>/dev/null)
    if [ -n "$d2" ] && [ "$d2" != "$d1" ]; then
        p2=$(slinitctl --system status test-373 2>/dev/null | awk '/PID:/{print $2; exit}')
        [ "$p2" = "$d2" ] && break
    fi
    sleep 0.2
    i=$((i + 1))
done
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -n "$d2" ] && [ "$d2" != "$d1" ] && [ "$p2" = "$d2" ]; then
    echo "OK: killing the daemon ($d1) restarted the service; new main process $d2"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: after killing daemon $d1: daemon file '$d2', status PID '$p2'"
    slinitctl --system status test-373 2>&1 | head -8
fi
assert_eq "$(wc -l < /run/test-373.launches 2>/dev/null | tr -d ' ')" "2" "the launcher ran again, once"
wait_for_service test-373 "STARTED" 10
assert_service_state test-373 "STARTED" "STARTED again after the restart"

# A stop signals the adopted main process.
slinitctl --system stop test-373 >/dev/null 2>&1
_TESTS_RUN=$((_TESTS_RUN + 1))
wait_for_service test-373 "STOPPED" 10
if [ -z "$d2" ]; then
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: no second daemon to stop (see above)"
elif kill -0 "$d2" 2>/dev/null; then
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: daemon $d2 still alive after stop"
    kill -9 "$d2" 2>/dev/null
else
    echo "OK: stop ended the adopted daemon"
fi

test_summary
