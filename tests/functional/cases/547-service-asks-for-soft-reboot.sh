#!/bin/sh
# 547: a scripted service that runs `slinit-soft-reboot` does not hold up the
# soft reboot it asks for, and no shutdown can be scheduled while that is
# under way (4.23.0). The command waited for slinit to go away, and slinit
# for the service, for a minute; and the schedule left /run/nologin behind,
# with which the new image refused every login. The stop-command of a slow
# service asks for the schedule: this script is stopped itself by then.

D=/547
if [ -e $D/first ]; then
    up=$(cut -d. -f1 /proc/uptime)
    assert_contains "$(tr '\0' ' ' < /proc/1/cmdline)" "restore-from-snapshot" "the soft reboot took place"
    took=$((up - $(cat $D/first)))
    [ $took -lt 40 ] && quick=yes || quick="no: $took s"
    assert_eq "$quick" "yes" "the service did not hold it up"
    assert_contains "$(cat $D/answer 2>/dev/null)" "a shutdown (softreboot) is under way" "the schedule was refused"
    [ -e /run/nologin ] && left=yes || left=no
    assert_eq "$left" "no" "logins are not refused"
    test_summary
    return $?
fi

mkdir -p $D
ln -sf "$(command -v slinit-shutdown)" $D/slinit-soft-reboot
cat > $D/ask.sh <<'EOF'
[ -e /547/asked ] && exit 0
: > /547/asked
exec /547/slinit-soft-reboot
EOF
cat > $D/slow.sh <<EOF
$(command -v slinitctl) --system shutdown reboot +3 > $D/answer 2>&1
sleep 2
EOF
cat > /etc/slinit.d/slow-547 <<'EOF'
type = process
command = /bin/sleep 54700
stop-command = /bin/sh /547/slow.sh
stop-timeout = 20
EOF
cat > /etc/slinit.d/ask-547 <<'EOF'
type = scripted
command = /bin/sh /547/ask.sh
EOF
slinitctl --system start slow-547 > /dev/null 2>&1
wait_for_service slow-547 STARTED 10
cut -d. -f1 /proc/uptime > $D/first
slinitctl --system --no-wait start ask-547 > $D/out 2>&1
sleep 60
assert_eq "the same image" "a new one" "soft-reboot ($(cat $D/out))"
test_summary
