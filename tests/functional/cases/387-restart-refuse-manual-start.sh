#!/bin/sh
# Test: a restart of a running service with refuse-manual-start is
# refused before anything is stopped; it and its dependent keep running
# as the same processes.
wait_for_service "top-svc" "STARTED" 10
pid_of() { slinitctl --system status "$1" 2>/dev/null | awk '/PID:/ {print $2; exit}'; }
base=$(pid_of base-svc)
top=$(pid_of top-svc)
assert_not_contains "x$base" "x0" "base-svc has a PID"

out=$(slinitctl --system --force restart base-svc 2>&1)
rc=$?
assert_eq "$([ $rc -ne 0 ] && echo refused)" "refused" "restart exits non-zero ($out)"
assert_contains "$out" "it was not stopped" "the message says nothing was stopped"
assert_eq "$(pid_of base-svc)" "$base" "base-svc is the same process"
assert_eq "$(pid_of top-svc)" "$top" "its dependent is the same process"
assert_service_state "base-svc" "STARTED" "still started"

test_summary
