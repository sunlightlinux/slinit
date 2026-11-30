#!/bin/sh
# 372-socket-bind: socket-bind-allow / socket-bind-deny (systemd's
# SocketBindAllow= / SocketBindDeny=, since 4.10.0). sb-svc may bind TCP
# port 8080 and nothing else: its listener there runs, the one on TCP 9090
# and the UDP one on 8080 are refused with EPERM. The filter is on the
# service's cgroup: the test's own shell still binds 9090.

if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "cgroup v2 not present"
fi
busybox nc --help > /dev/null 2>&1 || [ $? -ne 127 ] || skip_case "no nc"
busybox --list | grep -qx nc || skip_case "busybox has no nc: $(busybox --list | grep -E "httpd|telnetd|udhcpd|ntpd|tftpd|inetd|fakeidentd|ftpd|dnsd|udpsvd|tcpsvd|syslogd|socat|ssl" | tr "\n" " ")"

cat > /etc/372-binds.sh <<'EOF'
mkdir -p /run/372
busybox nc -l -p 8080 > /dev/null 2> /run/372/tcp8080 &
busybox nc -l -p 9090 > /dev/null 2> /run/372/tcp9090 &
busybox nc -u -l -p 8080 > /dev/null 2> /run/372/udp8080 &
sleep 1
echo done > /run/372/done
exec sleep 600
EOF

slinitctl --system start sb-svc > /dev/null 2>&1
wait_for_service sb-svc STARTED 10
n=0
while [ ! -e /run/372/done ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /run/372/tcp8080 2>/dev/null)" "" "the allowed bind (tcp:8080) went through"
assert_eq "$(grep -c 'not permitted' /run/372/tcp9090 2>/dev/null)" "1" "a bind to tcp:9090 was refused with EPERM"
assert_eq "$(grep -c 'not permitted' /run/372/udp8080 2>/dev/null)" "1" "a UDP bind to 8080 was refused"

busybox nc -l -p 9090 > /dev/null 2> /tmp/372-host &
hp=$!
sleep 0.5
assert_eq "$(kill -0 $hp 2>/dev/null && echo listening || cat /tmp/372-host)" "listening" "outside the service, tcp:9090 binds"
kill $hp 2>/dev/null

slinitctl --system stop sb-svc > /dev/null 2>&1
test_summary
