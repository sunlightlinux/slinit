#!/bin/sh
# Test: a socket unit's DirectoryMode=, BindIPv6Only= and wildcard
# addresses, and the service's NonBlocking= (4.22.0).
#
# test-431.socket is shaped like rpcbind.socket: 0.0.0.0 and [::] on one port,
# with BindIPv6Only=ipv6-only, beside a Unix socket in a directory of its own.
# The IPv4 wildcard was opened for both families, so the second listener
# failed with the address in use and the service did not start. A kernel
# without IPv6 has only the IPv4 half to show: the [::] line is left out.

[ -e /proc/net/if_inet6 ] || sed -i '/\[::\]/d' /etc/systemd/system/test-431.socket 2>/dev/null
want=2
[ -e /proc/net/if_inet6 ] && want=3 || echo "  note: no IPv6 in this kernel, [::] not tested"

rm -rf /run/test-431-dir /run/test-431.out
slinitctl --system start test-431 >/dev/null 2>&1
wait_for_service test-431 "STARTED" 10
assert_service_state test-431 "STARTED" "the service with both wildcard addresses on one port started"
i=0
while [ ! -e /run/test-431.out ] && [ $i -lt 50 ]; do sleep 0.2; i=$((i + 1)); done

assert_eq "$(sed -n 's/^fds //p' /run/test-431.out)" "$want" "every listener was passed"
assert_eq "$(stat -c %a /run/test-431-dir 2>/dev/null)" "700" "DirectoryMode=0700 on the directory made for the socket"
# O_NONBLOCK is 04000 in /proc/PID/fdinfo's octal flags.
assert_eq "$(grep -c '^flags:.*4[0-7][0-7][0-7]$' /run/test-431.out)" "$want" "NonBlocking=yes: every listener is non-blocking"
# The IPv4 wildcard is an IPv4 socket: port 7431 is 1D07.
assert_eq "$(grep -c ' 00000000:1D07 00000000:0000 0A ' /proc/net/tcp)" "1" "0.0.0.0:7431 is an IPv4 listener"
[ "$want" = 3 ] && assert_eq "$(grep -c ':1D07 .* 0A ' /proc/net/tcp6)" "1" "[::]:7431 is the one IPv6 listener"

slinitctl --system stop test-431 >/dev/null 2>&1
test_summary
