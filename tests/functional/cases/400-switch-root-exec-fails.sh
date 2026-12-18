#!/bin/sh
# 400: a new root whose init passes every check and still cannot be
# executed (its interpreter is missing). The services are stopped and
# every process is killed by then: PID 1 logged nothing and sat there for
# good (until 4.21.1). Now there is a shell on the console, and leaving
# it reboots. The shell is the new root's sulogin, which reports.

mkdir -p /newroot /run/400
echo kept > /run/400/marker
cat /proc/1/comm > /run/400/comm
mount -t tmpfs none /newroot
mkdir -p /newroot/usr/bin
cp -a /bin /lib /test /newroot/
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
    if test_summary; then echo TEST_RESULT:PASS; else echo TEST_RESULT:FAIL; fi
} > /run/400/out 2>&1
cat /run/400/out > /dev/vport0p1
sleep 2
EOS
chmod 755 /newroot/sbin/init /newroot/sbin/sulogin

out=$(slinitctl --system switch-root /newroot 2>&1)
sleep 30
assert_eq "no shell" "shell" "the failed switch starts one ($out)"
test_summary
