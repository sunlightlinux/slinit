#!/bin/sh
# Test: the restart-policy tail parses, and restart-force-exit-status
# restarts a service that exits 42 although restart = no.
# (The case used to check only that the service started.)

wait_for_service "restart-misc-svc" "STARTED" 10
sleep 3

runs=$(wc -l < /run/193-count 2>/dev/null || echo 0)
echo "INFO: exit-42 service ran $runs time(s) with restart = no"
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ "$runs" -ge 2 ]; then
    echo "OK: restart-force-exit-status restarted it"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: ran $runs time(s); exit 42 did not force a restart"
fi

# The same for an end by a signal; one it does not list stays down.
for _s in KILL USR1; do
    cat > /etc/slinit.d/restart-misc-$_s <<EOF
type = process
restart = no
restart-delay = 0.2
restart-force-exit-status = 42 SIGKILL
command = /bin/sh -c "echo run >> /run/193-$_s; sleep 0.3; kill -$_s \$\$\$\$"
EOF
    slinitctl --system --no-wait start restart-misc-$_s >/dev/null 2>&1
done
i=0
while [ $i -lt 20 ] && [ "$(wc -l < /run/193-KILL 2>/dev/null || echo 0)" -lt 2 ]; do i=$((i+1)); sleep 0.5; done
_k=$(wc -l < /run/193-KILL 2>/dev/null || echo 0); _u=$(wc -l < /run/193-USR1 2>/dev/null || echo 0)
echo "INFO: killed by SIGKILL (listed) $_k run(s), by SIGUSR1 (not listed) $_u"
assert_eq "$([ "$_k" -ge 2 ] && echo yes)" "yes" "a listed signal forces a restart"
assert_eq "$_u" "1" "one that is not listed does not"

for _s in KILL USR1; do
    slinitctl --system --ignore-unstarted stop restart-misc-$_s >/dev/null 2>&1
done
slinitctl --system --ignore-unstarted stop restart-misc-svc >/dev/null 2>&1

test_summary
