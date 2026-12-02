#!/bin/sh
# Test: socket-fdname, socket-symlinks and list-sockets (4.14.0).
#
# test-374 listens on a Unix socket and a TCP port, named "ctl" and
# "web" with socket-fdname +=. The service records LISTEN_FDS,
# LISTEN_FDNAMES and which socket it got as fd 3: the names must come
# in fd order, so "ctl" pairs with the Unix socket. socket-symlinks
# points /run/test-374-old/ctl.sock (its directory made by slinit) at
# the Unix socket while the service runs, and the link is gone after
# the stop - also after a reload that names another link path, since
# the link removed is the one made. list-sockets lists both listeners.

cat > /run/test-374-svc <<'EOF'
#!/bin/sh
# fd 3's socket inode, and the path /proc/net/unix gives that inode.
ino=$(readlink /proc/$$/fd/3 | sed -n 's/^socket:\[\([0-9]*\)\]$/\1/p')
path=$(awk -v i="$ino" '$7 == i {print $8}' /proc/net/unix)
printf '%s|%s|%s\n' "$LISTEN_FDS" "$LISTEN_FDNAMES" "$path" > /run/test-374.env
exec sleep 1000
EOF
chmod +x /run/test-374-svc
rm -f /run/test-374.env
rm -rf /run/test-374-old

cat > /etc/slinit.d/test-374 <<'SVC'
type = process
command = /run/test-374-svc
socket-listen = /run/test-374.sock
socket-listen += tcp:127.0.0.1:7374
socket-fdname = ctl
socket-fdname += web
socket-symlinks = /run/test-374-old/ctl.sock
SVC

slinitctl --system start test-374 >/dev/null 2>&1
wait_for_service test-374 "STARTED" 10
i=0
while [ ! -s /run/test-374.env ] && [ $i -lt 25 ]; do sleep 0.2; i=$((i + 1)); done
env=$(cat /run/test-374.env 2>/dev/null)
assert_eq "$(echo "$env" | cut -d'|' -f1)" "2" "LISTEN_FDS=2 for two socket-listen"
assert_eq "$(echo "$env" | cut -d'|' -f2)" "ctl:web" "LISTEN_FDNAMES names them in declaration order"
assert_eq "$(echo "$env" | cut -d'|' -f3)" "/run/test-374.sock" "fd 3 (named ctl) is the Unix socket"

assert_eq "$(readlink /run/test-374-old/ctl.sock 2>/dev/null)" "/run/test-374.sock" \
    "socket-symlinks: the link points to the socket while it is open"

ls=$(slinitctl --system list-sockets 2>&1)
assert_contains "$ls" "/run/test-374.sock" "list-sockets lists the Unix listener"
assert_contains "$ls" "127.0.0.1:7374" "list-sockets lists the TCP listener"
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ "$(echo "$ls" | grep -c 'test-374')" -eq 2 ]; then
    echo "OK: both listeners are listed with test-374"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: list-sockets did not list two rows for test-374:"; echo "$ls"
fi

# A reload that moves the link while the socket is open: the stop must
# remove the link that was made (the old path), not the one the reloaded
# description names - removal by the description's paths would leave
# /run/test-374-old/ctl.sock behind and act on a path never created.
sed -i 's|^socket-symlinks = .*|socket-symlinks = /run/test-374-new/ctl.sock|' /etc/slinit.d/test-374
rm -rf /run/test-374-new
slinitctl --system reload test-374 >/dev/null 2>&1

slinitctl --system stop test-374 >/dev/null 2>&1
wait_for_service test-374 "STOPPED" 10
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -L /run/test-374-old/ctl.sock ] || [ -e /run/test-374-old/ctl.sock ]; then
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: socket-symlinks link (made before the reload) still there after stop"
else
    echo "OK: the link made is removed when the socket is closed, after a reload moved it"
fi
assert_exit_code "test -e /run/test-374.sock" 1 "the socket file is removed too"
assert_exit_code "test -L /run/test-374-new/ctl.sock" 1 "the reloaded link path was never made while the socket stayed open"

test_summary
