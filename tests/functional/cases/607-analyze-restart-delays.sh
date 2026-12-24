#!/bin/sh
# 607-analyze-restart-delays: slinitctl analyze restart-delays (since
# 4.24.0) says how long each restart of a service that fails at once
# waits and which limit ends them, and the service does just that.

rm -f /tmp/607-starts
cat > /etc/slinit.d/zz607 <<'SVC'
type = process
command = /bin/sh -c "cut -d' ' -f1 /proc/uptime >> /tmp/607-starts; exit 1"
restart = on-failure
restart-delay = 1
restart-steps = 2
restart-delay-cap = 4
restart-limit-count = 100
restart-max-consecutive = 3
SVC

_out=$(slinitctl --system analyze restart-delays zz607 2>&1)
echo "$_out" | sed 's/^/  /'
_rows=$(echo "$_out" | awk '$1 ~ /^[0-9]+$/ { printf "%s=%s ", $1, $2 }')
assert_eq "$_rows" "1=1s 2=2s 3=4s " "the delays of the three restarts"
assert_contains "$_out" "Restart 4 is refused by restart-max-consecutive, 7s after" "the limit"

slinitctl --system --no-wait start zz607 > /dev/null 2>&1
_i=0
while [ "$(wc -l < /tmp/607-starts 2>/dev/null || echo 0)" -lt 4 ] && [ $_i -lt 40 ]; do
    sleep 1; _i=$((_i + 1))
done
sleep 5 # a fifth start would come within restart-delay-cap
assert_eq "$(wc -l < /tmp/607-starts)" "4" "one start and three restarts"
_gaps=$(awk 'NR > 1 { d = $1 - p; w = 2 ^ (NR - 2); printf "%s ", (d >= w - 0.1 && d < w * 2) ? "ok" : d } { p = $1 }' /tmp/607-starts)
assert_eq "$_gaps" "ok ok ok " "the restarts came after the delays shown"

rm -f /etc/slinit.d/zz607 /tmp/607-starts
test_summary
