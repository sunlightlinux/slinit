#!/bin/sh
# 391-socket-accept-small-limits — rlimit-as, rlimit-data and
# rlimit-nproc of a socket-accept service bind each instance. Set on
# slinit-inetd, which cannot start under 64M of address space, they made
# the service fail. rlimit-nofile, one below the hard limit as the Go
# runtime sets it for itself, gets to the instance as well.

cat > /tmp/test-391-handler.sh <<'EOH'
while read -r l; do
    case "$l" in "Max address"*|"Max data"*|"Max processes"*|"Max stack"*|"Max open"*) echo "$l";; esac
done < /proc/self/limits
EOH

cat > /etc/slinit.d/test-391 <<'EOF2'
type = process
command = /bin/sh /tmp/test-391-handler.sh
socket-listen = tcp:127.0.0.1:7871
socket-accept = yes
rlimit-as = 67108864
rlimit-data = 33554432
rlimit-nproc = 1:2
rlimit-stack = 1048576:2097152
rlimit-nofile = 999:1000
EOF2

slinitctl --system start test-391 > /dev/null 2>&1
_state=$(slinitctl --system status test-391 2>/dev/null | awk '/^ *State:/ { print $2; exit }')
assert_eq "$_state" "STARTED" "the service starts"

_reply=$(timeout 10 nc 127.0.0.1 7871 < /dev/null 2>/dev/null | tr -s ' ')
echo "INFO: [$_reply]"
assert_contains "$_reply" "Max address space 67108864 67108864" "rlimit-as on the instance"
assert_contains "$_reply" "Max data size 33554432 33554432" "rlimit-data on the instance"
assert_contains "$_reply" "Max processes 1 2" "rlimit-nproc on the instance"
assert_contains "$_reply" "Max stack size 1048576 2097152" "rlimit-stack on the instance"
assert_contains "$_reply" "Max open files 999 1000" "rlimit-nofile on the instance"

# Why the program could not be run is not the client's business.
sed -e 's|^command = .*|command = /run/private/internal-name|' -e 's|:7871|:7872|' \
    /etc/slinit.d/test-391 > /etc/slinit.d/test-391b
slinitctl --system start test-391b > /dev/null 2>&1
_reply=$(timeout 10 nc 127.0.0.1 7872 < /dev/null 2>/dev/null)
assert_eq "[$_reply]" "[]" "the client of a missing program reads nothing"
slinitctl --system stop test-391b > /dev/null 2>&1
rm -f /etc/slinit.d/test-391b

slinitctl --system stop test-391 > /dev/null 2>&1
rm -f /etc/slinit.d/test-391 /tmp/test-391-handler.sh
test_summary
