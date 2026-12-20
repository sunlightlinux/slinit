#!/bin/sh
# 397: slinit-journalctl --rotate --vacuum-size=1 empties the journal of a
# running slinit-journald, in both formats: what was written before is
# gone, and the daemon goes on recording. Until 4.21.1 the vacuum option
# was dropped without a word and nothing was removed.

printf '%s\n' 'type = internal' > /etc/slinit.d/old-397
printf '%s\n' 'type = internal' > /etc/slinit.d/new-397
printf '%s\n' 'type = internal' > /etc/slinit.d/mark-397

has() { slinit-journalctl -D "$D" --no-pager 2>/dev/null | grep -c "$1"; }
wait_has() {
    n=0
    while [ "$(has "$1")" = 0 ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
}

for fmt in jsonl binary; do
    D=/tmp/397-$fmt
    mkdir -p "$D"
    slinitctl --system restart old-397 > /dev/null 2>&1 || slinitctl --system start old-397 > /dev/null 2>&1
    slinit-journald --format=$fmt --dir="$D" --pid-file=/tmp/397.pid \
        --admin-socket=/tmp/397.ctl > /dev/null 2> /tmp/397.log &
    jd=$!
    # A start is more than one entry, and the rotation must not come between
    # them: they are written in order, so all are there once a later one is.
    slinitctl --system restart mark-397 > /dev/null 2>&1 || slinitctl --system start mark-397 > /dev/null 2>&1
    wait_has mark-397
    [ "$(has old-397)" != 0 ] && w=yes || w=no
    assert_eq "$w" "yes" "$fmt: the journal has the old entries"

    out=$(slinit-journalctl --rotate --vacuum-size=1 --pid-file=/tmp/397.pid -D "$D" 2>&1)
    assert_eq "$?" "0" "$fmt: --rotate --vacuum-size=1 succeeds ($out)"
    assert_eq "$(has old-397)" "0" "$fmt: the old entries are gone"

    # More than once: what PID 1 logs just after a daemon has bound its
    # socket can miss it, as PID 1 looks for a new socket only now and then.
    # That is not what this case is about.
    k=0
    while [ "$(has new-397)" = 0 ] && [ "$k" -lt 20 ]; do
        slinitctl --system restart new-397 > /dev/null 2>&1 || slinitctl --system start new-397 > /dev/null 2>&1
        sleep 0.5; k=$((k + 1))
    done
    [ "$(has new-397)" != 0 ] && w=yes || w=no
    assert_eq "$w" "yes" "$fmt: the daemon goes on recording"

    # Again, at once after the rotation before: the jsonl daemon may still
    # be compressing.
    i=0; bad=0
    while [ "$i" -lt 10 ]; do
        slinitctl --system restart new-397 > /dev/null 2>&1
        slinit-journalctl -q --rotate --vacuum-size=1 --pid-file=/tmp/397.pid -D "$D" > /dev/null 2>&1 || bad=$((bad + 1))
        left=$(ls "$D" | grep -cE '\.gz$|\.[0-9]+\.jsonl$')
        [ "$left" = 0 ] || { bad=$((bad + 1)); ls -l "$D"; }
        i=$((i + 1))
    done
    assert_eq "$bad" "0" "$fmt: ten more in a row each leave no rotated file"
    kill "$jd"; wait "$jd" 2>/dev/null
    cat /tmp/397.log
done
rm -f /etc/slinit.d/old-397 /etc/slinit.d/new-397 /etc/slinit.d/mark-397
test_summary
