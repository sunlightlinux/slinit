#!/bin/sh
# 578-private-net-ipc-apifs: what namespace-net and namespace-ipc
# (PrivateNetwork=, PrivateIPC=) show in /sys and /dev/mqueue (since
# 4.24.0). zz578n must find its own lo in /sys/class/net, keep every mount
# below /sys, not see the host's message queue in /dev/mqueue, and what it
# mounts must stay off the host. zz578s asks for a sandbox and a read-only
# /sys too. zz578h writes namespace-mount = no: the host's /sys, queues and
# mounts, as before 4.24.0.

[ -d /dev/mqueue ] || mkdir /dev/mqueue
_mq=no
if ! grep -q ' /dev/mqueue ' /proc/self/mountinfo; then
    mount -t mqueue mqueue /dev/mqueue 2>/dev/null && _mq=yes
fi
: > /dev/mqueue/zz578 2>/dev/null
[ -e /dev/mqueue/zz578 ] || echo "SKIP: no message queue can be made here; /dev/mqueue is not checked"
# The VM may have no interface but lo, which every namespace has: the
# host's gets an MTU a new one does not have.
_mtu=$(cat /sys/class/net/lo/mtu)
ip link set lo mtu 60578
mkdir -p /run/578/n /run/578/s /run/578/h

cat > /run/578/look <<'E2'
#!/bin/sh
d=$1
cat /sys/class/net/lo/mtu > "$d.mtu"
cut -d' ' -f5 /proc/self/mountinfo | grep '^/sys/' | sort -u > "$d.sub"
ls /dev/mqueue > "$d.mq" 2>/dev/null
awk '$5 == "/sys" { o = substr($6, 1, 2) } END { print o }' /proc/self/mountinfo > "$d.ro"
mount -t tmpfs tmpfs "$d" && : > "$d/mounted"
: > "$d.done"
E2
chmod 755 /run/578/look

for s in n s h; do
    {
        echo "type = scripted"
        echo "namespace-net = yes"
        echo "namespace-ipc = yes"
        echo "command = /run/578/look /run/578/$s"
        case $s in
        s) echo "private-devices = yes"; echo "protect-kernel-tunables = yes" ;;
        h) echo "namespace-mount = no" ;;
        esac
    } > /etc/slinit.d/zz578$s
    slinitctl --system start zz578$s > /dev/null 2>&1
    wait_for_service zz578$s STARTED 10
done

check() { # what, got, want
    _TESTS_RUN=$((_TESTS_RUN + 1))
    if [ "$2" = "$3" ]; then
        echo "OK: $1 ($2)"
    else
        _TESTS_FAILED=$((_TESTS_FAILED + 1))
        echo "FAIL: $1: got '$2', want '$3'"
    fi
}
words() { tr '\n' ' ' < "$1" 2>/dev/null; }

hostsub=$(cut -d' ' -f5 /proc/self/mountinfo | grep '^/sys/' | sort -u | tr '\n' ' ')
check "the host's lo is marked" "$(cat /sys/class/net/lo/mtu)" 60578
check "the host has mounts below /sys" "$([ -n "$hostsub" ] && echo yes)" yes

for s in n s; do
    check "zz578$s ran to its end" "$([ -e /run/578/$s.done ] && echo yes)" yes
    check "zz578$s sees its own lo in /sys/class/net" "$(cat /run/578/$s.mtu)" 65536
    check "zz578$s keeps the mounts below /sys" "$(words /run/578/$s.sub)" "$hostsub"
    if [ -e /dev/mqueue/zz578 ]; then
        check "zz578$s does not see the host's queue" "$(grep -c zz578 /run/578/$s.mq)" 0
    fi
    check "zz578$s's mount stayed off the host" "$([ -e /run/578/$s/mounted ] && echo seen || echo off)" off
done
check "/sys of zz578n is writable" "$(cat /run/578/n.ro)" rw
check "/sys of zz578s is read-only (protect-kernel-tunables)" "$(cat /run/578/s.ro)" ro

check "namespace-mount = no keeps the host's /sys" "$(cat /run/578/h.mtu)" 60578
check "namespace-mount = no mounts on the host" "$([ -e /run/578/h/mounted ] && echo seen || echo off)" seen

for s in n s h; do
    slinitctl --system stop zz578$s > /dev/null 2>&1
    rm -f /etc/slinit.d/zz578$s
done
umount /run/578/h 2>/dev/null
ip link set lo mtu "$_mtu"
rm -f /dev/mqueue/zz578
[ "$_mq" = yes ] && umount /dev/mqueue 2>/dev/null
rm -rf /run/578
test_summary
