#!/bin/sh
# Test: FreeBind= and BindToDevice= of a socket unit (4.25.0).
#
# test-654free listens on an address the machine does not have, with
# FreeBind=yes: it starts, and the port is open. test-654plain does the
# same without and fails. test-654dev is bound to lo and also has
# Transparent= and Mark= (only that the start takes them is seen here);
# test-654other is bound to a dummy interface, so its port listens but a
# connection over lo is not taken; test-654nodev names an interface that
# is not there, and is not started listening on every one instead.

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

# connects PORT: whether a TCP connection to 127.0.0.1:PORT is accepted.
connects() {
    echo | timeout 5 nc -w 2 127.0.0.1 "$1" >/dev/null 2>&1
}

assert_exit_code "connects 6543" 0 "bound to lo, a connection over lo is taken"

# The port of a socket bound elsewhere listens and refuses lo: that the
# device is really set on the socket.
ip link set lo up 2>/dev/null
if ip link show dummy654 >/dev/null 2>&1 ||
    { insmod /lib/slinit-test-modules/dummy.ko numdummies=0 2>/tmp/654.insmod
      ip link add dummy654 type dummy 2>>/tmp/654.insmod; }; then
    ip link set dummy654 up
    slinitctl --system start test-654other >/dev/null 2>&1
    wait_for_service test-654other "STARTED" 10
    assert_eq "$(listening 6545)" "1" "BindToDevice= another interface: the port listens"
    assert_exit_code "connects 6545" 1 "and a connection over lo is not taken"
    slinitctl --system stop test-654other >/dev/null 2>&1
    ip link del dummy654
    _dummy=yes
else
    _dummy="no dummy interface: $(cat /tmp/654.insmod 2>/dev/null)"
fi

slinitctl --system stop test-654free >/dev/null 2>&1
slinitctl --system stop test-654dev >/dev/null 2>&1
if [ "$_dummy" != yes ] && [ "$_TESTS_FAILED" -eq 0 ]; then
    skip_case "the BindToDevice= check on another interface did not run (the others passed): $_dummy"
fi
test_summary
