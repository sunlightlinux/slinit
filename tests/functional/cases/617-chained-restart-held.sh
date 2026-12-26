#!/bin/sh
# Test: a service whose end stops another one (propagates-stop-to) and starts
# it (chain-to, always-chain) restarts it, whatever else holds that one.
# Before 4.25.0 the one with a hard dependent stayed STOPPING, and the one
# held by a waits-for stayed STOPPED.

pid_of() { slinitctl --system status "$1" 2>/dev/null | awk '/PID:/ { print $2; exit }'; }

# new_pid SERVICE OLD: wait until it runs as another process than OLD.
new_pid() {
    for _ in $(seq 1 100); do
        _p=$(pid_of "$1")
        if [ -n "$_p" ] && [ "$_p" != "$2" ] && [ "$(svc_state "$1")" = STARTED ]; then
            echo yes; return
        fi
        sleep 0.2
    done
    echo "no: pid '$_p', was '$2', $(svc_state "$1")"
}

for k in hard soft; do
    wait_for_service "$k-app" STARTED 20
    wait_for_service "$k-end" STARTED 20
    x=$(pid_of "$k-x") app=$(pid_of "$k-app")
    kill -9 "$(pid_of "$k-end")"
    assert_eq "$(new_pid "$k-x" "$x")" yes "$k: the service was restarted"
    if [ "$k" = hard ]; then
        assert_eq "$(new_pid hard-app "$app")" yes "hard: its dependent was restarted with it"
    else
        assert_eq "$(pid_of soft-app)" "$app" "soft: what waits for it was left alone"
    fi
done

test_summary
