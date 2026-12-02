#!/bin/sh
# Test: start-on-calendar follows a wall-clock step (4.14.0).
#
# A calendar timer is a Go timer counting on the monotonic clock. test-377
# is set for a minute about half an hour ahead; the wall clock is then
# stepped to three seconds before it. The job must run within seconds:
# slinit sees the step (timerfd TFD_TIMER_CANCEL_ON_SET) and re-arms the
# timer. Before, it ran half an hour of monotonic time later.
#
# Nothing here reads `date +%s` across the step for a timeout
# (wait_for_service does): waits count sleeps instead.

now=$(date +%s)
# The start of a minute 30 to 31 minutes ahead, in local time.
target=$(( (now / 60 + 31) * 60 ))
hm=$(date -d "@$target" +%H:%M 2>/dev/null)
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -z "$hm" ]; then
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: date -d @epoch not supported here"
    test_summary
    return 1
fi
echo "OK: job set for $hm (epoch $target), now $now"

rm -f /run/test-377.runs
printf '#!/bin/sh\ndate +%%s >> /run/test-377.runs\n' > /run/test-377-job
chmod +x /run/test-377-job
cat > /etc/slinit.d/test-377 <<SVC
type = scripted
command = /run/test-377-job
start-on-calendar = *-*-* $hm:00
manual = yes
SVC
slinitctl --system status test-377 >/dev/null 2>&1
sleep 2
assert_exit_code "test -e /run/test-377.runs" 1 "the job does not run at load"

date -s "@$((target - 3))" >/dev/null 2>&1
stepped=$(date +%s)
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ "$stepped" -ge $((target - 4)) ] && [ "$stepped" -lt "$target" ]; then
    echo "OK: wall clock stepped to $stepped, 3 s before the job"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: date -s did not step the clock (now $stepped, wanted $((target - 3)))"
fi

i=0
while [ ! -s /run/test-377.runs ] && [ $i -lt 40 ]; do
    sleep 0.25
    i=$((i + 1))
done
ran=$(head -1 /run/test-377.runs 2>/dev/null)
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -n "$ran" ] && [ "$ran" -ge "$target" ] && [ "$ran" -le $((target + 5)) ]; then
    echo "OK: the job ran at $ran, on time after the step"
else
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: the job did not run within 10 s of the step (ran: '${ran:-never}', due $target)"
fi
assert_eq "$(wc -l < /run/test-377.runs 2>/dev/null | tr -d ' ')" "1" "it ran once"

# Put the clock back, roughly.
date -s "@$(( now + 15 ))" >/dev/null 2>&1

test_summary
