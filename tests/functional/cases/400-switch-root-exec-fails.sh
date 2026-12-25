#!/bin/sh
# 400: a new root whose init passes every check and still cannot be
# executed (its interpreter is missing). The services are stopped and
# every process is killed by then: PID 1 logged nothing and sat there for
# good (until 4.21.1). Now there is a shell on the console, and leaving
# it reboots. The shell is the new root's sulogin. From it a second
# switch-root works, whose init reports: the end of the shell, which that
# switch kills, was taken for its exit and rebooted the machine meanwhile.

mkdir -p /newroot /run/400
echo kept > /run/400/marker
cat /proc/1/comm > /run/400/comm
mount -t tmpfs none /newroot
mkdir -p /newroot/usr/bin
cp -a /bin /lib /test /newroot/
cp /usr/bin/slinitctl /newroot/usr/bin/
for f in /usr/bin/*; do [ -L "$f" ] && cp -a "$f" /newroot/usr/bin/; done
mkdir -p /newroot/sbin
printf '#!/no/such/interpreter\n' > /newroot/sbin/init
cat > /newroot/sbin/sulogin <<'EOS'
#!/bin/sh
PATH=/bin:/usr/bin
export PATH
. /test/assert.sh
{
    assert_eq "$(cat /proc/1/comm)" "$(cat /run/400/comm)" "PID 1 is still there"
    assert_eq "$(cat /run/400/marker)" "kept" "/run came along"
    [ -t 0 ] && t=yes || t=no
    assert_eq "$t" "yes" "the shell is on a terminal"
} > /run/400/out 2>&1
mkdir -p /newroot2
mount -t tmpfs none /newroot2
mkdir -p /newroot2/sbin
cp -a /bin /lib /usr /test /newroot2/
cat > /newroot2/sbin/init <<'EOI'
#!/bin/sh
PATH=/bin:/usr/bin
export PATH
. /test/assert.sh
{
    cat /run/400/out
    # A reboot asked for beside the switch comes within this time.
    sleep 5
    assert_eq "$(grep -c '^FAIL' /run/400/out)" "0" "nothing failed in the shell"
    assert_eq "$(ps -o args | grep -c '[s]ulogin')" "0" "the shell is gone"
    if test_summary; then echo TEST_RESULT:PASS; else echo TEST_RESULT:FAIL; fi
} > /run/400/out2 2>&1
cat /run/400/out2 > /dev/vport0p1
exec sleep 60
EOI
chmod 755 /newroot2/sbin/init
out=$(slinitctl --system switch-root /newroot2 2>&1)
sleep 30
{
    cat /run/400/out
    assert_eq "still in the shell" "switched" "a second switch-root ($out)"
    test_summary
    echo TEST_RESULT:FAIL
} > /dev/vport0p1 2>&1
EOS
chmod 755 /newroot/sbin/init /newroot/sbin/sulogin

out=$(slinitctl --system switch-root /newroot 2>&1)
sleep 30
assert_eq "no shell" "shell" "the failed switch starts one ($out)"
test_summary
