#!/bin/sh
# 385-socket-accept-listen-fds — socket-accept-fds = listen-fds end to
# end under slinit as PID 1: a real TCP connection reaches a
# per-connection instance as file descriptor 3, with LISTEN_FDS=1,
# LISTEN_PID the instance's OWN pid and LISTEN_FDNAMES the listener's
# socket-fdname (or "connection"), as systemd hands an Accept=yes
# instance its connection.
#
# The handler answers on fd 3 only. With the connection on stdio
# instead (the default, socket-accept-fds = stdio, or the option not
# reaching slinit-inetd), fd 3 is not open in the instance and nothing
# comes back; LISTEN_PID is compared with $$ in the instance and with
# the helper's pid, so a LISTEN_PID left at the helper's value fails.
# The instance's stdout is the service's, never the connection: its
# "on-stdout" line must not reach the peer.

PORT_A=7851
PORT_B=7852

cat > /tmp/test-385-handler.sh <<'EOF'
p=pid-not-self; [ "$LISTEN_PID" = "$$" ] && p=pid-self
echo "$LISTEN_PID" > /tmp/test-385-listen-pid.$SL385_TAG
echo "fds=$LISTEN_FDS names=$LISTEN_FDNAMES $p" >&3
echo on-stdout
read l <&3
echo "got $l" >&3
EOF

cat > /etc/slinit.d/test-385a <<EOF
type = process
command = /bin/sh /tmp/test-385-handler.sh
environment = SL385_TAG=a
socket-listen = tcp:127.0.0.1:$PORT_A
socket-accept = yes
socket-accept-fds = listen-fds
socket-fdname = web385
EOF

cat > /etc/slinit.d/test-385b <<EOF
type = process
command = /bin/sh /tmp/test-385-handler.sh
environment = SL385_TAG=b
socket-listen = tcp:127.0.0.1:$PORT_B
socket-accept = yes
socket-accept-fds = listen-fds
EOF

for _s in a b; do
    slinitctl --system start test-385$_s > /dev/null 2>&1
    _state=$(slinitctl --system status test-385$_s 2>/dev/null | awk '/^ *State:/ { print $2; exit }')
    assert_eq "$_state" "STARTED" "test-385$_s starts"
done

# The supervised process is slinit-inetd, told --fds=listen-fds.
_helper=$(slinitctl --system status test-385a 2>/dev/null | awk '/^ *PID:/ { print $2; exit }')
_cmd=$(tr '\0' ' ' < /proc/${_helper:-0}/cmdline 2>/dev/null)
echo "INFO: supervised process $_helper: $_cmd"
assert_contains "$_cmd" "slinit-inetd --fds=listen-fds -- /bin/sh /tmp/test-385-handler.sh" \
    "the helper runs with --fds=listen-fds before the command"

# The connection, named after socket-fdname.
_reply=$(printf 'ping\n' | timeout 10 nc 127.0.0.1 $PORT_A 2>/dev/null)
echo "INFO: reply A=[$(echo "$_reply" | tr '\n' '|')]"
assert_eq "$(echo "$_reply" | sed -n 1p)" "fds=1 names=web385 pid-self" \
    "fd 3 carries the connection, with LISTEN_FDS=1, the socket-fdname and LISTEN_PID = the instance's pid"
assert_eq "$(echo "$_reply" | sed -n 2p)" "got ping" "the instance reads the peer's data from fd 3"
assert_not_contains "$_reply" "on-stdout" "the instance's stdout is not the connection"

_lpid=$(cat /tmp/test-385-listen-pid.a 2>/dev/null)
echo "INFO: LISTEN_PID in the instance: $_lpid, helper: $_helper"
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -n "$_lpid" ] && [ "$_lpid" != "$_helper" ]; then
    echo "OK: LISTEN_PID is not the helper's pid"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: LISTEN_PID [$_lpid] is empty or the helper's [$_helper]"
fi

# Without socket-fdname the connection is called "connection", as
# systemd names an Accept=yes connection.
_reply=$(printf 'pong\n' | timeout 10 nc 127.0.0.1 $PORT_B 2>/dev/null)
echo "INFO: reply B=[$(echo "$_reply" | tr '\n' '|')]"
assert_eq "$(echo "$_reply" | sed -n 1p)" "fds=1 names=connection pid-self" \
    "an unnamed listener's connection is called connection"
assert_eq "$(echo "$_reply" | sed -n 2p)" "got pong" "the second service's instance reads fd 3 too"

_state=$(slinitctl --system status test-385a 2>/dev/null | awk '/^ *State:/ { print $2; exit }')
assert_eq "$_state" "STARTED" "the service survives its instances exiting"

for _s in a b; do
    slinitctl --system --ignore-unstarted stop test-385$_s > /dev/null 2>&1
    slinitctl --system unload test-385$_s > /dev/null 2>&1
    rm -f /etc/slinit.d/test-385$_s /tmp/test-385-listen-pid.$_s
done
rm -f /tmp/test-385-handler.sh

test_summary
