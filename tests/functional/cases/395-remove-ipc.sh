#!/bin/sh
# 395: remove-ipc removes what the service's user owns in /dev/shm,
# directories included, and nothing else: not a root-owned link that points
# to a file of the user, nor the file, nor what is on a file system
# mounted there. (No SysV objects: nothing in this image can make one; the
# columns of /proc/sysvipc are internal/ipcclean's unit tests.)

mkdir -p /dev/shm
chmod 1777 /dev/shm
slinitctl --system restart ipc-svc > /dev/null 2>&1
wait_for_service ipc-svc STARTED 10
n=0
while [ ! -s /tmp/395-up ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(stat -c %U /dev/shm/395-own 2>/dev/null)" "nginx" "the service made its object"

echo root > /dev/shm/395-root
echo x > /tmp/395-target
chown nginx /tmp/395-target
ln -s /tmp/395-target /dev/shm/395-link
mkdir /dev/shm/395-mnt
mount -t tmpfs t395 /dev/shm/395-mnt
echo x > /dev/shm/395-mnt/f
chown nginx /dev/shm/395-mnt/f

slinitctl --system stop ipc-svc > /dev/null 2>&1
wait_for_service ipc-svc STOPPED 10
left=$(ls /dev/shm | grep '^395-' | sort | tr '\n' ' ')
assert_eq "$left" "395-link 395-mnt 395-root " "only the user's own objects are gone"
assert_eq "$(ls /dev/shm/395-mnt)" "f" "a file system mounted there is left"
assert_eq "$(cat /tmp/395-target 2>/dev/null)" "x" "the target of the link is left"

umount /dev/shm/395-mnt
rm -rf /dev/shm/395-* /tmp/395-*
test_summary
