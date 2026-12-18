#!/bin/sh
# 399: switch-root from the initramfs this VM runs in to a tmpfs, whose
# init is slinit again and runs this script a second time. INIT is an
# absolute symlink, which only the new root can resolve, and / is shared:
# the first was refused and the second failed, after everything had been
# killed and the initramfs deleted (until 4.21.1).

memfree() { awk '/^MemFree:/ {print $2}' /proc/meminfo; }

if [ -e /399-newroot ]; then
    # In the new root.
    cat /run/399/out
    assert_eq "$(cat /proc/1/comm)" "slinit" "PID 1 is slinit"
    assert_eq "$(cat /399-newroot)" "ran" "through the new root's init"
    assert_eq "$(cat /run/399/marker)" "kept" "/run came along"
    [ -e /test/399-only-old ] && o=there || o=gone
    assert_eq "$o" "gone" "the old root is not in sight"
    assert_eq "$(ps -o args | grep -c '^sleep 39900')" "0" "no process of the old root is left"
    before=$(cat /run/399/memfree) now=$(memfree)
    echo "MemFree: $before kB before, $now kB now"
    [ $((now - before)) -gt 50000 ] && f=freed || f=kept
    assert_eq "$f" "freed" "the memory of the initramfs was given back"
    wait_for_service boot STARTED 10
    assert_eq "$?" "0" "the new root's boot service starts"
    test_summary
    return $?
fi

mkdir -p /run/399 /mnt399 /newroot
echo kept > /run/399/marker
echo x > /test/399-only-old

mount -t tmpfs none /mnt399
mkdir -p /mnt399/root/sbin
cp /bin/busybox /mnt399/root/sbin/init
out=$(slinitctl --system switch-root /mnt399/root 2>&1)
[ $? -ne 0 ] && r=refused || r=accepted
assert_eq "$r" "refused" "a directory inside a mount is refused ($out)"
assert_contains "$out" "not a mount point" "with the reason"

mount -t tmpfs none /newroot
mkdir -p /newroot/usr/bin /newroot/usr/lib /newroot/run /newroot/tmp /newroot/root
cp -a /bin /sbin /lib /etc /test /newroot/
for f in /usr/bin/*; do [ -L "$f" ] && cp -a "$f" /newroot/usr/bin/; done
cp -a /usr/bin/slinitctl /newroot/usr/bin/
rm -f /newroot/test/399-only-old /newroot/sbin/init
out=$(ln -s /bin/busybox-399 /newroot/sbin/init; cp /bin/busybox /bin/busybox-399
      slinitctl --system switch-root /newroot 2>&1)
[ $? -ne 0 ] && r=refused || r=accepted
assert_eq "$r" "refused" "an init only the old root has is refused ($out)"

rm -f /newroot/sbin/init
ln -s /usr/lib/init-399 /newroot/sbin/init
cat > /newroot/usr/lib/init-399 <<'EOI'
#!/bin/sh
echo ran > /399-newroot
exec /sbin/slinit "$@"
EOI
chmod 755 /newroot/usr/lib/init-399
mount --make-rshared /
assert_contains "$(grep ' / / ' /proc/self/mountinfo)" "shared:" "/ is shared"
setsid sleep 39900 > /dev/null 2>&1 < /dev/null &
memfree > /run/399/memfree

[ "$_TESTS_FAILED" = 0 ] || { test_summary; return 1; }
out=$(slinitctl --system switch-root /newroot 2>&1)
echo "OK: before the switch: $out" > /run/399/out
sleep 30
assert_eq "still in the initramfs" "switched" "switch-root /newroot ($out)"
test_summary
