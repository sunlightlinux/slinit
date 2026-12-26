#!/bin/sh
# Test: a .path unit's PathExistsGlob= (4.25.0).
#
# test-652.path names /run/test-652/*.{req,job}, a directory that does
# not exist when the unit is loaded. A name that does not match starts
# nothing; one that does starts the service with TRIGGER_PATH set to the
# file, which it removes, and the next one starts it again. Before
# 4.25.0 a pattern was left out with a warning.

rm -rf /run/test-652 /run/test-652.log
slinitctl --system status test-652 >/dev/null 2>&1

out=$(timeout 10 slinitctl --system list-paths 2>&1)
assert_contains "$out" "PathExistsGlob" "list-paths names the pattern's condition"

# log_has LINE: waits up to 10 s for the job to have logged it.
log_has() {
    _i=0
    while [ $_i -lt 50 ]; do
        grep -qxF "$1" /run/test-652.log 2>/dev/null && return 0
        _i=$((_i + 1))
        sleep 0.2
    done
    return 1
}

mkdir /run/test-652
touch /run/test-652/a.tmp /run/test-652/.b.req
sleep 1
assert_exit_code "test -e /run/test-652.log" 1 "names the pattern does not match start nothing"
mv /run/test-652/a.tmp /run/test-652/a.req
log_has /run/test-652/a.req; rc=$?
assert_eq "$rc" "0" "a match started the service, with TRIGGER_PATH the file"
wait_for_service test-652 "STOPPED" 10
touch /run/test-652/c.job
log_has /run/test-652/c.job; rc=$?
assert_eq "$rc" "0" "the next match started it again"
assert_eq "$(wc -l < /run/test-652.log | tr -d ' ')" "2" "one run for each file"

slinitctl --system stop test-652 >/dev/null 2>&1
slinitctl --system unload test-652 >/dev/null 2>&1
rm -rf /run/test-652 /run/test-652.log
test_summary
