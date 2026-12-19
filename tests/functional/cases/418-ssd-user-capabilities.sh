#!/bin/sh
# Test: slinit-start-stop-daemon and slinit-supervise-daemon give a daemon
# that is not root a capability (4.22).
#
# slinit-runner changes the user, so that it still has the privilege to
# narrow the bounding set and raise the ambient one. Before 4.22 the user
# was changed first and no such daemon started.

D=/tmp/418
rm -rf "$D"; mkdir -p "$D"
CAP=0000000000000400 # cap_net_bind_service

check() { # WHAT PID
	_st=$(tr '\t' ' ' < "/proc/$2/status")
	assert_contains "$_st" "Uid: 65534 65534 65534 65534" "$1: runs as nobody"
	assert_contains "$_st" "Gid: 65534 65534 65534 65534" "$1: with the group"
	assert_contains "$_st" "CapEff: $CAP" "$1: has the capability"
	assert_contains "$_st" "CapBnd: $CAP" "$1: and can get no other"
}

# wait_comm PID NAME: until the runner has become the daemon.
wait_comm() {
	_n=0
	until [ "$(cat "/proc/$1/comm" 2>/dev/null)" = "$2" ] || [ $_n -ge 50 ]; do
		sleep 0.1; _n=$((_n + 1))
	done
}

slinit-start-stop-daemon --start --background --make-pidfile --pidfile "$D/ssd.pid" \
	--chuid 65534:65534 --capabilities cap_net_bind_service --exec /bin/sleep -- 60
assert_eq "$?" "0" "start-stop-daemon: started"
_pid=$(cat "$D/ssd.pid" 2>/dev/null)
wait_comm "$_pid" sleep
check "start-stop-daemon" "$_pid"
slinit-start-stop-daemon --stop --pidfile "$D/ssd.pid" --retry 5
assert_eq "$?" "0" "start-stop-daemon: stopped"

slinit-supervise-daemon t418 --start --pidfile "$D/sup.pid" \
	--user 65534:65534 --capabilities cap_net_bind_service /bin/sleep -- 60
assert_eq "$?" "0" "supervise-daemon: started, with the program after the options"
_n=0
until [ -s "$D/sup.pid.daemon" ] || [ $_n -ge 50 ]; do sleep 0.1; _n=$((_n + 1)); done
_pid=$(cat "$D/sup.pid.daemon" 2>/dev/null)
wait_comm "$_pid" sleep
check "supervise-daemon" "$_pid"
slinit-supervise-daemon t418 --stop --pidfile "$D/sup.pid"
assert_eq "$?" "0" "supervise-daemon: stopped"

rm -rf "$D"
test_summary
