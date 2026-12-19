#!/bin/sh
# 456-fd-store-device: what slinit-logind asks of the descriptor store to
# keep a session's devices over a crash of its own (since 4.22.0): the
# descriptor of a character device stored under a name with slashes comes
# back to the next process as that device, once: that process has to store
# it again, as slinit-logind does.

dir=/tmp/zz456
rm -rf "$dir"; mkdir -p "$dir"
cat > "$dir/run" <<'SH'
#!/bin/sh
# Each run writes what it was given, then stores /dev/zero if it got nothing.
n=$(cat /tmp/zz456/n 2>/dev/null); n=$((${n:-0} + 1)); echo "$n" > /tmp/zz456/n
echo "fds=$LISTEN_FDS names=$LISTEN_FDNAMES mine=$([ "$LISTEN_PID" = $$ ] && echo yes)" \
     "dev=$(stat -L -c %t:%T /proc/self/fd/3 2>/dev/null)" > "/tmp/zz456/out.$n.tmp"
mv "/tmp/zz456/out.$n.tmp" "/tmp/zz456/out.$n"
if [ -z "$LISTEN_FDS" ]; then
    exec 3<>/dev/zero
    slinit-notify --fd=3 --fdname=device/c1/1/5/99/1.42
fi
echo "$n" > /tmp/zz456/stored
exec sleep 1000
SH
chmod 755 "$dir/run"
cat > /etc/slinit.d/zz456 <<SVC
type = process
command = $dir/run
file-descriptor-store-max = 256
restart = yes
restart-delay = 0.1
SVC

wait_file() { # path content
    _n=0
    while [ "$(cat "$1" 2>/dev/null)" != "$2" ] && [ "$_n" -lt 100 ]; do
        sleep 0.1; _n=$((_n + 1))
    done
    [ "$(cat "$1" 2>/dev/null)" = "$2" ]
}

slinitctl --system --no-wait start zz456 > /dev/null 2>&1
wait_file "$dir/stored" 1
assert_eq "$(cat "$dir/out.1" 2>/dev/null)" "fds= names= mine= dev=" "the first run is given nothing"

pid=$(slinitctl --system status zz456 2>/dev/null | awk '/PID:/ { print $2; exit }')
[ -n "$pid" ] && kill -9 "$pid"
wait_file "$dir/stored" 2
assert_eq "$(cat "$dir/out.2" 2>/dev/null)" \
    "fds=1 names=device/c1/1/5/99/1.42 mine=yes dev=1:5" \
    "the run after a crash is given the device, by its name"

# That run did not store it again: the store was emptied into it.
pid=$(slinitctl --system status zz456 2>/dev/null | awk '/PID:/ { print $2; exit }')
[ -n "$pid" ] && kill -9 "$pid"
wait_file "$dir/stored" 3
assert_eq "$(cat "$dir/out.3" 2>/dev/null)" "fds= names= mine= dev=" "a device not stored again is gone"

slinitctl --system stop zz456 > /dev/null 2>&1
rm -rf /etc/slinit.d/zz456 "$dir"
test_summary
