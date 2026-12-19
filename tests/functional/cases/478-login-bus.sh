#!/bin/sh
# Test: slinit-logind on a real system bus with polkitd, as a login manager
# and a desktop use it: sessions and users with their signals and
# properties, the switch between two terminals, locking, inhibitor locks, a
# scheduled shutdown, and the daemon killed with sessions open
# (probes/login-bus, scenarios "login" and "inhibit").
. /test/bus.sh

run_bus_scenarios login inhibit
test_summary
