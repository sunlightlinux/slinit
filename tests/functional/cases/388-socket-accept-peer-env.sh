#!/bin/sh
# 388-socket-accept-peer-env — a socket-accept instance knows its peer:
# REMOTE_ADDR, REMOTE_PORT and SO_COOKIE in its environment, as systemd
# gives an Accept=yes instance, through slinit as PID 1 and slinit-inetd.
#
# REMOTE_PORT is checked against the kernel's own table: the instance
# looks its connection up in /proc/net/tcp by the listener's port and the
# port it was told, so a constant, the listener's own port or a
# byte-swapped one finds nothing. The service sets REMOTE_ADDR and
# REMOTE_PORT itself to values of its own: the connection's must win, or
# an instance would take them for its peer.

PORT_A=7861
PORT_B=7862
PORT_C=7863

cat > /tmp/test-388-handler.sh <<'EOF'
_l=$(printf '0100007F:%04X 0100007F:%04X' "$SL388_PORT" "${REMOTE_PORT:-0}")
_seen=no; grep -q "$_l" /proc/net/tcp && _seen=yes
echo "addr=$REMOTE_ADDR connection=$_seen cookie=$SO_COOKIE" >&"${SL388_FD:-1}"
EOF

mk() { # name port fds-mode fd listen
    cat > /etc/slinit.d/test-388$1 <<EOF
type = process
command = /bin/sh /tmp/test-388-handler.sh
environment = SL388_PORT=$2
environment += SL388_FD=$4
environment += REMOTE_ADDR=192.0.2.99
environment += REMOTE_PORT=1
socket-listen = $5
socket-accept = yes
socket-accept-fds = $3
EOF
}
mk a $PORT_A stdio 1 tcp:127.0.0.1:$PORT_A
mk b $PORT_B listen-fds 3 tcp:127.0.0.1:$PORT_B
_all="a b"

for _s in a b; do
    slinitctl --system start test-388$_s > /dev/null 2>&1
    _state=$(slinitctl --system status test-388$_s 2>/dev/null | awk '/^ *State:/ { print $2; exit }')
    assert_eq "$_state" "STARTED" "test-388$_s starts"
done

ask() { timeout 10 nc 127.0.0.1 "$1" < /dev/null 2>/dev/null | head -1; }

for _p in $PORT_A $PORT_B; do
    _reply=$(ask $_p)
    echo "INFO: port $_p: [$_reply]"
    assert_contains "$_reply" "addr=127.0.0.1 connection=yes cookie=" \
        "port $_p: REMOTE_ADDR and REMOTE_PORT are the client's, not the service's own"
done

# The cookie is the connection's: a number, and another one next time.
_c1=${_reply##*cookie=}
_reply=$(ask $PORT_B)
_c2=${_reply##*cookie=}
_TESTS_RUN=$((_TESTS_RUN + 1))
case "$_c1$_c2" in
    ''|*[!0-9]*) _ok=no ;;
    *) _ok=yes; [ -n "$_c1" ] && [ -n "$_c2" ] && [ "$_c1" != "$_c2" ] || _ok=no ;;
esac
if [ $_ok = yes ]; then
    echo "OK: SO_COOKIE is a number that differs between connections ($_c1, $_c2)"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: SO_COOKIE [$_c1] then [$_c2], want two different numbers"
fi

# An IPv4 client of an IPv6 listener is written as IPv4. Its socket is
# in /proc/net/tcp6, so only the address is checked here.
if [ -e /proc/net/if_inet6 ]; then
    mk c $PORT_C stdio 1 "tcp:[::]:$PORT_C"
    _all="a b c"
    slinitctl --system start test-388c > /dev/null 2>&1
    _reply=$(ask $PORT_C)
    echo "INFO: IPv6 listener: [$_reply]"
    assert_contains "$_reply" "addr=127.0.0.1 " "an IPv4 client of an IPv6 listener is 127.0.0.1, not ::ffff:127.0.0.1"
else
    echo "INFO: no IPv6 in this kernel; the IPv6 listener is not checked"
fi

for _s in $_all; do
    slinitctl --system --ignore-unstarted stop test-388$_s > /dev/null 2>&1
    slinitctl --system unload test-388$_s > /dev/null 2>&1
    rm -f /etc/slinit.d/test-388$_s
done
rm -f /tmp/test-388-handler.sh

test_summary
