#!/bin/sh
# Test: the log-file and lock-file of a service in a directory others can
# write, with fs.protected_hardlinks off. A file with a second name is refused
# and left as it is; one that is not there yet is made, and one that is written
# to all the time is opened again at each restart.

D=/run/case645
rm -rf $D
mkdir -p $D
chmod 777 $D
old=$(cat /proc/sys/fs/protected_hardlinks)
echo 0 >/proc/sys/fs/protected_hardlinks

service() { # service NAME LOGFILE [LOCKFILE]
    cat >"/etc/slinit.d/$1" <<EOF
type = process
log-type = file
logfile = $2
lock-file = ${3:-$D/$1.lock}
command = /bin/sh -c 'while :; do echo line; done | head -n 2000; echo end; while :; do echo more; sleep 0.01; done'
restart = no
EOF
}

echo keep >$D/other
chmod 600 $D/other
ln $D/other $D/linked.log
service c645-linked $D/linked.log
service c645-locked $D/locked.log $D/linked.log
service c645-plain $D/plain.log

slinitctl --system start c645-linked >/dev/null 2>&1
assert_eq "$?" "1" "a log-file with a second name: the start fails"
assert_eq "$(cat $D/other)" "keep" "and the file is left as it is"
assert_eq "$(stat -c '%a %u' $D/other)" "600 0" "its mode and owner too"

slinitctl --system start c645-locked >/dev/null 2>&1
assert_eq "$?" "1" "a lock-file with a second name: the start fails"

slinitctl --system start c645-plain >/dev/null 2>&1
assert_eq "$?" "0" "a log-file and a lock-file that are made by the start"
failed=0
n=0
while [ $n -lt 20 ]; do
    slinitctl --system restart c645-plain >/dev/null 2>&1 || failed=$((failed + 1))
    n=$((n + 1))
done
assert_eq "$failed" "0" "20 restarts with a log-file just written to"
assert_service_state c645-plain STARTED "and the service is up"
assert_eq "$([ -s $D/plain.log ] && echo written)" "written" "the log-file is written"

slinitctl --system stop c645-plain >/dev/null 2>&1
rm -f /etc/slinit.d/c645-linked /etc/slinit.d/c645-locked /etc/slinit.d/c645-plain
echo "$old" >/proc/sys/fs/protected_hardlinks
rm -rf $D

test_summary
