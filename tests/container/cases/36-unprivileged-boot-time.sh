# `slinitctl boot-time` run by a user other than root reports the
# system's boot, as `systemd-analyze time` does (since 4.12.0). The
# control socket is root's alone, so it asks over the read-only socket
# /run/slinit-ro.socket, which answers that report and nothing else.
# Before 4.12.0 the same command reached no system manager: on a desktop
# it reported the user's own instance, whose boot took microseconds.
#
# Run as nobody (65534): the report lists the system's services and no
# PIDs; the main socket stays closed to them, and so does every other
# command over the read-only one; --user still means the user's own
# instance. Since 4.14.0 --system list, status (the overview) and
# is-system-running are answered there too, without PIDs, and since
# 4.17.0 list --json and status --json.

N=slinit-ct-robt-$$
SVC=$(new_svcdir)
trap 'ct_rm $N; rm -rf "$SVC"' EXIT

cat > "$SVC/boot" <<'EOF'
type = internal
depends-on: worker
EOF
cat > "$SVC/worker" <<'EOF'
type = process
command = /bin/sh -c "while :; do sleep 1; done"
EOF

ct_start $N "$SVC"
ct_wait_ready $N 10
check $? "boot service reached STARTED"

asuser() { "$RUNTIME" exec -u 65534 -e HOME=/tmp $N "$@"; }

mode=$("$RUNTIME" exec $N stat -c %a /run/slinit-ro.socket 2>/dev/null)
[ "$mode" = 666 ]; check $? "read-only socket is 0666 (got '$mode')"
mode=$("$RUNTIME" exec $N stat -c %a /run/slinit.socket 2>/dev/null)
[ "$mode" = 600 ]; check $? "control socket stays 0600 (got '$mode')"

out=$(asuser slinitctl boot-time 2>&1)
rc=$?
[ $rc -eq 0 ]; check $? "boot-time as nobody exits 0 (rc $rc)"
echo "$out" | grep -q "worker"; check $? "the report lists the system's services"
echo "$out" | grep -q "Startup finished"; check $? "the report has the summary line"
echo "$out" | grep -q "pid:"; [ $? -ne 0 ]; check $? "no PIDs in the report"

for sub in blame plot; do
    asuser slinitctl analyze $sub >/dev/null 2>&1
    check $? "analyze $sub as nobody exits 0"
done

# Root still gets the PIDs over the main socket.
"$RUNTIME" exec $N slinitctl boot-time 2>&1 | grep -q "worker (pid: "
check $? "root's report keeps the PIDs"

# Nothing else is reachable for nobody.
asuser slinitctl stop worker >/dev/null 2>&1
[ $? -ne 0 ]; check $? "stop as nobody is refused"
out=$(asuser slinitctl --system status worker 2>&1)
rc=$?
[ $rc -eq 0 ]; check $? "status of a service as nobody answers (since 4.14.0; rc $rc)"
echo "$out" | grep -q "State: *STARTED"; check $? "status shows the worker STARTED ($out)"
echo "$out" | grep -q "PID:"; [ $? -ne 0 ]; check $? "status as nobody shows no PID"
asuser slinitctl --system status nosuchsvc >/dev/null 2>&1
[ $? -ne 0 ]; check $? "status of a service not loaded fails, nothing is loaded for a user"
asuser slinitctl --system setenv FOO=1 >/dev/null 2>&1
[ $? -ne 0 ]; check $? "setenv as nobody is refused"

# Since 4.14.0: the system's service list and overview, without PIDs.
out=$(asuser slinitctl --system list 2>&1)
rc=$?
[ $rc -eq 0 ]; check $? "--system list as nobody exits 0 (rc $rc)"
echo "$out" | grep -q "\] worker"; check $? "--system list shows the system's worker ($out)"
echo "$out" | grep -q "pid:"; [ $? -ne 0 ]; check $? "--system list shows no PIDs"
out=$(asuser slinitctl --system status 2>&1)
echo "$out" | grep -qi "running\|degraded\|starting"; check $? "--system status (overview) as nobody ($out)"
out=$(asuser slinitctl --system is-system-running 2>/dev/null)
[ -n "$out" ]; check $? "--system is-system-running as nobody answers ($out)"
# Since 4.17.0: list --json and status --json of two services (the
# read-only connection's eight requests, the handshake included).
out=$(asuser slinitctl --system list --json=short 2>&1)
rc=$?
[ $rc -eq 0 ]; check $? "--system list --json as nobody exits 0 (rc $rc: $out)"
echo "$out" | grep -q '"name":"worker","state":"active"'; check $? "list --json has the worker active ($out)"
echo "$out" | grep -q '"pid"'; [ $? -ne 0 ]; check $? "list --json as nobody has no pid"
out=$(asuser slinitctl --system status --json=short worker boot 2>&1)
rc=$?
[ $rc -eq 0 ]; check $? "--system status --json of two services as nobody exits 0 (rc $rc: $out)"
echo "$out" | grep -q '"name":"worker".*"type":"process".*"name":"boot".*"type":"internal"'
check $? "status --json has both, with their types ($out)"
echo "$out" | grep -q '"pid"\|"skipped"'; [ $? -ne 0 ]; check $? "status --json as nobody has no pid and no skipped"
# Without --system, a user's slinitctl still means the user's instance.
asuser slinitctl list >/dev/null 2>&1
[ $? -ne 0 ]; check $? "list without --system does not reach the system manager"
"$RUNTIME" exec $N slinitctl status worker 2>/dev/null | grep -q STARTED
check $? "worker still running"

# --user means the user's own instance; there is none here.
asuser slinitctl --user boot-time >/dev/null 2>&1
[ $? -ne 0 ]; check $? "--user boot-time does not reach the system manager"

summary
