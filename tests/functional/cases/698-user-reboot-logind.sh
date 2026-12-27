#!/bin/sh
# 698-user-reboot-logind: reboot, poweroff and shutdown from a user who is
# not root ask the login manager, as systemd's do, where they used to fail
# on slinit's socket ("permission denied"). polkit decides: alice, with no
# session, is refused in the login manager's words; bob, whom a polkit rule
# allows, schedules a shutdown and cancels it. Nothing here shuts the
# machine down.
. /test/bus.sh

_TESTS_RUN=$((_TESTS_RUN + 5))
if ! setup_bus; then
    echo "FAIL: no system bus"
    _TESTS_FAILED=$((_TESTS_FAILED + 5))
    test_summary
    exit 0
fi

cat > /etc/polkit-1/rules.d/10-bob.rules <<'RULE'
polkit.addRule(function(action, subject) {
    if (subject.user == "bob" && action.id.indexOf("org.freedesktop.login1.") == 0) {
        return polkit.Result.YES;
    }
});
RULE
chown polkitd /etc/polkit-1/rules.d/10-bob.rules
sleep 1

# The names the package gives slinit-shutdown; the image has busybox's.
B=/tmp/698bin
mkdir -p $B && chmod 755 $B
for n in reboot poweroff shutdown; do ln -sf /usr/bin/slinit-shutdown $B/$n; done
as() { _u=$1; shift; su "$_u" -c "$*"; }

# alice has no session: the answer is the login manager's, not the
# socket's, and the machine stays up.
out=$(as alice $B/reboot 2>&1); rc=$?
case "$out" in
    *slinit.socket*|*"permission denied"*)
        echo "FAIL: reboot as alice went to slinit's socket: $out"
        _TESTS_FAILED=$((_TESTS_FAILED + 1)) ;;
    *)
        if [ "$rc" != 0 ] && [ -n "$out" ]; then
            echo "OK: reboot as a user without a session is refused by the login manager ($out)"
        else
            echo "FAIL: reboot as alice: rc=$rc out=$out"
            _TESTS_FAILED=$((_TESTS_FAILED + 1))
        fi ;;
esac
out=$(as alice $B/poweroff 2>&1); rc=$?
if [ "$rc" != 0 ] && ! echo "$out" | grep -q 'slinit.socket'; then
    echo "OK: poweroff as alice is refused the same way"
else
    echo "FAIL: poweroff as alice: rc=$rc out=$out"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# bob is allowed by polkit: his shutdown is scheduled by the login manager.
out=$(as bob $B/shutdown -r +30 2>&1); rc=$?
sched=$(dbus-send --system --print-reply --dest=org.freedesktop.login1 /org/freedesktop/login1 \
    org.freedesktop.DBus.Properties.Get string:org.freedesktop.login1.Manager string:ScheduledShutdown 2>&1)
if [ "$rc" = 0 ] && echo "$out" | grep -q 'scheduled for' && echo "$sched" | grep -q '"reboot"'; then
    echo "OK: a user polkit allows schedules a reboot through the login manager"
else
    echo "FAIL: shutdown -r +30 as bob: rc=$rc out=$out"
    echo "$sched"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
out=$(as bob $B/shutdown -c 2>&1); rc=$?
sched=$(dbus-send --system --print-reply --dest=org.freedesktop.login1 /org/freedesktop/login1 \
    org.freedesktop.DBus.Properties.Get string:org.freedesktop.login1.Manager string:ScheduledShutdown 2>&1)
if [ "$rc" = 0 ] && echo "$out" | grep -q 'cancelled' && ! echo "$sched" | grep -q '"reboot"'; then
    echo "OK: and cancels it"
else
    echo "FAIL: shutdown -c as bob: rc=$rc out=$out"
    echo "$sched"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# Root's way is unchanged: slinit schedules and cancels.
out=$($B/shutdown -r +30 2>&1); rc=$?
out2=$($B/shutdown -c 2>&1); rc2=$?
if [ "$rc" = 0 ] && [ "$rc2" = 0 ] && echo "$out" | grep -q 'scheduled for' && echo "$out2" | grep -q 'cancelled'; then
    echo "OK: root schedules and cancels as before"
else
    echo "FAIL: shutdown as root: rc=$rc out=$out; -c rc=$rc2 out=$out2"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

rm -rf /etc/polkit-1/rules.d/10-bob.rules $B
test_summary
