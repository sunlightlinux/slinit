#!/bin/sh
# 389-private-users — private-users (systemd's PrivateUsers=) under PID 1.
#
# The service runs in a user namespace that maps root and its own ids
# to themselves. Being uid 0 there must be worth nothing outside: the
# discriminating check is a file only uid 1234 may read, which the same
# root service reads without the setting. Asserting the uid alone would
# pass with no namespace at all.

if [ ! -e /proc/self/ns/user ]; then
    echo "SKIP: no user namespaces in this kernel"
    exit 77
fi

W=/tmp/test-389
mkdir -p $W/out
chmod 755 $W
chmod 1777 $W/out
echo open > $W/secret
chown 1234:1234 $W/secret
chmod 600 $W/secret

cat > $W/probe.sh <<'EOF'
# probe.sh NAME: what the service is and may do, in one line
{
    echo "uid=$(id -u) groups=$(id -G | tr ' ' ,) owner=$(stat -c %u /tmp/test-389/secret)" \
        "secret=$(cat /tmp/test-389/secret 2>/dev/null || echo refused)" \
        "map=$(awk '{ printf "%s%s:%s:%s", s, $1, $2, $3; s = "," }' /proc/self/uid_map)"
} > "/tmp/test-389/out/$1"
EOF

svc() { # name, then the lines of the service
    { echo "type = scripted"; echo "command = /bin/sh $W/probe.sh $1"; cat; } > /etc/slinit.d/test-389-$1
    slinitctl --system start test-389-$1 > $W/$1.start 2>&1
    _line=$(cat $W/out/$1 2>/dev/null)
    echo "INFO: $1: [$_line]"
}

svc plain < /dev/null
assert_contains "$_line" "uid=0 " "a root service runs"
assert_contains "$_line" "owner=1234 secret=open" "without private-users root reads another user's file"

svc root <<EOF
private-users = yes
EOF
assert_contains "$_line" "uid=0 " "with private-users it is still uid 0"
assert_contains "$_line" "owner=65534 secret=refused" "and has no power over another user's file"
assert_contains "$_line" "map=0:0:1" "its namespace maps root alone"

_u=$(id -u mail); _g=$(id -g mail); _d=$(awk -F: '$1 == "daemon" { print $3 }' /etc/group)
svc user <<EOF
run-as = mail
supplementary-groups = daemon
private-users = self
protect-system = strict
private-devices = yes
private-pids = yes
read-write-paths = $W/out
no-exec-paths = /root
capability-bounding-set = none
EOF
assert_contains "$_line" "uid=$_u groups=$_g,$_d owner=65534 secret=refused" \
    "run-as, its groups and the sandbox work inside the namespace"
assert_contains "$_line" "map=0:0:1,$_u:$_u:1" "its namespace maps root and the service's user"

# Limits: the runner, which sets these itself, may not raise a hard limit
# in a user namespace, so slinit has to have done it. A soft limit one
# below the hard one is what the Go runtime sets for itself.
cat > /etc/slinit.d/test-389-rlimits <<EOF
type = scripted
command = /bin/sh -c "tr -s ' ' < /proc/self/limits > $W/out/rlimits"
run-as = mail
private-users = self
rlimit-nofile = 999:1000
rlimit-nproc = 500:unlimited
EOF
slinitctl --system start test-389-rlimits > $W/rlimits.start 2>&1
_line=$(grep -E 'open files|processes' $W/out/rlimits 2>/dev/null)
echo "INFO: rlimits: [$_line]"
assert_contains "$_line" "Max open files 999 1000 " "private-users = self: rlimit-nofile is what was asked for"
assert_contains "$_line" "Max processes 500 unlimited " "and so is an rlimit-nproc above slinit's own hard limit"

# Fail closed: no namespace, no service.
_max=$(cat /proc/sys/user/max_user_namespaces)
echo 0 > /proc/sys/user/max_user_namespaces
svc limit <<EOF
private-users = yes
EOF
echo "$_max" > /proc/sys/user/max_user_namespaces
assert_eq "$_line" "" "with no user namespace to be had, the service does not run"
_state=$(slinitctl --system status test-389-limit 2>/dev/null | awk '/^ *State:/ { print $2; exit }')
assert_eq "$_state" "STOPPED" "and its start failed"
assert_contains "$(slinitctl --system status test-389-limit 2>/dev/null)" "max_*_namespaces" "status points at the limit"

# A third user's link on the way to a sandbox path is refused, though
# its owner shows inside as the host's root does in a container. Root's
# own link, the control, is followed.
R=/run/test-389
mkdir -p $R/app $R/victim
ln -s $R/victim $R/app/data
ln -s $R/victim $R/rootslink
chown -h 1234:1234 $R/app $R/app/data
for _ns in private-users namespace-user; do
    for _l in rootslink app/data; do
        _n=$_ns-$(basename $_l)
        svc $_n <<EOF
$_ns = yes
protect-system = strict
read-write-paths = $W/out $R/$_l
EOF
        case $_l in
            rootslink) assert_contains "$_line" "uid=0 " "$_ns: root's link is followed" ;;
            *) assert_eq "$_line" "" "$_ns: the link of uid 1234 is not, and nothing runs" ;;
        esac
    done
done

# What cannot be set up inside the namespace is refused, not dropped.
svc proc <<EOF
private-users = yes
protect-proc = invisible
EOF
assert_eq "$_line" "" "private-users with protect-proc does not run"
_chk=$(slinit-check -d /etc/slinit.d test-389-proc 2>&1)
echo "INFO: slinit-check: $_chk"
assert_contains "$_chk$(cat $W/proc.start)" "private-users cannot be used with protect-proc" "and the reason is given"

for _s in plain root user rlimits limit proc private-users-rootslink private-users-data \
    namespace-user-rootslink namespace-user-data; do
    slinitctl --system --ignore-unstarted stop test-389-$_s > /dev/null 2>&1
    slinitctl --system unload test-389-$_s > /dev/null 2>&1
    rm -f /etc/slinit.d/test-389-$_s
done
rm -rf $W $R

test_summary
