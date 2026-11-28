#!/bin/sh
# Test: a run-as service gets the user's HOME, USER, LOGNAME and SHELL.
#
# A service's environment was slinit's own, and PID 1's holds HOME=/:
# a daemon running as a user looked for its files under / instead of
# that user's home. systemd sets the four from the passwd entry for
# User=. A variable the service sets itself still wins, a root service
# keeps slinit's HOME, and the stop-command gets what the main command
# gets.
#
# daemon (uid 2) has /sbin as its home on Alpine; nobody's is /, which
# could not tell the two apart.

D=/tmp/346
rm -rf $D
mkdir -p $D
chmod 1777 $D

_home=$(awk -F: '$1 == "daemon" { print $6 }' /etc/passwd)
_shell=$(awk -F: '$1 == "daemon" { print $7 }' /etc/passwd)
[ -n "$_home" ] || skip_case "no daemon user in the image"
[ "$_home" != "/" ] || skip_case "daemon's home is /, indistinguishable from PID 1's HOME"
_pid1_home=$(tr '\0' '\n' < /proc/1/environ | grep '^HOME=')

printf '%s\n' 'type = process' 'run-as = daemon' \
    'command = /bin/sh -c "env > /tmp/346/main; exec sleep 120"' \
    'stop-command = /bin/sh -c "env > /tmp/346/stop"' \
    'restart = false' > /etc/slinit.d/test-346-user
printf '%s\n' 'type = process' 'run-as = daemon' \
    'environment = HOME=/srv/own' \
    'command = /bin/sh -c "env > /tmp/346/own; exec sleep 120"' \
    'restart = false' > /etc/slinit.d/test-346-own
printf '%s\n' 'type = process' \
    'command = /bin/sh -c "env > /tmp/346/root; exec sleep 120"' \
    'restart = false' > /etc/slinit.d/test-346-root

for s in test-346-user test-346-own test-346-root; do
    slinitctl --system start $s >/dev/null 2>&1
    wait_for_service $s STARTED 10 || true
done
slinitctl --system stop test-346-user >/dev/null 2>&1
wait_for_service test-346-user STOPPED 10 || true

_i=0
while [ "$_i" -lt 30 ]; do
    [ -s $D/main ] && [ -s $D/stop ] && [ -s $D/own ] && [ -s $D/root ] && break
    sleep 0.1
    _i=$((_i + 1))
done

assert_eq "$(grep '^HOME=' $D/main)" "HOME=$_home" "run-as: HOME from the passwd entry"
assert_eq "$(grep '^USER=' $D/main)" "USER=daemon" "run-as: USER from the passwd entry"
assert_eq "$(grep '^LOGNAME=' $D/main)" "LOGNAME=daemon" "run-as: LOGNAME from the passwd entry"
assert_eq "$(grep '^SHELL=' $D/main)" "SHELL=$_shell" "run-as: SHELL from the passwd entry"
assert_eq "$(grep '^HOME=' $D/stop)" "HOME=$_home" "stop-command: HOME as the main command's"
assert_eq "$(grep '^HOME=' $D/own)" "HOME=/srv/own" "environment = HOME wins over the default"
assert_eq "$(grep '^HOME=' $D/root)" "$_pid1_home" "no run-as: HOME is slinit's own"

for s in test-346-own test-346-root; do
    slinitctl --system stop $s >/dev/null 2>&1
done
test_summary
