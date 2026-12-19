#!/bin/sh
# Test: a .path unit starts its Type=oneshot service at every change, not
# for the first one alone (4.23.0, start-on-path-rerun).
#
# test-502-spool.service takes the files its .path unit's directory holds
# and notes their names. A oneshot stays STARTED in slinit once its command
# has run, and its path was not watched again until it was stopped.

rm -rf /run/test-502 /run/test-502.runs
slinitctl --system status test-502-spool >/dev/null 2>&1
assert_service_state test-502-spool "STOPPED" "loading the service starts nothing"
for f in one two three; do
	# Touched until it is taken: PathChanged= does not see a change made
	# while the job before is still ending, in systemd neither.
	i=0
	until grep -qx "$f" /run/test-502.runs 2>/dev/null || [ $i -ge 100 ]; do
		touch "/run/test-502/$f"
		sleep 0.1
		i=$((i + 1))
	done
	assert_eq "$(grep -x "$f" /run/test-502.runs 2>/dev/null | head -n 1)" "$f" "the job ran for file $f"
done
slinitctl --system stop test-502-spool >/dev/null 2>&1

test_summary
