#!/bin/sh
# 348-extend-timeout: sd_notify's EXTEND_TIMEOUT_USEC= (since 4.6.0).
# A service with start-timeout = 2 that takes 5 s to get ready, asking
# every second for 3 s more, reaches STARTED; the same service that does
# not ask is failed at its timeout. Before 4.6.0 the request was ignored
# and both failed.

cat > /etc/slinit.d/zz348ask <<'SVC'
type = process
command = /bin/sh -c "for i in 1 2 3 4 5; do slinit-notify EXTEND_TIMEOUT_USEC=3000000; sleep 1; done; slinit-notify --ready; exec sleep 1000"
ready-notification = sd-notify
start-timeout = 2
restart = false
SVC
cat > /etc/slinit.d/zz348mute <<'SVC'
type = process
command = /bin/sh -c "sleep 5; slinit-notify --ready; exec sleep 1000"
ready-notification = sd-notify
start-timeout = 2
restart = false
SVC

slinitctl --system --no-wait start zz348ask > /dev/null 2>&1
slinitctl --system --no-wait start zz348mute > /dev/null 2>&1
sleep 4
assert_service_state zz348mute "STOPPED" "without EXTEND_TIMEOUT_USEC the start times out at 2 s"
assert_service_state zz348ask "STARTING" "with it, still starting past the 2 s timeout"
wait_for_service zz348ask STARTED 10
assert_service_state zz348ask "STARTED" "and started once ready"

slinitctl --system stop zz348ask > /dev/null 2>&1
rm -f /etc/slinit.d/zz348ask /etc/slinit.d/zz348mute
test_summary
