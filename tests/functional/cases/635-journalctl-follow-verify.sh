#!/bin/sh
# 635-journalctl-follow-verify: a follow that is ended stores its cursor and
# the next one goes on after it; --verify does not pass for a journal that
# it was not told of; a device node matches what the kernel logged for the
# devices it is on.

wait_for_service "boot" "STARTED" 15

_cur=/tmp/cursor635
_out=/tmp/follow635
rm -f "$_cur" "$_out"

# follow TEXT: follows until TEXT is shown, then ends the follow.
follow() {
    slinit-journalctl -f -t probe635 -o cat --cursor-file="$_cur" > "$_out" 2>&1 &
    _pid=$!
    _i=0
    while [ "$_i" -lt 50 ] && ! grep -q "$1" "$_out"; do
        _i=$((_i + 1))
        sleep 0.2
    done
    kill -TERM "$_pid"
    wait "$_pid"
}

printf '<30>probe635: first\n' > /dev/kmsg
follow first
assert_eq "$?" "0" "a follow ended by SIGTERM exits 0"
assert_eq "$(cat "$_out")" "first" "the first follow"
assert_contains "$(cat "$_cur")" "s=" "the cursor is stored"
assert_eq "$(slinit-journalctl -t probe635 -o json | grep -c "\"__CURSOR\":\"$(cat "$_cur")\"")" "1" "it is the entry's in JSON"
printf '<30>probe635: second\n' > /dev/kmsg
follow second
assert_eq "$(cat "$_out")" "second" "the next follow shows only what is new"

for _args in "--file=" "--directory=" "--machine=" "--user" "-M none635"; do
    # shellcheck disable=SC2086 # two words in the last
    if slinit-journalctl --verify $_args > "$_out" 2>&1; then
        _rc=0
    else
        _rc=$?
    fi
    if [ "$_rc" -ne 0 ] && ! grep -q OK "$_out"; then
        _ok=refused
    else
        _ok="exit $_rc: $(cat "$_out")"
    fi
    assert_eq "$_ok" "refused" "--verify $_args"
done

assert_eq "$(slinit-journalctl --list-boots -o json-seq | od -An -tx1 -N2 | tr -d ' \n')" "1e5b" "--list-boots -o json-seq is a record"

if [ -e /dev/rtc0 ]; then
    slinit-journalctl -o cat /dev/rtc0 > "$_out" 2>&1
    assert_eq "$?" "0" "a device node is a match"
    _want=$(slinit-journalctl -k -o cat | grep -c '^rtc_cmos .*rtc0')
    assert_eq "$([ "$_want" -gt 0 ] && echo some)" "some" "the kernel logged something of /dev/rtc0"
    assert_eq "$(grep -c '^rtc_cmos .*rtc0' "$_out")" "$_want" "the messages of /dev/rtc0's driver"
fi

rm -f "$_cur" "$_out"
test_summary
