#!/bin/sh
# 634-journal-kmsg-writers: what a process writes to /dev/kmsg is logged
# under the name and the pid it gives, and the \xNN the kernel writes for
# a backslash and a non-ASCII letter are undone.

wait_for_service "boot" "STARTED" 15

# With the newline: the kernel holds a record without one back until the next
# message, in case that goes on with it.
printf '<30>probe634[4321]: caf\303\251 C:\\dir\n' > /dev/kmsg

_out=
_i=0
while [ "$_i" -lt 50 ]; do
    _out=$(slinit-journalctl -k -t probe634 2>/dev/null)
    [ -n "$_out" ] && break
    _i=$((_i + 1))
    sleep 0.2
done
_want=$(printf 'probe634[4321]: caf\303\251 C:\\dir')
assert_contains "$_out" "$_want" "the writer's name, pid and text"
assert_contains "$(slinit-journalctl -k -t probe634 -o export 2>/dev/null)" "SYSLOG_PID=4321" "SYSLOG_PID in the export"
assert_eq "$(slinit-journalctl -t kernel 2>/dev/null | grep -c probe634)" "0" "it is no entry of kernel's"

test_summary
