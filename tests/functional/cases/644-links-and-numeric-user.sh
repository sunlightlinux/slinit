#!/bin/sh
# Test: what root's tools change with fs.protected_hardlinks off. A file with
# a second name is left alone by slinit-tmpfiles and as a pidfile, while plain
# files, one made that moment, and the kernel's own still work. And
# slinit-supervise-daemon --user with a uid gives the daemon that user's group.

wait_for_service "boot" "STARTED" 10

check() { # check NAME GOT WANT
    _TESTS_RUN=$((_TESTS_RUN + 1))
    if [ "$2" = "$3" ]; then
        echo "OK: $1"
    else
        _TESTS_FAILED=$((_TESTS_FAILED + 1))
        echo "FAIL: $1: got '$2', want '$3'"
    fi
}

D=/tmp/case644
rm -rf $D
mkdir -p $D
chmod 777 $D
old=$(cat /proc/sys/fs/protected_hardlinks)
echo 0 >/proc/sys/fs/protected_hardlinks

echo keep >$D/other
chmod 600 $D/other
ln $D/other $D/linked
echo long-content >$D/plain
host=$(cat /proc/sys/kernel/hostname)
cat >$D/t.conf <<EOC
w $D/linked - - - - changed
z $D/linked 0666 - - -
w $D/plain - - - - new
f $D/made 0644 - - - made
z $D/made 0640 - - -
w /proc/sys/kernel/hostname - - - - case644
EOC
slinit-tmpfiles --create $D/t.conf >$D/out 2>&1
check "a second name is not written" "$(cat $D/other)" "keep"
check "nor given another mode" "$(stat -c %a $D/other)" "600"
check "a plain file is written" "$(cat $D/plain)" "new"
check "a file made this moment is changed" "$(stat -c %a $D/made)" "640"
check "a file of the kernel's is written" "$(cat /proc/sys/kernel/hostname)" "case644"
echo "$host" >/proc/sys/kernel/hostname

slinit-start-stop-daemon --start --background --make-pidfile \
    --pidfile $D/linked --exec /bin/sleep -- 644 >>$D/out 2>&1
check "a second name is no pidfile" "$(cat $D/other)" "keep"
for p in /proc/[0-9]*; do
    [ "$(tr '\0' ' ' <"$p/cmdline" 2>/dev/null)" = "/bin/sleep 644 " ] && kill "${p#/proc/}"
done

# A user whose group is not root's; made here, as the image may have none.
echo "case644:x:6441:6442::/:/bin/sh" >>/etc/passwd
slinit-supervise-daemon case644 --start --user 6441 --pidfile $D/sup.pid \
    --exec /bin/sleep -- 645 >>$D/out 2>&1
n=0
while [ ! -s $D/sup.pid.daemon ] && [ $n -lt 50 ]; do
    sleep 0.1
    n=$((n + 1))
done
pid=$(cat $D/sup.pid.daemon 2>/dev/null)
check "--user with a uid: the user's own ids" \
    "$(awk '/^[UG]id:/ {printf "%s ", $2}' "/proc/$pid/status" 2>/dev/null)" "6441 6442 "
slinit-supervise-daemon case644 --stop --pidfile $D/sup.pid >>$D/out 2>&1

[ "$_TESTS_FAILED" = 0 ] || cat $D/out
sed -i '/^case644:/d' /etc/passwd
echo "$old" >/proc/sys/fs/protected_hardlinks
rm -rf $D

test_summary
