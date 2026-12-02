#!/bin/sh
# Test: slinitctl whoami PID... (4.14.0).
#
# test-381's main process is a shell that forks a sleep and records both
# pids. whoami answers test-381 for the main pid and for its child (no
# cgroup is mounted here, so the child is found up the PPid chain), and
# with no PID it names the caller's service: this script runs under
# test-runner. An orphan re-parented to PID 1 belongs to no service and
# a pid that does not exist is no process: exit 1 for each, and with a
# good pid beside a bad one the good one is still printed.

cat > /run/test-381-svc <<'SH'
#!/bin/sh
sleep 1000 &
echo "$$ $!" > /run/test-381.pids.tmp
mv /run/test-381.pids.tmp /run/test-381.pids
wait
SH
chmod +x /run/test-381-svc
rm -f /run/test-381.pids
cat > /etc/slinit.d/test-381 <<'SVC'
type = process
command = /run/test-381-svc
SVC

slinitctl --system start test-381 >/dev/null 2>&1
wait_for_service test-381 "STARTED" 10
i=0
while [ ! -s /run/test-381.pids ] && [ $i -lt 25 ]; do sleep 0.2; i=$((i + 1)); done
read main child < /run/test-381.pids
spid=$(slinitctl --system status test-381 2>/dev/null | awk '/PID:/{print $2; exit}')
assert_eq "$spid" "$main" "status agrees on test-381's main pid"

out=$(slinitctl --system whoami "$main" 2>&1); rc=$?
assert_eq "$rc:$out" "0:test-381" "whoami of the main pid"
out=$(slinitctl --system whoami "$child" 2>&1); rc=$?
assert_eq "$rc:$out" "0:test-381" "whoami of the main process's child"
out=$(slinitctl --system whoami 2>&1); rc=$?
assert_eq "$rc:$out" "0:test-runner" "whoami with no PID names the caller's service"

# An orphan: its parent subshell exits, PID 1 adopts it.
( sleep 1000 >/dev/null 2>&1 & echo $! > /run/test-381.orphan )
orphan=$(cat /run/test-381.orphan)
i=0
while [ "$(awk '/^PPid:/{print $2}' /proc/$orphan/status 2>/dev/null)" != 1 ] && [ $i -lt 25 ]; do
    sleep 0.2; i=$((i + 1))
done
assert_eq "$(awk '/^PPid:/{print $2}' /proc/$orphan/status 2>/dev/null)" "1" "the orphan's parent is PID 1"
out=$(slinitctl --system whoami "$orphan" 2>&1); rc=$?
assert_eq "$rc" "1" "whoami of an orphan of PID 1 exits 1"
assert_contains "$out" "belongs to no service" "and says it belongs to no service"
kill "$orphan" 2>/dev/null

# A pid that does not exist, beside one that does.
gone=999999
out=$(slinitctl --system whoami "$main" "$gone" 2>&1); rc=$?
assert_eq "$rc" "1" "a missing pid among the arguments exits 1"
assert_contains "$out" "test-381" "the found pid is still printed"
assert_contains "$out" "no process $gone" "the missing one is named"

slinitctl --system stop test-381 >/dev/null 2>&1
rm -f /etc/slinit.d/test-381 /run/test-381-svc /run/test-381.pids /run/test-381.orphan
test_summary
