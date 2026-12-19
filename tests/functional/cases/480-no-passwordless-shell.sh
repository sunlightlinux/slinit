#!/bin/sh
# 480: the guest has no sulogin, so slinit.debug-shell gives no shell: one
# that asks for no password needs slinit.passwordless-shell too.

log=$(cat /run/slinit/catch-all.log 2>/dev/null)
echo "$log" | grep debug-shell
assert_contains "$log" "debug-shell: skipped: no sulogin" "the debug shell is refused"
assert_contains "$log" "slinit.passwordless-shell" "the message names the option"
assert_not_contains "$log" "debug-shell: enabled" "no shell is announced"
assert_service_state system-init STARTED "the boot went on"
test_summary
