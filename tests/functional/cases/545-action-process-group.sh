#!/bin/sh
# 545: an extra-command that signals its process group signals itself alone
# (4.23.0). It ran in PID 1's group, and PID 1 takes a SIGTERM as a request
# to reboot.

echo "trap : TERM; kill 0; echo survived" > /tmp/545-cleanup.sh
echo "cut -d' ' -f5 /proc/self/stat" > /tmp/545-group.sh
cat > /etc/slinit.d/test-545 <<'EOF'
type = process
command = /bin/sleep 600
extra-command = cleanup /bin/sh /tmp/545-cleanup.sh
extra-command = group /bin/sh /tmp/545-group.sh
EOF
slinitctl --system start test-545 > /dev/null 2>&1
wait_for_service test-545 STARTED 5
pgrp=$(slinitctl --system action test-545 group 2>&1)
echo "INFO: group [$pgrp], PID 1's [$(cut -d' ' -f5 /proc/1/stat)]"
assert_eq "$([ "$pgrp" != "$(cut -d' ' -f5 /proc/1/stat)" ] && echo own || echo shared)" "own" "an action has a process group of its own"
assert_contains "$(slinitctl --system action test-545 cleanup 2>&1)" "survived" "it can signal its group"
sleep 2
assert_service_state test-545 "STARTED" "and no shutdown began"
slinitctl --system stop test-545 > /dev/null 2>&1
rm -f /etc/slinit.d/test-545 /tmp/545-*.sh
test_summary
