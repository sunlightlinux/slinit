#!/bin/sh
# Test: a systemd unit with ProtectClock=yes and a device filter (4.25.0).
#
# systemd adds DeviceAllow=char-rtc r to such a unit's filter. Here the
# service could not open the RTC at all. It is to be read, not written, and
# the rest of the filter holds: /dev/kmsg does not open.

if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
    skip_case "no cgroup v2"
fi
grep -qE '^ *[0-9]+ rtc$' /proc/devices || skip_case "no rtc driver"
_n=$(ls /sys/class/rtc 2>/dev/null | head -1)
[ -n "$_n" ] || skip_case "no RTC in this machine"
[ -e "/dev/$_n" ] || mknod "/dev/$_n" c $(tr ':' ' ' < "/sys/class/rtc/$_n/dev")

cat > /run/test-696-probe.sh <<PROBE
if (exec 3<"/dev/$_n") 2>/dev/null; then echo "rtc r ok"; else echo "rtc r denied"; fi
if (exec 3>"/dev/$_n") 2>/dev/null; then echo "rtc w ok"; else echo "rtc w denied"; fi
if (exec 3</dev/kmsg) 2>/dev/null; then echo "kmsg ok"; else echo "kmsg denied"; fi
PROBE
assert_contains "$(/bin/sh /run/test-696-probe.sh)" "rtc r ok" "without a filter the RTC opens"

mkdir -p /etc/systemd/system
for c in yes no; do
    cat > /etc/systemd/system/test-696-$c.service <<UNIT
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c "/bin/sh /run/test-696-probe.sh > /run/test-696-$c"
DevicePolicy=closed
ProtectClock=$c
UNIT
    timeout 20 slinitctl --system start test-696-$c 2>&1
    assert_service_state test-696-$c STARTED "ProtectClock=$c: the service started"
done

y=$(cat /run/test-696-yes)
assert_contains "$y" "rtc r ok" "ProtectClock=yes: the RTC can be read"
assert_contains "$y" "rtc w denied" "and not written"
assert_contains "$y" "kmsg denied" "and no other device opens"
assert_contains "$(cat /run/test-696-no)" "rtc r denied" "ProtectClock=no: the filter has no RTC"

rm -f /etc/systemd/system/test-696-*.service
test_summary
