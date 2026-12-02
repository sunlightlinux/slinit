#!/bin/sh
# Test: start-on-clock-change and start-on-timezone-change (4.14.0).
#
# test-384c (start-on-clock-change) and test-384z
# (start-on-timezone-change) are scripted jobs that append a line per
# run; test-384n has neither and must never run. Loading starts none.
# `date -s` stepping the wall clock runs test-384c, once, and a second
# step runs it again (a finished scripted job is run again, as systemd
# runs a finished oneshot); test-384z stays put. Installing
# /etc/localtime (Etc/GMT-2, shipped in .d/rootfs: the image has no
# tzdata and boots with no /etc/localtime) runs test-384z and not
# test-384c. Before 4.14.0 OnClockChange=/OnTimezoneChange= had no
# slinit equivalent and nothing ran.
#
# Waits count sleeps rather than read `date +%s` across a step.

now=$(date +%s)
rm -f /run/test-384c.runs /run/test-384z.runs /run/test-384n.runs /etc/localtime
for n in c z n; do
    printf '#!/bin/sh\necho run >> /run/test-384%s.runs\n' "$n" > /run/test-384$n-job
    chmod +x /run/test-384$n-job
done
cat > /etc/slinit.d/test-384c <<'SVC'
type = scripted
command = /run/test-384c-job
start-on-clock-change = yes
manual = yes
SVC
cat > /etc/slinit.d/test-384z <<'SVC'
type = scripted
command = /run/test-384z-job
start-on-timezone-change = yes
manual = yes
SVC
cat > /etc/slinit.d/test-384n <<'SVC'
type = scripted
command = /run/test-384n-job
manual = yes
SVC
for n in c z n; do slinitctl --system status test-384$n >/dev/null 2>&1; done

# runs N: how many times test-384N ran.
runs() {
    if [ -f /run/test-384$1.runs ]; then wc -l < /run/test-384$1.runs | tr -d ' '; else echo 0; fi
}
# wait_runs N COUNT: up to 10 s (by sleeps) for test-384N to have run COUNT times.
wait_runs() {
    _i=0
    while [ "$(runs "$1")" != "$2" ] && [ $_i -lt 40 ]; do sleep 0.25; _i=$((_i + 1)); done
}

sleep 2
assert_eq "$(runs c):$(runs z):$(runs n)" "0:0:0" "loading runs none of the jobs"

date -s "@$((now + 3600))" >/dev/null 2>&1
wait_runs c 1
assert_eq "$(runs c)" "1" "a wall-clock step ran the start-on-clock-change job"
sleep 1
assert_eq "$(runs c):$(runs z):$(runs n)" "1:0:0" "once, and nothing else ran"
assert_service_state test-384c "STARTED" "the finished job is STARTED"

date -s "@$((now + 7200))" >/dev/null 2>&1
wait_runs c 2
assert_eq "$(runs c)" "2" "a second step ran the finished job again"

cp /usr/share/zoneinfo/Etc/GMT-2 /etc/localtime
wait_runs z 1
assert_eq "$(runs z)" "1" "installing /etc/localtime ran the start-on-timezone-change job"
sleep 1
assert_eq "$(runs c):$(runs z):$(runs n)" "2:1:0" "the zone change ran only that job"

# Put the clock back, roughly (another step: test-384c may run again),
# and leave no zone behind.
date -s "@$((now + 10))" >/dev/null 2>&1
rm -f /etc/localtime
for n in c z n; do
    slinitctl --system stop test-384$n >/dev/null 2>&1
    rm -f /etc/slinit.d/test-384$n /run/test-384$n-job
done

test_summary
