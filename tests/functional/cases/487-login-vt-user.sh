#!/bin/sh
# Test: slinit-logind on a real system bus and real terminals: a login
# prompt started on a free terminal when it is switched to (NAutoVTs=), a
# new login on the terminal of a session whose leader has just died, the
# object tree, and TerminateUser taking a lingering user's service manager
# down (probes/login-bus, scenario "vtuser").
. /test/bus.sh

run_bus_scenarios vtuser
test_summary
