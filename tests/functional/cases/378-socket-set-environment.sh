#!/bin/sh
# Test: socket-set-environment, and a .socket unit's
# ExecStartPost=systemctl set-environment (4.14.0).
#
# test-378-bus listens on /run/test-378.sock with
# socket-set-environment = SL378_BUS=unix:path=/run/test-378.sock: once
# slinit opens the socket the assignment is in the manager's environment,
# as setenv-global makes it. test-378-client depends on the bus and
# records the SL378_BUS it was started with; getallenv-global lists it.
#
# test-378u.socket (in /etc/systemd/system, from the .d fixture) has
# ExecStartPost=-/usr/bin/systemctl set-environment SL378_FOO=bar, which
# the translator turns into socket-set-environment: starting
# test-378u.service opens the socket and sets SL378_FOO, and
# test-378-late, started afterwards, sees it. Before 4.14.0 the
# ExecStartPost= was reported and dropped, and nothing set either.

cat > /run/test-378-rec <<'SH'
#!/bin/sh
# $1: the file to write; the variables it reports.
printf 'bus=%s foo=%s\n' "$SL378_BUS" "$SL378_FOO" > "$1.tmp"
mv "$1.tmp" "$1"
exec sleep 1000
SH
chmod +x /run/test-378-rec
rm -f /run/test-378.client /run/test-378.late

cat > /etc/slinit.d/test-378-bus <<'SVC'
type = process
command = /bin/sleep 1000
socket-listen = /run/test-378.sock
socket-set-environment = SL378_BUS=unix:path=/run/test-378.sock
SVC
cat > /etc/slinit.d/test-378-client <<'SVC'
type = process
command = /run/test-378-rec /run/test-378.client
depends-on: test-378-bus
SVC
cat > /etc/slinit.d/test-378-late <<'SVC'
type = process
command = /run/test-378-rec /run/test-378.late
SVC

# wait_file FILE: up to 5 s for FILE to appear.
wait_file() {
    _i=0
    while [ ! -s "$1" ] && [ $_i -lt 25 ]; do sleep 0.2; _i=$((_i + 1)); done
}

out=$(slinitctl --system getallenv-global 2>&1)
assert_not_contains "$out" "SL378_" "nothing set before the sockets are opened"

slinitctl --system start test-378-client >/dev/null 2>&1
wait_for_service test-378-client "STARTED" 10
assert_service_state test-378-bus "STARTED" "the bus started as the client's dependency"
assert_exit_code "test -S /run/test-378.sock" 0 "slinit opened the bus socket"
wait_file /run/test-378.client
assert_eq "$(cat /run/test-378.client 2>/dev/null)" "bus=unix:path=/run/test-378.sock foo=" \
    "the dependent was started with SL378_BUS from socket-set-environment"
out=$(slinitctl --system getallenv-global 2>&1)
assert_contains "$out" "SL378_BUS=unix:path=/run/test-378.sock" "getallenv-global lists SL378_BUS"
out=$(slinitctl --system show test-378-bus 2>&1)
assert_contains "$out" "SL378_BUS=unix:path=/run/test-378.sock" "show prints the assignment"

# The systemd pair.
slinitctl --system start test-378u >/dev/null 2>&1
wait_for_service test-378u "STARTED" 10
assert_service_state test-378u "STARTED" "the systemd service of the pair started"
assert_exit_code "test -S /run/test-378u.sock" 0 "its .socket unit's socket is open"
out=$(slinitctl --system getallenv-global 2>&1)
assert_contains "$out" "SL378_FOO=bar" "the .socket unit's systemctl set-environment was made"
slinitctl --system start test-378-late >/dev/null 2>&1
wait_for_service test-378-late "STARTED" 10
wait_file /run/test-378.late
assert_eq "$(cat /run/test-378.late 2>/dev/null)" "bus=unix:path=/run/test-378.sock foo=bar" \
    "a service started later sees both"

for s in test-378-late test-378-client test-378-bus test-378u; do
    slinitctl --system stop "$s" >/dev/null 2>&1
done
slinitctl --system unsetenv-global SL378_BUS >/dev/null 2>&1
slinitctl --system unsetenv-global SL378_FOO >/dev/null 2>&1
rm -f /etc/slinit.d/test-378-bus /etc/slinit.d/test-378-client /etc/slinit.d/test-378-late \
    /run/test-378-rec /run/test-378.client /run/test-378.late

test_summary
