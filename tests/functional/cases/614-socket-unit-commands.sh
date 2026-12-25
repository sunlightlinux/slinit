#!/bin/sh
# 614: the commands of a service's sockets: a .socket unit's ExecStartPre=,
# ExecStartPost= and ExecStopPost=, and socket-pre-start-command and the like
# of a slinit description.

key() { slinitctl --system show "$1" 2> /dev/null | sed -n "s/^$2=//p"; }
# until CMD... : up to 20 s for it to succeed
until_ok() { n=0; until "$@"; do n=$((n + 1)); [ "$n" -ge 200 ] && return 1; sleep 0.1; done; }
said() { [ -e /tmp/614-u ] && tr "\n" "," < /tmp/614-u | sed "s/ *,/,/g"; }
says() { [ "$(said)" = "$1" ]; }

# As root, though the service has a user, and without its environment.
slinitctl --system start test-614u > /dev/null 2>&1
up="pre 0,post 0 open,"
until_ok says "$up"
assert_eq "$(said)" "$up" "ExecStartPre= before the socket is there, ExecStartPost= after"
assert_eq "$(key test-614u State)" STARTED "a failing ExecStartPre=- does not fail the start"

# A restart by itself keeps the socket, and runs none of them.
pid=$(key test-614u MainPID)
kill -9 "$pid"
other() { p=$(key test-614u MainPID); [ "${p:-0}" -gt 0 ] && [ "$p" != "$pid" ]; }
until_ok other
assert_eq "$(said)" "$up" "nothing is run by a restart"

slinitctl --system stop test-614u > /dev/null 2>&1
until_ok says "${up}stop 0,"
assert_eq "$(said)" "${up}stop 0," "ExecStopPost= after the socket has gone"

# The socket is not opened after a failed socket-pre-start-command.
slinitctl --system start test-614f > /dev/null 2>&1
assert_eq "$(slinitctl --system is-failed test-614f > /dev/null 2>&1 && echo failed)" failed "socket-pre-start-command fails the start"
assert_eq "$([ -e /run/test-614f.sock ] || [ -e /tmp/614-f ] || echo none)" none "no socket, and nothing to run after it"

# A stop ends a command that hangs, and the service does not wait for it.
slinitctl --system start test-614h > /dev/null 2>&1
assert_eq "$(key test-614h State)" STARTED "started while its socket-post-start-command runs"
until_ok [ -e /tmp/614-h ]
slinitctl --system stop test-614h > /dev/null 2>&1
assert_eq "$(key test-614h State)" STOPPED "stopped with it"

rm -f /tmp/614-*
test_summary
