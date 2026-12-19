#!/bin/sh
# 438-socket-bind-unspec: the kernel binds an IPv4 socket given an
# AF_UNSPEC address with 0.0.0.0 as if it were an AF_INET one, so
# socket-bind-deny judges it too (since 4.22.0). su-svc may bind TCP port
# 8438 and nothing else: 9438 is refused by either spelling, 8438 is bound
# by either. Outside the service the AF_UNSPEC bind to 9438 goes through,
# so it is the filter that refuses it.

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
[ -x /usr/bin/test-bind-unspec ] || skip_case "no test-bind-unspec in the image"

cat > /etc/438-binds.sh <<'EOF'
mkdir -p /run/438
for port in 8438 9438; do
    for fam in inet unspec; do
        /usr/bin/test-bind-unspec $fam $port > /run/438/$fam-$port 2>&1
    done
done
EOF

assert_eq "$(/usr/bin/test-bind-unspec unspec 9438)" "bound" "outside the service, an AF_UNSPEC bind to 9438 goes through"

slinitctl --system start su-svc > /dev/null 2>&1
wait_for_service su-svc STARTED 10
assert_eq "$(cat /run/438/inet-8438 2>/dev/null)" "bound" "the allowed port binds"
assert_eq "$(cat /run/438/unspec-8438 2>/dev/null)" "bound" "the allowed port binds with AF_UNSPEC"
assert_eq "$(cat /run/438/inet-9438 2>/dev/null)" "EPERM" "another port is refused"
assert_eq "$(cat /run/438/unspec-9438 2>/dev/null)" "EPERM" "another port is refused with AF_UNSPEC too"

slinitctl --system stop su-svc > /dev/null 2>&1
test_summary
