# A service limit above the hard limit slinit itself has, for a service
# that runs as another user: User= with LimitNPROC=infinity. The runner set
# rlimit-as, rlimit-data and rlimit-nproc after it had become that user,
# which may not raise a hard limit, and the service never started
# (4.0.3 to 4.20.0). With CAP_SYS_RESOURCE it gets what it asks for,
# without it the nearest the kernel allows, as from systemd, and the log
# says so. A socket-accept service's instances get it through slinit-inetd,
# which runs as that user too. `--ulimit` gives PID 1 the low hard limit.
# Only a real root may raise it: the kernel does not take the capability of
# a user namespace for it, so under rootless Podman `--cap-add` changes
# nothing. Its nproc limits are high because rootless Podman counts the
# caller's processes on the host too: with 200 its own clone failed on a
# busy machine.

N=slinit-ct-rlim-$$
SVC=$(new_svcdir)
trap 'ct_rm $N; rm -rf "$SVC"' EXIT

cat > "$SVC/boot" <<'EOF'
type = internal
waits-for: up
waits-for: root
waits-for: plain
waits-for: inst
EOF

mk() { # name user limit
    cat > "$SVC/$1" <<EOF
type = process
command = /bin/sh -c "grep processes /proc/self/limits; exec sleep 1000"
run-as = $2
rlimit-nproc = $3
log-type = file
logfile = /tmp/$1.log
EOF
}
mk up nobody 6000:unlimited
mk root root unlimited
mk plain nobody 6000:6400
cat > "$SVC/inst" <<'EOF'
type = process
command = /bin/grep -e processes -e stack /proc/self/limits
run-as = nobody
socket-listen = tcp:127.0.0.1:7037
socket-accept = yes
rlimit-nproc = 6000:unlimited
rlimit-stack = 1048576:unlimited
log-type = file
logfile = /tmp/inst.log
EOF

limits() { "$RUNTIME" exec $N cat "/tmp/$1.log" 2>&1 | tr -s ' '; }

for cap in add drop; do
    ct_start $N "$SVC" --ulimit nproc=4000:8000 --ulimit stack=2097152:4194304 --cap-$cap SYS_RESOURCE
    ct_wait_ready $N 10
    check $? "cap-$cap: boot service reached STARTED"
    sleep 1
    for s in up root plain inst; do
        "$RUNTIME" exec $N slinitctl status $s 2>/dev/null | grep -q "State: *STARTED"
        check $? "cap-$cap: $s is started"
    done
    real=$("$RUNTIME" exec $N cat /proc/self/uid_map 2>/dev/null | tr -s ' ')
    if [ $cap = add ] && [ "${real# }" = "0 0 4294967295" ]; then
        up="6000 unlimited" root="unlimited unlimited"
    else
        up="6000 8000" root="8000 8000"
    fi
    limits up | grep -q "Max processes $up "
    check $? "cap-$cap: run-as nobody: $up (got: $(limits up))"
    limits root | grep -q "Max processes $root "
    check $? "cap-$cap: root: $root (got: $(limits root))"
    limits plain | grep -q "Max processes 6000 6400 "
    check $? "cap-$cap: below the hard limit: 6000 6400 (got: $(limits plain))"
    inst=$("$RUNTIME" exec $N timeout 10 nc 127.0.0.1 7037 < /dev/null 2>&1 | tr -s ' ')
    echo "$inst" | grep -q "Max processes $up "
    check $? "cap-$cap: instance of socket-accept: $up (got: $inst)"
    stack="1048576 ${up#6000 }"
    [ "$up" = "6000 8000" ] && stack="1048576 4194304"
    echo "$inst" | grep -q "Max stack size $stack "
    check $? "cap-$cap: its rlimit-stack: $stack (got: $inst)"
    if [ "$root" = "8000 8000" ]; then
        limits inst | grep -q "rlimit-nproc"
        check $? "cap-$cap: the log of socket-accept names the limit (got: $(limits inst))"
        limits up | grep -q "rlimit-nproc"
        check $? "cap-$cap: the log names the limit"
    fi
    ct_rm $N
done

summary
