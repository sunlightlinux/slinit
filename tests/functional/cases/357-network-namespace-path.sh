#!/bin/sh
# 357-network-namespace-path: systemd's NetworkNamespacePath= (since 4.6.0).
# zz357h holds a fresh network namespace (namespace-net = yes); zz357j
# joins it through /proc/PID/ns/net. zz357j must be in zz357h's namespace
# and not PID 1's, its /sys/class/net must list only that namespace's lo,
# and what is mounted below /sys (securityfs, cgroup2, ...) must still be
# mounted there. A path to an
# IPC namespace is refused: the start fails instead of running unjoined.
# zz357i joins the holder's IPC namespace the same way (ipc-namespace-path).

cat > /etc/slinit.d/zz357h <<'SVC'
type = process
namespace-net = yes
namespace-ipc = yes
command = /bin/sleep 1000
SVC
slinitctl --system start zz357h > /dev/null 2>&1
wait_for_service zz357h STARTED 10
hpid=$(slinitctl --system status zz357h 2>/dev/null | awk '/PID:/ { print $2; exit }')
rm -f /run/357-*

cat > /etc/slinit.d/zz357j <<SVC
type = scripted
network-namespace-path = /proc/$hpid/ns/net
command = /bin/sh -c "readlink /proc/self/ns/net > /run/357-ns; ls /sys/class/net > /run/357-ifs; cut -d' ' -f5 /proc/self/mountinfo | grep '^/sys/' | sort > /run/357-sub"
SVC
cat > /etc/slinit.d/zz357i <<SVC
type = scripted
ipc-namespace-path = /proc/$hpid/ns/ipc
command = /bin/sh -c "readlink /proc/self/ns/ipc > /run/357-ipc"
SVC
slinitctl --system start zz357j > /dev/null 2>&1
slinitctl --system start zz357i > /dev/null 2>&1
sleep 1

_TESTS_RUN=$((_TESTS_RUN + 5))
wipc=$(readlink /proc/$hpid/ns/ipc)
gipc=$(cat /run/357-ipc 2>/dev/null)
if [ -n "$gipc" ] && [ "$gipc" = "$wipc" ] && [ "$gipc" != "$(readlink /proc/1/ns/ipc)" ]; then
    echo "OK: ipc-namespace-path joined the holder's IPC namespace ($gipc)"
else
    echo "FAIL: ipc ns got='$gipc' want='$wipc': $(slinitctl --system status zz357i 2>&1 | tail -3)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
want=$(readlink /proc/$hpid/ns/net)
host=$(readlink /proc/1/ns/net)
got=$(cat /run/357-ns 2>/dev/null)
if [ -n "$hpid" ] && [ -n "$got" ] && [ "$got" = "$want" ] && [ "$got" != "$host" ]; then
    echo "OK: the service joined the holder's network namespace ($got)"
else
    echo "FAIL: ns got='$got' want='$want' host='$host' (holder pid '$hpid'): $(slinitctl --system status zz357j 2>&1 | tail -3)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

ifs=$(tr '\n' ' ' < /run/357-ifs 2>/dev/null)
if [ "$ifs" = "lo " ]; then
    echo "OK: /sys/class/net shows the namespace's interfaces (lo only)"
else
    echo "FAIL: /sys/class/net in the service: '$ifs' (host: $(ls /sys/class/net | tr '\n' ' '))"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

hostsub=$(cut -d' ' -f5 /proc/self/mountinfo | grep '^/sys/' | sort | tr '\n' ' ')
svcsub=$(tr '\n' ' ' < /run/357-sub 2>/dev/null)
if [ -n "$hostsub" ] && [ "$svcsub" = "$hostsub" ]; then
    echo "OK: the mounts below /sys were kept ($svcsub)"
else
    echo "FAIL: below /sys: service '$svcsub', host '$hostsub'"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

cat > /etc/slinit.d/zz357bad <<'SVC'
type = scripted
network-namespace-path = /proc/1/ns/ipc
command = /bin/sh -c "echo ran > /run/357-bad"
SVC
slinitctl --system start zz357bad > /dev/null 2>&1
sleep 1
if [ ! -e /run/357-bad ]; then
    echo "OK: a path to an IPC namespace fails the start"
else
    echo "FAIL: the service ran with a non-network namespace path"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

for n in zz357j zz357i zz357bad zz357h; do
    slinitctl --system stop $n > /dev/null 2>&1
    rm -f /etc/slinit.d/$n
done
rm -f /run/357-*
test_summary
