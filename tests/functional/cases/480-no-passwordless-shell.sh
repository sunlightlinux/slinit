#!/bin/sh
# 480: the guest has no sulogin, so slinit.debug-shell gives no shell: one
# that asks for no password needs slinit.passwordless-shell too.

log=$(cat /run/slinit/catch-all.log 2>/dev/null)
echo "$log" | grep debug-shell
assert_contains "$log" "debug-shell: skipped: no sulogin" "the debug shell is refused"
assert_contains "$log" "slinit.passwordless-shell" "the message names the option"
assert_not_contains "$log" "debug-shell: enabled" "no shell is announced"
# Booted through the /sbin/init link, PID 1 is named "init" on this line.
case "$(cat /proc/1/comm)" in
    slinit|init) assert_eq ok ok "PID 1 went on" ;;
    *) assert_eq "$(cat /proc/1/comm)" "slinit" "PID 1 went on" ;;
esac
test_summary
