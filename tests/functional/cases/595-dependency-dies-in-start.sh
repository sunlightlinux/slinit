#!/bin/sh
# 595: a dependency (depends-ms) dies for good while the services that need it
# are starting, with something of theirs launched: a process that is not ready
# yet, a scripted service's start-command, a bgprocess whose pid file is still
# to come. Each is STOPPING until that has ended, and a shutdown waits for it
# (4.24.0; they were STOPPED at once, and what ran was left to itself). The
# shutdown is a soft reboot, after which this script runs again.
# Before that, a real EAGAIN: a restart whose run-as user is at its limit of
# processes is tried until there is room.

D=/595
ctl() { slinitctl --system "$@"; }
lines() { cat "$D/$1" 2>/dev/null | wc -l; }
main() { ctl status "$1" 2>/dev/null | awk '/PID:/ { print $2; exit }'; }
until_ok() { n=0; until "$@"; do n=$((n + 1)); [ "$n" -ge 200 ] && return 1; sleep 0.1; done; }

if [ -e $D/round2 ]; then
    assert_contains "$(tr '\0' ' ' < /proc/1/cmdline)" "restore-from-snapshot" "the soft reboot took place"
    assert_eq "$(lines over-p)" 2 "the shutdown waited for the process"
    assert_eq "$(lines down-s)" 2 "and for the stop-command after the start-command"
    assert_eq "$(lines over-b)" 2 "and for the daemon"
    test_summary
    return $?
fi
mkdir -p $D
chmod 755 $D

# --- a user at its limit of processes ---------------------------------------
cat > $D/crowd.sh <<'EOT'
for i in $(seq 60); do sleep 59501 & done
wait
EOT
cat > /etc/slinit.d/crowd-595 <<'EOT'
type = process
command = /bin/sh /595/crowd.sh
run-as = 5950:5950
EOT
# rlimit-nproc is set on the process once it runs; one slinit itself has is
# there when the program is executed.
mkdir -p $D/nest
echo 'type = internal' > $D/nest/boot
cat > $D/nest/room <<'EOT'
type = process
command = /bin/sleep 59500
run-as = 5950:5950
restart = yes
restart-limit-count = 0
EOT
cat > $D/nest.sh <<'EOT'
ulimit -u 40 2>/dev/null || ulimit -p 40
exec /sbin/slinit --user --socket-path /595/nest.sock --services-dir /595/nest --log-file /595/nest.log
EOT
setsid sh $D/nest.sh < /dev/null > $D/nest.out 2>&1 &
nest=$!
room() { slinitctl -p $D/nest.sock "$@" 2>/dev/null; }
room_state() { room status room | awk '/State:/ { print $2; exit }'; }
room_up() { [ "$(room_state)" = STARTED ]; }
short() { grep -q "room.*out of processes" $D/nest.log 2>/dev/null; }
crowded() { [ "$(ps -o args | grep -c '^sleep 59501')" -ge 60 ]; }
until_ok [ -S $D/nest.sock ]
room start room > /dev/null
until_ok room_up
assert_eq "$? $(grep 'Max processes' /proc/$nest/limits | awk '{ print $3 }')" "0 40" "a slinit with a limit of processes starts the service"
ctl start crowd-595 > /dev/null 2>&1
until_ok crowded
assert_eq "$?" 0 "the user has 60 processes"
kill -9 "$(room status room | awk '/PID:/ { print $2; exit }')"
until_ok short
assert_eq "$? $(room_state)" "0 STOPPED" "there is no process to be had for its restart"
ctl stop crowd-595 > /dev/null 2>&1
until_ok room_up
assert_eq "$?" 0 "it comes back once there is room"
kill $nest
wait $nest

# --- the three starts -------------------------------------------------------
# Each script is told the round, and /595/go1 and go2 let it go on.
cat > $D/dep <<'EOT'
#!/bin/sh
while :; do sleep 0.1; done
EOT
cat > $D/p.sh <<'EOT'
r=$(cat /595/round)
over() {
    # In the second round slinit is shutting down by now.
    [ "$r" = 2 ] && { sleep 3; touch /595/go2; }
    until [ -e /595/go$r ]; do sleep 0.1; done
    echo x >> /595/over-p
    exit 0
}
trap over INT
trap '' TERM
echo x >> /595/up-p
while :; do sleep 0.1; done
EOT
cat > $D/s.sh <<'EOT'
r=$(cat /595/round)
echo x >> /595/up-s
until [ -e /595/go$r ]; do sleep 0.1; done
EOT
cat > $D/daemon.sh <<'EOT'
r=$(cat /595/round)
trap 'echo x >> /595/over-b; exit 0' TERM
until [ -e /595/go$r ]; do sleep 0.1; done
echo $$ > /595/b.pid
while :; do sleep 0.1; done
EOT
cat > $D/b.sh <<'EOT'
: > /595/b.pid
sh /595/daemon.sh > /dev/null 2>&1 &
echo $$ > /595/launcher$(cat /595/round)
EOT
cat > /etc/slinit.d/d-595 <<'EOT'
type = process
command = /595/dep
restart = yes
EOT
cat > /etc/slinit.d/p-595 <<'EOT'
type = process
command = /bin/sh /595/p.sh
ready-notification = pipefd:3
stop-timeout = 40
depends-ms = d-595
EOT
cat > /etc/slinit.d/s-595 <<'EOT'
type = scripted
command = /bin/sh /595/s.sh
stop-command = /bin/sh -c "echo x >> /595/down-s"
depends-ms = d-595
EOT
cat > /etc/slinit.d/b-595 <<'EOT'
type = bgprocess
command = /bin/sh /595/b.sh
pid-file = /595/b.pid
stop-timeout = 40
depends-ms = d-595
EOT
states() { echo "$(svc_state p-595) $(svc_state s-595) $(svc_state b-595)"; }
stopping() { [ "$(states)" = "STOPPING STOPPING STOPPING" ]; }
launched() {
    [ "$(lines up-p) $(lines up-s)" = "$1 $1" ] && [ -s $D/launcher$1 ] &&
        [ ! -e "/proc/$(cat $D/launcher$1)" ]
}
# round N: start them for the Nth time, and have the dependency die, whose
# program cannot be executed any more.
round() {
    echo "$1" > $D/round
    chmod 755 $D/dep
    ctl start d-595 > /dev/null 2>&1
    wait_for_service d-595 STARTED 10
    for s in p s b; do ctl --no-wait start $s-595 > /dev/null 2>&1; done
    until_ok launched "$1"
    assert_eq "$? $(states)" "0 STARTING STARTING STARTING" "round $1: all three are starting"
    chmod 644 $D/dep
    kill -9 "$(main d-595)"
    # Not until d-595 is STOPPED: it is that before its restart too.
    until_ok stopping
    assert_eq "$(states)" "STOPPING STOPPING STOPPING" "round $1: they stop, with what they launched running"
}

round 1
touch $D/go1
for s in p s b; do wait_for_service $s-595 STOPPED 15; done
assert_eq "$(states)" "STOPPED STOPPED STOPPED" "they have stopped"
assert_eq "$(lines over-p) $(lines down-s) $(lines over-b)" "1 1 1" "process, stop-command and daemon came to their end"
ctl is-failed s-595 > /dev/null 2>&1
assert_eq "$?" 0 "the start has failed"

round 2
# The run after the reboot tells only of itself.
[ "$_TESTS_FAILED" -eq 0 ] || { test_summary; return 1; }
touch $D/round2
out=$(ctl soft-reboot 2>&1)
sleep 40
assert_eq "the same image" "a new one" "soft-reboot ($out)"
test_summary
