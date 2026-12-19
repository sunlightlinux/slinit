#!/bin/sh
# 481: slinitctl restart of a service restarts the dependents that were up
# and leaves its dependencies up, whoever else holds them (as a restart of
# logind must leave dbus and the display manager). Until 4.22.0 the
# dependents stayed down.

pid() { slinitctl --system status "$1" 2>/dev/null | awk '/PID:/ {print $2}'; }

for s in bus app greeter; do wait_for_service $s STARTED 10; done

for how in "" "--no-wait"; do
    bus=$(pid bus); app=$(pid app); greeter=$(pid greeter)
    slinitctl --system $how restart app; rc=$?
    assert_eq "$rc" "0" "restart $how succeeds"
    n=0
    while [ $n -lt 50 ]; do
        a=$(pid app); g=$(pid greeter)
        [ -n "$a" ] && [ -n "$g" ] && [ "$a" != "$app" ] && [ "$g" != "$greeter" ] && break
        sleep 0.2; n=$((n + 1))
    done
    assert_service_state app STARTED "the service is back ($how)"
    assert_service_state greeter STARTED "its dependent is back ($how)"
    assert_eq "$(pid bus)" "$bus" "its dependency runs on ($how)"
    [ "$(pid app)" != "$app" ] && x=new || x=same
    assert_eq "$x" new "the service has a new process ($how)"
    [ "$(pid greeter)" != "$greeter" ] && x=new || x=same
    assert_eq "$x" new "its dependent has a new process ($how)"
done
assert_service_state idle STOPPED "a dependent that was down stays down"
test_summary
