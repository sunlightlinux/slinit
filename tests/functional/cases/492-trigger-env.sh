#!/bin/sh
# 492 (4.23.0): what a service started by its .path unit is told, and what
# `slinitctl kill --kill-whom=main` and `show` do with it.
#  - TRIGGER_UNIT and TRIGGER_PATH are set in the run the path started, and
#    in no run started by hand;
#  - --kill-whom=main leaves the main process's child alone, a plain kill
#    does not;
#  - show has FreezerState and NeedDaemonReload.
prop() { timeout 10 slinitctl --system show -P "$2" "$1" 2>/dev/null; }
ran() {
    n=0
    while ! grep -q '^end$' /run/test-492.env 2>/dev/null && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
    cat /run/test-492.env 2>/dev/null
}

rm -f /run/test-492.trigger /run/test-492.env
slinitctl --system status test-492-unit > /dev/null 2>&1
touch /run/test-492.trigger
out=$(ran)
assert_contains "$out" "TRIGGER_UNIT=test-492-unit.path" "the run the path started has the .path unit's name"
assert_contains "$out" "TRIGGER_PATH=/run/test-492.trigger" "and the path"

rm -f /run/test-492.trigger
timeout 20 slinitctl --system stop test-492-unit > /dev/null 2>&1
rm -f /run/test-492.env
assert_exit_code "timeout 20 slinitctl --system start test-492-unit" 0 "it starts by hand"
assert_eq "$(ran)" "end" "with no TRIGGER_ variable"

assert_eq "$(prop test-492-unit NeedDaemonReload)" "no" "the unit file is the one loaded"
touch -d '2001-01-01 00:00:00' /etc/systemd/system/test-492-unit.service
assert_eq "$(prop test-492-unit NeedDaemonReload)" "yes" "a changed unit file wants a reload"
assert_exit_code "timeout 20 slinitctl --system reload test-492-unit" 0 "it is reloaded"
assert_eq "$(prop test-492-unit NeedDaemonReload)" "no" "and wants no other"
mkdir -p /etc/systemd/system/test-492-unit.path.d
printf '[Path]\nMakeDirectory=no\n' > /etc/systemd/system/test-492-unit.path.d/new.conf
assert_eq "$(prop test-492-unit NeedDaemonReload)" "yes" "until its .path unit has a new drop-in"
assert_eq "$(prop test-492-unit FreezerState)" "running" "nobody froze it"
timeout 20 slinitctl --system stop test-492-unit > /dev/null 2>&1

cat > /run/test-492.sh <<'SH'
# $1: main or child. Each notes the signals it got.
trap "echo $1 HUP >> /run/test-492.log" HUP
trap "echo $1 USR1 >> /run/test-492.log" USR1
[ "$1" = main ] && sh /run/test-492.sh child &
echo "$1 up" >> /run/test-492.log
while :; do sleep 0.1; done
SH
cat > /etc/slinit.d/test-492-kill <<'SVC'
type = process
command = /bin/sh /run/test-492.sh main
manual = yes
SVC
logged() {
    n=0
    while ! grep -q "^$1\$" /run/test-492.log 2>/dev/null && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
    grep -c "^$1\$" /run/test-492.log 2>/dev/null
}
rm -f /run/test-492.log
assert_exit_code "timeout 20 slinitctl --system start test-492-kill" 0 "a service with a child starts"
assert_eq "$(logged "main up")$(logged "child up")" "11" "both its processes run"
assert_exit_code "timeout 10 slinitctl --system kill --kill-whom=control test-492-kill" 2 "a control process cannot be singled out"
assert_exit_code "timeout 10 slinitctl --system kill --kill-whom=main -s HUP test-492-kill" 0 "the main process alone can be signalled"
assert_eq "$(logged "main HUP")" "1" "and gets it"
assert_exit_code "timeout 10 slinitctl --system kill -s USR1 test-492-kill" 0 "a plain kill"
assert_eq "$(logged "main USR1")$(logged "child USR1")" "11" "is for both"
# The child had its HUP, if there was one, before its USR1.
assert_eq "$(grep -c "^child HUP\$" /run/test-492.log)" "0" "the child had no HUP"
timeout 20 slinitctl --system stop test-492-kill > /dev/null 2>&1
test_summary
