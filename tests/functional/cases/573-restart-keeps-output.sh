#!/bin/sh
# Test: a service that writes 60000 bytes and exits, restarted at once each
# time, has all of its output in its logfile, one run after the other.
#
# Up to 4.23.1 the next start closed the pipe of the run before with what
# the log reader had not taken yet still in it.

L=/run/573.log
rm -f "$L"
printf '%s\n' 'type = process' \
    'command = /bin/sh -c "echo begin; yes 2>/dev/null | head -c 60000; echo end"' \
    "logfile = $L" 'log-timestamp = iso8601' 'log-read-buffer-size = 512' \
    'restart = yes' 'restart-delay = 0' \
    'restart-limit-count = 3' 'restart-limit-interval = 3600' > /etc/slinit.d/test-573

slinitctl --system start test-573 >/dev/null 2>&1
_i=0
while [ "$(grep -c ' end$' "$L" 2>/dev/null)" != 4 ] && [ $_i -lt 60 ]; do
    sleep 1
    _i=$((_i + 1))
done
wait_for_service test-573 STOPPED 10
assert_eq "$(grep -c ' begin$' "$L")" 4 "the service ran four times"
assert_eq "$(grep -c ' end$' "$L")" 4 "the last line of each run is there"
assert_eq "$(grep -c ' y$' "$L")" 120000 "and so is every line between"
assert_eq "$(sed 's/.* //' "$L" | uniq | tr '\n' ' ')" "begin y end begin y end begin y end begin y end " "the runs do not mix"
test_summary
