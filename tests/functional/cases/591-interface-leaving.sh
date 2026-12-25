#!/bin/sh
# 591-interface-leaving: what the kernel lets a service do that has
# bind-network-interface or restrict-network-interfaces (since 4.24.0), as
# slinit-service(5) tells it. Each service sends one packet with
# test-net-iface; a watcher outside notes the interface each packet left by.
# A check that fails after a new kernel means that the man page is to change.

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
[ -x /usr/bin/test-net-iface ] || skip_case "no test-net-iface in the image"
for m in dummy af_packet vrf; do
    KO=/lib/slinit-test-modules/$m.ko
    [ -f "$KO" ] || skip_case "no $m.ko in the image (unsquashfs or 7z when it was built)"
    insmod "$KO" 2>/tmp/591.insmod || skip_case "$m.ko does not load: $(cat /tmp/591.insmod)"
done

mkdir -p /run/591
chmod 1777 /run/591
busybox ip link set lo up
for n in 1 2 3; do
    busybox ip link add "d$n" type dummy
    busybox ip link set "d$n" up
    busybox ip addr add "10.59.$n.1/24" dev "d$n"
    busybox ip -6 addr add "fd59:$n::1/64" dev "d$n"
done
/usr/bin/test-net-iface watch > /run/591/left 2>&1 &
watcher=$!
n=0
until grep -q watching /run/591/left || [ "$n" -ge 50 ]; do sleep 0.1; n=$((n + 1)); done

# left TOKEN: the interfaces the packet left by, or "none".
left() {
    sleep 0.2
    l=$(sed -n "s/ $1\$//p" /run/591/left | tr '\n' ' ')
    echo "${l:-none}" | sed 's/ $//'
}

# try NAME HOW DEST IFACE SETTINGS...: a service with the settings sends a
# packet; prints what the send said and where the packet left.
try() {
    name=$1 how=$2 dest=$3 iface=$4
    shift 4
    {
        echo "type = scripted"
        echo "cgroup = /sys/fs/cgroup/slinit/591-$name"
        echo "command = /bin/sh -c \"/usr/bin/test-net-iface send $how $dest $iface $name > /run/591/$name 2>&1\""
        for s in "$@"; do echo "$s"; done
    } > "/etc/slinit.d/n591-$name"
    slinitctl --system start "n591-$name" > "/tmp/591.$name" 2>&1 || cat "/tmp/591.$name"
    echo "$(cat "/run/591/$name" 2>/dev/null), left by $(left "$name")"
}

bind1="bind-network-interface = d1"
only1="restrict-network-interfaces = d1"
nobody="run-as = nobody"
raw="capability-bounding-set = cap_net_raw"

# Without the settings, so that the packets below can leave by d2 at all.
assert_eq "$(try free4 udp4 10.59.2.9 d2)" "sent, left by d2" "no setting: IPv4 leaves by the interface the packet names"
assert_eq "$(try free6 udp6 fd59:2::9 d2)" "sent, left by d2" "no setting: IPv6 too"

# bind-network-interface.
assert_eq "$(try b4 udp4 10.59.2.9 - "$bind1" "$nobody")" "sent, left by d1" "bound: IPv4 to an address behind d2 leaves by d1"
assert_eq "$(try b4info udp4 10.59.2.9 d2 "$bind1" "$nobody")" "sent, left by d2" "bound, no capability: an IPv4 datagram that names d2 leaves by d2"
assert_eq "$(try b4raw raw4 10.59.2.9 d2 "$bind1" "$raw")" "sent, left by d2" "bound: so does a raw IPv4 packet"
assert_eq "$(try b6 udp6 fd59:1::9 - "$bind1" "$nobody")" "sent, left by d1" "bound: IPv6 leaves by d1"
assert_eq "$(try b6far udp6 fd59:2::9 - "$bind1" "$nobody")" "ENETUNREACH, left by none" "bound: IPv6 to an address behind d2 has no route"
assert_eq "$(try b6info udp6 fd59:2::9 d2 "$bind1" "$nobody")" "EINVAL, left by none" "bound: IPv6 may not name d2"
assert_eq "$(try b6raw raw6 fd59:2::9 d2 "$bind1" "$raw")" "EINVAL, left by none" "bound: nor may raw IPv6"
assert_eq "$(try b4re rebind4 10.59.2.9 d2 "$bind1" "$nobody")" "EPERM, left by none" "bound, no capability: the socket cannot be bound to d2"
assert_eq "$(try b4recap rebind4 10.59.2.9 d2 "$bind1" "$raw")" "sent, left by d2" "bound, CAP_NET_RAW: it can"

# restrict-network-interfaces beside it.
assert_eq "$(try br4 udp4 10.59.1.9 - "$bind1" "$only1" "$nobody")" "sent, left by d1" "bound and restricted: d1 is reached"
assert_eq "$(try br4info udp4 10.59.2.9 d2 "$bind1" "$only1" "$nobody")" "EPERM, left by none" "bound and restricted: a datagram that names d2 is dropped"
assert_eq "$(try br4raw raw4 10.59.2.9 d2 "$bind1" "$only1" "$raw")" "EPERM, left by none" "bound and restricted: a raw IPv4 packet too"
assert_eq "$(try br4re rebind4 10.59.2.9 d2 "$bind1" "$only1" "$raw")" "EPERM, left by none" "bound and restricted: so is one of a socket bound to d2"
assert_eq "$(try r6info udp6 fd59:2::9 d2 "$only1" "$nobody")" "EPERM, left by none" "restricted: IPv6 is dropped"
assert_eq "$(try r6raw raw6 fd59:2::9 d2 "$only1" "$raw")" "EPERM, left by none" "restricted: raw IPv6 too"

# Packet sockets. AF_NETLINK is in the list because the probe looks the
# interface up with it: without it that fails first, with the same error.
assert_eq "$(try pfree packet 10.59.2.9 d2 "$raw")" "sent, left by d2" "no setting: a packet socket sends over d2"
assert_eq "$(try prestrict packet 10.59.2.9 d2 "$only1" "$raw")" "sent, left by d2" "restricted, CAP_NET_RAW: a packet socket still does"
assert_eq "$(try pfamily packet 10.59.2.9 d2 "$only1" "$raw" "restrict-address-families = AF_NETLINK AF_INET AF_INET6")" \
    "EAFNOSUPPORT, left by none" "with restrict-address-families and no AF_PACKET there is none"
assert_eq "$(try pfamily2 packet 10.59.2.9 d2 "$only1" "$raw" "restrict-address-families = AF_NETLINK AF_INET AF_INET6 AF_PACKET")" \
    "sent, left by d2" "and it is AF_PACKET that is missing: with it in the list the packet is sent"
assert_eq "$(try pnocap packet 10.59.2.9 d2 "$only1" "$nobody")" "EPERM, left by none" "nor without CAP_NET_RAW"
cat > /etc/slinit.d/n591-reads <<'EOS'
type = process
cgroup = /sys/fs/cgroup/slinit/591-reads
restrict-network-interfaces = d1
command = /bin/sh -c "exec /usr/bin/test-net-iface watch > /run/591/reads 2>&1"
EOS
slinitctl --system start n591-reads > /dev/null 2>&1
n=0
until grep -q watching /run/591/reads 2>/dev/null || [ "$n" -ge 50 ]; do sleep 0.1; n=$((n + 1)); done
/usr/bin/test-net-iface send udp4 10.59.2.9 - seen > /dev/null
sleep 0.3
assert_contains "$(cat /run/591/reads)" "d2 seen" "restricted: a packet socket reads what passes over d2"
slinitctl --system stop n591-reads > /dev/null 2>&1

# A VRF, v591, with d3 in it: its packets pass over both.
made=$(/usr/bin/test-net-iface vrf v591 591)
assert_eq "$made" "" "a VRF is made"
busybox ip link set v591 up
busybox ip link set d3 master v591
busybox ip link set d3 up
vrf="bind-network-interface = v591"
assert_eq "$(try v4 udp4 10.59.3.9 - "$vrf" "$nobody" | sed 's/v591 d3/d3/')" "sent, left by d3" "bound to a VRF: d3 is reached"
assert_eq "$(try v4info udp4 10.59.2.9 d2 "$vrf" "$nobody")" "sent, left by d2" "bound to a VRF: a datagram that names d2 leaves it"
assert_eq "$(try v4only udp4 10.59.3.9 - "$vrf" "restrict-network-interfaces = v591" "$nobody")" "EPERM, left by none" "only the VRF listed: d3 is not reached"
assert_eq "$(try v4onlyd udp4 10.59.3.1 - "$vrf" "restrict-network-interfaces = d3" "$nobody" | cut -d, -f1)" "EPERM" "only d3 listed: the VRF's own address is not reached"
assert_eq "$(try v4own udp4 10.59.3.1 - "$vrf" "restrict-network-interfaces = v591 d3" "$nobody" | cut -d, -f1)" "sent" "both listed: it is"
assert_eq "$(try v4both udp4 10.59.3.9 - "$vrf" "restrict-network-interfaces = v591 d3" "$nobody" | sed 's/v591 d3/d3/')" "sent, left by d3" "both listed: d3 is reached"
assert_eq "$(try v4binfo udp4 10.59.2.9 d2 "$vrf" "restrict-network-interfaces = v591 d3" "$nobody")" "EPERM, left by none" "both listed: a datagram that names d2 is dropped"

# A network namespace of the service's own: lo is the same there.
cat > /etc/slinit.d/n591-ownlo <<'EOS'
type = scripted
cgroup = /sys/fs/cgroup/slinit/591-ownlo
namespace-net = yes
restrict-network-interfaces = lo
command = /bin/sh -c "/usr/bin/test-net-iface send udp4 127.0.0.1 - ownlo > /run/591/ownlo 2>&1"
EOS
slinitctl --system start n591-ownlo > /dev/null 2>&1
assert_eq "$(cat /run/591/ownlo 2>/dev/null)" "sent" "namespace-net and lo listed: its loopback works"
assert_not_contains "$(slinit-check -d /etc/slinit.d n591-ownlo 2>&1)" "beside namespace-net" "and slinit-check has nothing to say"
sed 's/= lo$/= lo d1/; s/ownlo/ownd1/g' /etc/slinit.d/n591-ownlo > /etc/slinit.d/n591-ownd1
assert_contains "$(slinit-check -d /etc/slinit.d n591-ownd1 2>&1)" "restrict-network-interfaces = d1 beside namespace-net" \
    "another interface beside namespace-net is warned about"

kill $watcher 2>/dev/null
test_summary
