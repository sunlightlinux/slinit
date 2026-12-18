#!/bin/sh
# 396: a real crash, from the kernel through core_pattern to
# slinit-coredump, and back out with slinit-coredumpctl: recorded with the
# user, the signal and the command, and the core is an ELF file.

old=$(cat /proc/sys/kernel/core_pattern)
oldlimit=$(cat /proc/sys/kernel/core_pipe_limit)
mkdir -p /var/lib/systemd/coredump
mount -t tmpfs -o size=64m,mode=755 t396 /var/lib/systemd/coredump
echo 16 > /proc/sys/kernel/core_pipe_limit
echo '|/usr/bin/slinit-coredump %P %u %g %s %t %c %h %d %F' > /proc/sys/kernel/core_pattern

su -s /bin/sh nginx -c 'ulimit -c unlimited; sh -c "kill -SEGV \$\$"; exit 0' > /dev/null 2>&1
n=0
while [ "$(ls /var/lib/systemd/coredump | grep -c '\.json$')" = 0 ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done

assert_eq "$(ls /var/lib/systemd/coredump | grep -c '^core\.sh\.100\..*\.json$')" "1" "the crash is recorded, for uid 100"
assert_eq "$(ls /var/lib/systemd/coredump | grep -c '^core\.sh\.100\..*\.gz$')" "1" "its core is stored"
list=$(slinit-coredumpctl list 2>&1)
assert_eq "$(echo "$list" | awk '$6 == 100 && $8 == "SEGV" { print $9 }')" "present" "coredumpctl lists it: uid, signal, core present ($list)"
slinit-coredumpctl dump -o /tmp/396.core > /tmp/396.out 2>&1
assert_eq "$(head -c 4 /tmp/396.core 2>/dev/null | tail -c 3)" "ELF" "and gives the core back"
assert_eq "$(stat -c %U:%a /var/lib/systemd/coredump/core.sh.*.gz | cut -d: -f1)" "root" "the stored core is root's"

# With no room for a core (RLIMIT_CORE 0) the crash is still recorded.
su -s /bin/sh nginx -c 'ulimit -c 0; sh -c "kill -ABRT \$\$"; exit 0' > /dev/null 2>&1
n=0
while [ "$(ls /var/lib/systemd/coredump | grep -c '\.json$')" -lt 2 ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(ls /var/lib/systemd/coredump | grep -c '\.json$') $(ls /var/lib/systemd/coredump | grep -c '\.gz$')" "2 1" "a crash with ulimit -c 0 is recorded without a core"

echo "$old" > /proc/sys/kernel/core_pattern
echo "$oldlimit" > /proc/sys/kernel/core_pipe_limit
umount /var/lib/systemd/coredump
rm -f /tmp/396.*
test_summary
