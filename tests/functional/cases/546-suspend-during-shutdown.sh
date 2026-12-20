#!/bin/sh
# 546: a suspend asked for while a shutdown stops the services is refused
# (4.23.0). The machine went to sleep halfway down. A soft reboot with a
# service that is slow to stop is the shutdown, and its stop-command asks:
# this script is stopped itself then. It runs again afterwards and reads the
# answer.

D=/546
if [ -e $D/first ]; then
    assert_contains "$(tr '\0' ' ' < /proc/1/cmdline)" "restore-from-snapshot" "the soft reboot took place"
    echo "INFO: $(cat $D/answer 2>/dev/null)"
    assert_contains "$(cat $D/answer 2>/dev/null)" "a shutdown (softreboot) is under way" "the suspend was refused"
    test_summary
    return $?
fi

mkdir -p $D
cat > $D/slow.sh <<EOF
$(command -v slinitctl) --system suspend --no-coordination freeze > $D/answer 2>&1
sleep 2
EOF
cat > /etc/slinit.d/slow-546 <<'EOF'
type = process
command = /bin/sleep 54600
stop-command = /bin/sh /546/slow.sh
stop-timeout = 20
EOF
slinitctl --system start slow-546 > /dev/null 2>&1
wait_for_service slow-546 STARTED 10
touch $D/first
slinitctl --system soft-reboot > $D/out 2>&1
sleep 60
assert_eq "the same image" "a new one" "soft-reboot ($(cat $D/out))"
test_summary
