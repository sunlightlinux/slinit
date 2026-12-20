#!/bin/sh
# 551: a long line full of characters that JSON writes as six reaches the
# journal of a running slinit-journald. Until 4.23.0 its datagram did not fit
# the socket, and one too large for any event was not even in slinit's memory.
# The kernel may have no piece of memory that large; then the journal says that
# events did not get through, and has them after the daemon's next start.
D=/tmp/551; mkdir -p "$D/j"
printf '%s\n' 'type = process' 'command = /bin/sh /tmp/551/print' 'log-type = journal' 'restart = false' > /etc/slinit.d/long-551
cat > "$D/print" <<'P'
line() { head -c "$2" /dev/zero | tr '\000' '\001' | sed "s/^/$1/"; echo; }
line fits-551 80000
line cut-551 250000
echo last-551
sleep 1000
P
slinit-journald --format=jsonl --dir="$D/j" --pid-file="$D/pid" --admin-socket="$D/ctl" > /dev/null 2> "$D/err" & jd=$!
n=0; while [ ! -s "$D/pid" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
slinitctl --system start long-551 > /dev/null 2>&1
n=0
while ! slinit-journalctl -D "$D/j" --no-pager -o cat 2> /dev/null | grep -q '^last-551' && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
[ "$n" -lt 100 ] && w=yes || w=no
assert_eq "$w" yes "the line after them is in the journal"
size() { cat "$D"/j/*.jsonl | grep "\"msg\":\"$1" | wc -c; }
a=$(size fits-551); b=$(size cut-551)
stop() { kill "$jd"; wait "$jd" 2> /dev/null; }
path=live
if [ "$a" = 0 ] || [ "$b" = 0 ]; then
    path="not live: $a and $b bytes"
    n=0; while [ "$(size '[0-9]* events did not get through')" = 0 ] && [ "$n" -lt 30 ]; do sleep 0.1; n=$((n + 1)); done
    assert_eq "$([ "$n" -lt 30 ] && echo yes)" yes "the journal says that they did not get through"
    stop; rm -f "$D/pid" "$D"/j/*
    slinit-journald --format=jsonl --dir="$D/j" --pid-file="$D/pid" --admin-socket="$D/ctl" > /dev/null 2>> "$D/err" & jd=$!
    n=0; while [ ! -s "$D/pid" ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
    slinit-journalctl --sync --pid-file="$D/pid" > /dev/null 2>&1
    n=0
    while a=$(size fits-551); b=$(size cut-551); { [ "$a" = 0 ] || [ "$b" = 0 ]; } && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n + 1)); done
fi
echo "encoded: $a and $b bytes; $path"
[ "$a" -gt 480000 ] && w=whole || w="$a bytes"
assert_eq "$w" whole "a line of 80000 such characters"
[ "$b" -gt 480000 ] && [ "$b" -le 524289 ] && w=cut || w="$b bytes"
assert_eq "$w" cut "one of 250000, cut to what an event holds"
slinitctl --system stop long-551 > /dev/null 2>&1
stop; cat "$D/err"
rm -rf "$D" /etc/slinit.d/long-551
test_summary
