#!/bin/sh
# 403: a capability outside capability-bounding-set, or dropped by
# protect-clock, is not left to a root service through capabilities=: PID 1
# raises it in the inheritable and ambient sets, which the bounding set does
# not limit (4.21.1: the service held it). zz403k keeps its capability in the
# bounding set, which shows that capabilities= reaches a root service at all.

write_svc() { # NAME CAPABILITY LINE
    cat > "/etc/slinit.d/$1" <<SVC
type = scripted
capabilities = $2
$3
command = /bin/sh -c "grep ^Cap /proc/self/status > /run/403-$1"
SVC
    rm -f "/run/403-$1"
    slinitctl --system start "$1" > /dev/null 2>&1
    wait_for_service "$1" STARTED 10
}
caps_of() { awk -v s="$2:" '$1 == s { print $2 }' "/run/403-$1" 2>/dev/null; }

write_svc zz403k cap_net_bind_service "capability-bounding-set = cap_net_bind_service"
write_svc zz403b cap_net_bind_service "capability-bounding-set = cap_chown"
write_svc zz403c cap_sys_time "protect-clock = yes"

assert_eq "$(caps_of zz403k CapAmb)" "0000000000000400" "a capability in the bounding set is passed on"
for set in CapInh CapAmb; do
    assert_eq "$(caps_of zz403b $set)" "0000000000000000" "outside the bounding set: not in $set"
    assert_eq "$(caps_of zz403c $set)" "0000000000000000" "protect-clock: cap_sys_time not in $set"
done
assert_eq "$(caps_of zz403b CapEff)" "0000000000000001" "only cap_chown is effective"

test_summary
