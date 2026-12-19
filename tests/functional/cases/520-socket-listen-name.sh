#!/bin/sh
# Test: a host name in socket-listen is looked up without holding up the
# rest of slinit (4.23.0). The DNS server here, a UDP port of another
# service that never answers, kept every start, stop and slinitctl command
# waiting until the resolver gave up.

[ -e /etc/resolv.conf ] && cp /etc/resolv.conf /run/t520.resolv
ip link set lo up 2>/dev/null || ifconfig lo up 2>/dev/null
printf '%s\n' 'type = process' 'command = /bin/sleep 600' \
	'socket-listen = udp:127.0.0.1:53' > /etc/slinit.d/test-520dns
printf '%s\n' 'type = process' 'command = /bin/sleep 600' \
	'socket-listen = tcp:t520.invalid.:7520' > /etc/slinit.d/test-520named
printf '%s\n' 'type = internal' > /etc/slinit.d/test-520other
slinitctl --system start test-520dns >/dev/null 2>&1
wait_for_service test-520dns STARTED 10 || skip_case "no port for the DNS server"
echo 'nameserver 127.0.0.1' > /etc/resolv.conf

slinitctl --system --no-wait start test-520named >/dev/null 2>&1
t0=$(cut -d. -f1 /proc/uptime)
slinitctl --system start test-520other >/dev/null 2>&1
t=$(($(cut -d. -f1 /proc/uptime) - t0))
echo "INFO: another service started in $t s"
assert_service_state test-520named "STARTING" "the service waits for its name"
assert_service_state test-520other "STARTED" "another service starts"
assert_eq "$([ $t -le 3 ] && echo yes)" "yes" "it does not wait for the look-up"
slinitctl --system stop test-520named >/dev/null 2>&1
wait_for_service test-520named STOPPED 5
assert_service_state test-520named "STOPPED" "a stop ends the look-up"

slinitctl --system stop test-520dns >/dev/null 2>&1
slinitctl --system stop test-520other >/dev/null 2>&1
rm -f /etc/slinit.d/test-520*
if [ -e /run/t520.resolv ]; then cp /run/t520.resolv /etc/resolv.conf; else rm -f /etc/resolv.conf; fi

test_summary
