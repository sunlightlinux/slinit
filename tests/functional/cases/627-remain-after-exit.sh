#!/bin/sh
# 627: remain-after-exit, from systemd units (RemainAfterExit= outside a
# oneshot): the service stays started when its process has ended cleanly,
# what that left in the cgroup lives until the stop, and the stop ends it.

key() { slinitctl --system show "$1" 2> /dev/null | sed -n "s/^$2=//p"; }
until_ok() { tries=0; until "$@"; do tries=$((tries + 1)); [ "$tries" -ge 200 ] && return 1; sleep 0.1; done; }
words() { tr '\n' ' ' < "/tmp/627-$1" 2> /dev/null | sed 's/ $//'; }
sleeps() { pgrep -f "^sleep $1\$" > /dev/null; }
gone() { ! sleeps "$1"; }
no_main() { case "$(key "$1" MainPID)" in "" | 0) return 0 ;; esac; return 1; }

for t in s:1111 f:2222; do
    s=test-627${t%:*} n=${t#*:}
    slinitctl --system start "$s" > /dev/null 2>&1
    until_ok no_main "$s"
    until_ok sleeps "$n"
    assert_eq "$(no_main "$s" && echo yes)" yes "$s: it has no main process"
    assert_eq "$(key "$s" State)" STARTED "$s: it stays started"
    assert_eq "$(key "$s" RemainAfterExit)" yes "$s: RemainAfterExit"
    assert_eq "$(words "${t%:*}")" run "$s: only its command has run"
    assert_eq "$(sleeps "$n" && echo yes)" yes "$s: the process it left is alive"
    slinitctl --system stop "$s" > /dev/null 2>&1
    assert_eq "$(key "$s" State)" STOPPED "$s: it stops"
    assert_eq "$(gone "$n" && echo yes)" yes "$s: with the process it left"
done
assert_eq "$(words s)" "run stop post" "the stop ran ExecStop= and ExecStopPost="
assert_eq "$(words f)" "run stop" "and for the forking one"

slinitctl --system start test-627x > /dev/null 2>&1
failed() { slinitctl --system is-failed test-627x > /dev/null 2>&1; }
until_ok failed
assert_eq "$(key test-627x State)" STOPPED "a command that fails is not kept"
assert_eq "$(key test-627x ExecMainStatus)" 3 "with its status"

test_summary
