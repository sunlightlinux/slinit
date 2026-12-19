#!/bin/sh
# Test: what a Type=oneshot unit prints reaches the journal (4.22.0).
#
# systemd's default is StandardOutput=journal. A oneshot becomes a scripted
# service, whose output slinit dropped: log-type = journal was for
# type = process only.

# The lines are written by a reader of their own, after the command's exit.
journal_has() { # unit text
    i=0
    while [ $i -lt 50 ]; do
        slinit-journalctl -u "$1" -o cat 2>/dev/null | grep -c -- "$2" | grep -qv '^0$' && { echo yes; return; }
        sleep 0.2; i=$((i + 1))
    done
    echo no
}

slinitctl --system start test-432 >/dev/null 2>&1
wait_for_service test-432 "STARTED" 10
assert_eq "$(journal_has test-432 oneshot-up-432)" "yes" "the start command's stdout is in the journal"
assert_eq "$(journal_has test-432 oneshot-err-432)" "yes" "and its stderr"
slinitctl --system stop test-432 >/dev/null 2>&1
wait_for_service test-432 "STOPPED" 10
assert_eq "$(journal_has test-432 oneshot-down-432)" "yes" "and the stop command's output"

# The unit without output runs after the one whose lines have arrived.
slinitctl --system start test-432n >/dev/null 2>&1
wait_for_service test-432n "STARTED" 10
slinitctl --system start test-432 >/dev/null 2>&1
wait_for_service test-432 "STARTED" 10
assert_eq "$(slinit-journalctl -u test-432n -o cat 2>/dev/null | grep -c oneshot-quiet-432)" "0" "StandardOutput=null keeps a unit's output out"

test_summary
