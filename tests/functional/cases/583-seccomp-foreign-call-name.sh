#!/bin/sh
# 583-seccomp-foreign-call-name: system-call-filter may name a system call
# that only another architecture has (riscv_hwprobe). The service starts and
# the rest of the list holds; a name no architecture has is still refused.
# The description did not load before.

cat > /run/583-probe.sh <<'PROBE'
#!/bin/sh
rm -rf /run/zz583
if mkdir /run/zz583 2>/dev/null; then echo made; else echo refused; fi > /run/583.result
exec sleep 60
PROBE
rm -f /run/583.result
slinitctl --system start foreigncall > /dev/null 2>&1
wait_for_service "foreigncall" "STARTED" 5
n=0
while [ ! -s /run/583.result ] && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
assert_eq "$(cat /run/583.result 2>/dev/null)" "refused" "mkdir refused by a list that names riscv_hwprobe"

out=$(slinitctl --system start typocall 2>&1)
rc=$?
_rc=ok; [ "$rc" -eq 0 ] && _rc=started
assert_eq "$_rc" "ok" "a service with a misspelt system call does not start ($out)"

slinitctl --system stop foreigncall > /dev/null 2>&1
rm -rf /run/zz583
test_summary
