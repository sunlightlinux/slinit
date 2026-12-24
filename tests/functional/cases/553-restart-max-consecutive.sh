#!/bin/sh
# 553: restart-max-consecutive and stability-sec, from a slinit description
# and from a .service unit (systemd's RestartMaxConsecutive= and
# StabilitySec=; its TEST-07-PID1.restart-max-consecutive.sh).

runs() { wc -l < "/tmp/553-$1" 2> /dev/null || echo 0; }
key() { slinitctl --system show "$1" 2> /dev/null | sed -n "s/^$2=//p"; }
# until CMD... : up to 20 s for it to succeed
until_ok() { n=0; until "$@"; do n=$((n + 1)); [ "$n" -ge 200 ] && return 1; sleep 0.1; done; }
failed() { slinitctl --system is-failed "$1" > /dev/null 2>&1; }

# Two restarts, however little restart-limit-count minds, then failed.
for s in test-553n test-553u; do
    slinitctl --system --no-wait start "$s" > /dev/null 2>&1
    # is-failed says yes between two runs as well.
    three() { [ "$(runs "$s")" -ge 3 ] && failed "$s"; }
    until_ok three
    assert_eq "$(runs "$s")" 3 "$s: the first run and 2 restarts"
    assert_eq "$(key "$s" NConsecutiveRestarts)" 2 "$s: NConsecutiveRestarts"
    assert_eq "$(key "$s" RestartMaxConsecutive)" 2 "$s: RestartMaxConsecutive"
    assert_eq "$(key "$s" ActiveState)" failed "$s: it is failed"
    assert_eq "$(key "$s" ExecMainStatus)" 7 "$s: with the status of its last run"
    slinitctl --system reset-failed "$s" > /dev/null 2>&1
    assert_eq "$(key "$s" NConsecutiveRestarts)" 0 "$s: reset-failed forgets them"
done
assert_eq "$(key test-553u StabilityUSec)" 300000000 "5 minutes by default"
until_ok [ -e /tmp/553-rescue ]
assert_eq "$([ -e /tmp/553-rescue ] && echo yes)" yes "on-failure ran at the limit"

# Failed again; then a start by a dependent has the whole count too.
slinitctl --system --no-wait start test-553n > /dev/null 2>&1
six() { [ "$(runs test-553n)" -ge 6 ] && failed test-553n; }
until_ok six
assert_eq "$(runs test-553n)" 6 "a start after reset-failed: 2 restarts again"
slinitctl --system --no-wait start test-553a > /dev/null 2>&1
nine() { [ "$(runs test-553n)" -ge 9 ] && failed test-553n; }
until_ok nine
assert_eq "$(runs test-553n)" 9 "a start for a dependent: 2 restarts again"

# One that exits cleanly has not failed at its limit; a dependent that
# restarts by itself, after a delay, does not bring it back.
slinitctl --system --no-wait start test-553d > /dev/null 2>&1
until_ok failed test-553d
assert_eq "$(runs test-553c)" 3 "a clean exit, with a dependent restarted later: 2 restarts"
assert_eq "$(key test-553c ActiveState)" inactive "it has not failed"

# A stop asked for starts the count over, though the start comes at once.
slinitctl --system start test-553p > /dev/null 2>&1
one() { [ "$(key test-553p NConsecutiveRestarts)" = 1 ] && [ "$(key test-553p State)" = STARTED ]; }
until_ok one
assert_eq "$(key test-553p NConsecutiveRestarts)" 1 "one restart after the first run"
slinitctl --system --no-wait stop test-553p > /dev/null 2>&1
slinitctl --system start test-553p > /dev/null 2>&1
assert_eq "$(key test-553p State)" STARTED "started again"
assert_eq "$(key test-553p NConsecutiveRestarts)" 0 "stop and start: a new count"
slinitctl --system stop test-553p > /dev/null 2>&1

# Every run is stable: the limit of 1 is never reached.
slinitctl --system --no-wait start test-553s > /dev/null 2>&1
many() { [ "$(runs test-553s)" -ge 5 ]; }
until_ok many
assert_eq "$(many && echo yes)" yes "a service that is stable each time goes on being restarted"
slinitctl --system stop test-553s > /dev/null 2>&1

test_summary
