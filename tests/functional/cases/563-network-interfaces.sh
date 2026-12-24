#!/bin/sh
# 563-network-interfaces: restrict-network-interfaces and
# bind-network-interface (systemd's RestrictNetworkInterfaces= and
# BindNetworkInterface=, since 4.24.0). Each service connects once to a
# listener of the test's own on 127.0.0.1 and writes what it read.

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
busybox --list | grep -qx nc || skip_case "busybox has no nc"
busybox --list | grep -qx ip || skip_case "busybox has no ip"

mkdir -p /run/563
busybox ip link set lo up
cat > /etc/563-connect.sh <<'EOF'
got=$(busybox nc -w 3 127.0.0.1 5630 < /dev/null 2> /dev/null)
echo "${got:-nothing}" > /run/563/$1
EOF
(while [ ! -e /run/563/end ]; do echo up | busybox nc -l -s 127.0.0.1 -p 5630; done) > /dev/null 2>&1 &
server=$!

# got NAME: start ni-NAME, wait for its answer and print it.
got() {
    slinitctl --system start "ni-$1" > /dev/null 2>&1
    n=0
    while [ ! -s "/run/563/$1" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
    cat "/run/563/$1" 2>/dev/null
}

n=0
until [ "$(busybox nc -w 3 127.0.0.1 5630 < /dev/null 2> /dev/null)" = up ] || [ "$n" -ge 50 ]; do sleep 0.1; n=$((n + 1)); done

assert_eq "$(got lo)" "up" "lo listed: the loopback is reached"
assert_eq "$(got notlo)" "nothing" "~lo: it is not"
assert_eq "$(got gone)" "nothing" "only an interface that is not there listed: no packet passes"
assert_eq "$(got bindlo)" "up" "bound to lo: the loopback is reached"

if busybox ip link add t563 type dummy 2> /dev/null || busybox ip link add t563 type bridge 2> /dev/null ||
    busybox ip link add t563 type veth peer name p563 2> /dev/null; then
    busybox ip link set t563 up
    assert_eq "$(got bindother)" "nothing" "bound to another interface: the loopback is not reached"
    # The interface goes while the service runs: its commands still run.
    slinitctl --system start ni-bindrun > /dev/null 2>&1
    busybox ip link del t563
    slinitctl --system reload-signal ni-bindrun > /dev/null 2>&1
    assert_eq "$(cat /run/563/bindreload 2>/dev/null)" "ran" "bound to an interface that went: the reload-command runs"
    slinitctl --system stop ni-bindrun > /dev/null 2>&1
    assert_eq "$(cat /run/563/bindstop 2>/dev/null)" "ran" "and the stop-command"
else
    echo "note: no second interface can be made here; bind to another interface not tried"
fi

slinitctl --system start ni-bindgone > /dev/null 2>&1
assert_eq "$([ $? -ne 0 ] && echo failed)" "failed" "an interface to bind to that is not there fails the start"
assert_eq "$(cat /run/563/bindgone 2>/dev/null)" "" "and the command did not run"

# The names are looked up at the start only: with lo under another name,
# the commands of the services started with ~lo do not reach it either.
slinitctl --system start ni-run > /dev/null 2>&1
slinitctl --system start ni-shot > /dev/null 2>&1
busybox ip link set lo down
if busybox ip link set lo name lo563 2> /dev/null; then
    busybox ip link set lo563 up
    n=0
    until [ "$(busybox nc -w 3 127.0.0.1 5630 < /dev/null 2> /dev/null)" = up ] || [ "$n" -ge 50 ]; do sleep 0.1; n=$((n + 1)); done
    assert_eq "$([ "$n" -lt 50 ] && echo up)" "up" "the loopback works under its new name"
    slinitctl --system reload-signal ni-run > /dev/null 2>&1
    assert_eq "$(cat /run/563/reload 2>/dev/null)" "nothing" "~lo, renamed since: not reached by the reload-command"
    slinitctl --system stop ni-run > /dev/null 2>&1
    assert_eq "$(cat /run/563/stop 2>/dev/null)" "nothing" "nor by the stop-command"
    slinitctl --system stop ni-shot > /dev/null 2>&1
    assert_eq "$(cat /run/563/shotstop 2>/dev/null)" "nothing" "nor by a oneshot's, in a cgroup made anew"
else
    busybox ip link set lo up
    echo "note: lo cannot be renamed here; commands after a rename not tried"
fi

echo > /run/563/end
kill $server 2> /dev/null
test_summary
