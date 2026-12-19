#!/bin/sh
# Test: who may call what on slinit-logind, slinit-hostnamed,
# slinit-timedated and slinit-localed — another user with polkitd's
# defaults, with a rule that says no or yes, and without polkitd — and what
# the settings made over the bus announce and leave behind
# (probes/login-bus, scenarios "access" and "settings").
. /test/bus.sh

run_bus_scenarios access settings
test_summary
