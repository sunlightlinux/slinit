#!/bin/sh
# 613: slinit-journald serves systemd-journald's client sockets when asked:
# the native one, with a datagram and a memfd, and the stdout one. The
# sender is the kernel's word, and a socket somebody serves is left alone
# (since 4.24.0).
[ -x /usr/bin/test-journal-client ] || skip_case "no test-journal-client in the image"
a='' b=''; D=/tmp/613; J=/run/systemd/journal; mkdir -p "$D"
start() { # NAME ARGS...
    n=$1; shift
    slinit-journald --dir="$D/$n" --socket="$D/$n.ev" --control-socket= --pid-file="$D/$n.pid" --admin-socket= "$@" > /dev/null 2> "$D/$n.err" &
    eval "$n=\$!"
    i=0; while [ ! -s "$D/$n.pid" ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done
}
get() { slinit-journalctl --directory "$D/a" -o export "$@" 2> /dev/null; }

start a --native-socket="$J/socket" --stdout-socket="$J/stdout"
assert_eq "$([ -S "$J/socket" ] && [ -S "$J/stdout" ] && echo yes)" "yes" "both sockets are there"
assert_eq "$([ -e /run/systemd/system ] || echo no)" "no" "and nothing that says systemd runs"

printf 'MESSAGE=from native\nPRIORITY=3\nSYSLOG_IDENTIFIER=id613\nCODE_FILE=a.c\n_PID=1\n_COMM=fake\n' | test-journal-client native "$J/socket"
printf 'MESSAGE=from memfd\nKIND613=memfd\n' | test-journal-client memfd "$J/socket"
printf 'st613\n\n30\n1\n0\n0\n0\nplain line\n<3>line with a level\n' | test-journal-client stream "$J/stdout"
i=0; while [ "$(get | grep -c '^MESSAGE=')" -lt 4 ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done

e=$(get CODE_FILE=a.c)
assert_contains "$e" "MESSAGE=from native" "a native entry is found by one of its fields"
assert_contains "$e" "SYSLOG_IDENTIFIER=id613" "with its identifier"
assert_contains "$e" "PRIORITY=3" "and priority"
assert_contains "$e" "_COMM=test-journal-cl" "the sender is the kernel's word, not its own"
assert_contains "$(get KIND613=memfd)" "MESSAGE=from memfd" "an entry in a memfd is read"
e=$(get SYSLOG_IDENTIFIER=st613)
assert_contains "$e" "MESSAGE=plain line" "a line of a stream is an entry"
assert_contains "$(get -p err SYSLOG_IDENTIFIER=st613)" "MESSAGE=line with a level" "and its <N> is the priority"

start b --native-socket="$J/socket" --stdout-socket="$J/stdout"
assert_contains "$(cat "$D/b.err")" "native-socket is off" "a second daemon leaves the native socket alone"
assert_contains "$(cat "$D/b.err")" "stdout-socket is off" "and the stdout one"
kill "$b"; wait "$b" 2> /dev/null
printf 'MESSAGE=still\nLAST613=1\n' | test-journal-client native "$J/socket"
i=0; while [ -z "$(get LAST613=1)" ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done
assert_contains "$(get LAST613=1)" "MESSAGE=still" "which the first still serves"

kill "$a"; wait "$a" 2> /dev/null; cat "$D/a.err"
assert_eq "$(ls "$J")" "" "the sockets go with the daemon"
rm -rf "$D" "$J"
test_summary
