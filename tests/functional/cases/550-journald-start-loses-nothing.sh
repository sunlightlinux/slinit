#!/bin/sh
# 550: an event logged while slinit-journald starts is in its journal, once.
# The daemon asked PID 1 for its backlog before it bound its socket, and PID 1
# looked for a new socket only now and then: what was logged in between stayed
# in PID 1's memory until the daemon's next start.
D=/tmp/550; mkdir -p "$D"
for s in churn-550 end-550; do printf 'type = internal\n' > /etc/slinit.d/$s; done
re() { slinitctl --system restart "$1" > /dev/null 2>&1 || slinitctl --system start "$1" > /dev/null 2>&1; }
churn() { while [ ! -e "$D/stop" ]; do re churn-550; done; }
# The journal keeps microseconds, the ring nanoseconds: compare to the µs.
key() { sed -n 's/.*"ts":\([0-9]*\)[0-9][0-9][0-9][,}].*"msg":"\(\([^"\\]\|\\.\)*\)".*/\1 \2/p' | sort; }

missing=0; twice=0; seen=0; i=0
while [ "$i" -lt 10 ]; do
    i=$((i + 1)); J=$D/j$i; mkdir -p "$J"; rm -f "$D/stop" "$D/pid"
    [ $((i % 2)) = 0 ] && fmt=binary || fmt=jsonl
    churn & c=$!
    slinit-journald --format=$fmt --dir="$J" --pid-file="$D/pid" --admin-socket="$D/ctl" > /dev/null 2>> "$D/err" & jd=$!
    n=0; while [ ! -s "$D/pid" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
    : > "$D/stop"; wait "$c"
    # Once an entry from after the churn is on disk, all before it are.
    re end-550
    slinit-journalctl --no-pager -o json 2> /dev/null | key > "$D/ring"
    last=$(tail -n 1 "$D/ring")
    n=0
    while slinit-journalctl -D "$J" --no-pager -o json 2> /dev/null | key > "$D/disk"
          ! grep -qxF "$last" "$D/disk" && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
    kill "$jd"; wait "$jd" 2> /dev/null
    uniq "$D/disk" > "$D/disk.u"; uniq "$D/ring" > "$D/ring.u"
    m=$(comm -23 "$D/ring.u" "$D/disk.u" | wc -l)
    t=$(comm -13 "$D/ring" "$D/disk" | wc -l)
    [ "$m$t" = 00 ] || { echo "start $i, $fmt: missing $m, twice $t"; comm -3 "$D/ring" "$D/disk" | head -3; }
    missing=$((missing + m)); twice=$((twice + t)); seen=$(wc -l < "$D/ring")
done
[ "$seen" -gt 50 ] || skip_case "could not read PID 1's ring"
assert_eq "$missing" "0" "nothing logged while the daemon started is missing"
assert_eq "$twice" "0" "and nothing is there twice"
rm -rf "$D" /etc/slinit.d/churn-550 /etc/slinit.d/end-550
test_summary
