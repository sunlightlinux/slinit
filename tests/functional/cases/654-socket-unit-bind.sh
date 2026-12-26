#!/bin/sh
# Test: FreeBind= and BindToDevice= of a socket unit (4.25.0).
#
# test-654free listens on an address the machine does not have, with
# FreeBind=yes: it starts, and the port is open. test-654plain does the
# same without and fails. test-654dev is bound to lo (as root, with
# Transparent= and Mark=); test-654nodev names an interface that is not
# there, and is not started listening on every one instead.

# listening PORT: whether a TCP socket listens on it.
listening() {
    cat /proc/net/tcp /proc/net/tcp6 2>/dev/null |
        awk -v p=":$(printf '%04X' "$1")" '$4 == "0A" && substr($2, length($2) - 4) == p {n++} END {print n + 0}'
}

slinitctl --system start test-654free >/dev/null 2>&1
wait_for_service test-654free "STARTED" 10
assert_service_state test-654free "STARTED" "FreeBind=yes: started on an address that is not there"
assert_eq "$(listening 6541)" "1" "its port is open"
slinitctl --system start test-654plain >/dev/null 2>&1
assert_service_state test-654plain "STOPPED" "without it the start fails"

slinitctl --system start test-654dev >/dev/null 2>&1
wait_for_service test-654dev "STARTED" 10
assert_service_state test-654dev "STARTED" "BindToDevice=lo: started"
assert_eq "$(listening 6543)" "1" "its port is open"
out=$(slinitctl --system start test-654nodev 2>&1)
assert_service_state test-654nodev "STOPPED" "BindToDevice= an interface that is not there: not started ($out)"
assert_eq "$(listening 6544)" "0" "and its port is not open on the others"

slinitctl --system stop test-654free >/dev/null 2>&1
slinitctl --system stop test-654dev >/dev/null 2>&1
test_summary
