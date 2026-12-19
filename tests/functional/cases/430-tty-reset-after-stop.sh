#!/bin/sh
# Test: tty-reset acts after the service too, and on the line settings
# (4.22.0), as systemd's TTYReset=.
#
# test-430 leaves /dev/tty9 in raw mode without echo when it is stopped, as
# a pager that was killed does. The terminal has to be usable again after the
# stop. test-430n, the same on /dev/tty8 without tty-reset, shows that the
# modes do stay there when nobody resets them. test-430b starts on a terminal
# that is raw already and has to find it reset.

tty_word() { # 1 = terminal, 2 = word of stty -a
    stty -a < "$1" 2>/dev/null | tr ' ;' '\n\n' | grep -x -- "$2"
}

# Somebody has the terminals open all along: the kernel itself resets a VT's
# line settings at its last close, and would hide what slinit does.
sleep 1000 < /dev/tty8 & hold8=$!
sleep 1000 < /dev/tty9 & hold9=$!

for s in "test-430 9 yes" "test-430n 8 no"; do
    set -- $s
    cat > /etc/slinit.d/$1 <<SVC
type = process
command = /bin/sh -c "stty raw -echo; : > /run/$1.raw; exec sleep 1000"
tty-path = /dev/tty$2
tty-reset = $3
SVC
    rm -f /run/$1.raw
    slinitctl --system start $1 >/dev/null 2>&1
    wait_for_service $1 "STARTED" 10
    i=0
    while [ ! -e /run/$1.raw ] && [ $i -lt 50 ]; do sleep 0.2; i=$((i + 1)); done
    assert_eq "$(tty_word /dev/tty$2 -icanon)" "-icanon" "$1 put /dev/tty$2 in raw mode"
    slinitctl --system stop $1 >/dev/null 2>&1
    wait_for_service $1 "STOPPED" 10
done

assert_eq "$(tty_word /dev/tty8 -icanon)" "-icanon" "without tty-reset the terminal stays raw"
assert_eq "$(tty_word /dev/tty9 icanon)" "icanon" "with tty-reset it is in line mode after the stop"
assert_eq "$(tty_word /dev/tty9 echo)" "echo" "and echoes"

# /dev/tty8 is still raw: the reset before the start.
cat > /etc/slinit.d/test-430b <<'SVC'
type = process
command = /bin/sh -c "stty -a > /run/test-430b.tmp; mv /run/test-430b.tmp /run/test-430b.modes; exec sleep 1000"
tty-path = /dev/tty8
tty-reset = yes
SVC
rm -f /run/test-430b.modes
slinitctl --system start test-430b >/dev/null 2>&1
wait_for_service test-430b "STARTED" 10
i=0
while [ ! -e /run/test-430b.modes ] && [ $i -lt 50 ]; do sleep 0.2; i=$((i + 1)); done
assert_eq "$(tr ' ;' '\n\n' < /run/test-430b.modes | grep -x icanon)" "icanon" "a service started on a raw terminal finds it reset"
slinitctl --system stop test-430b >/dev/null 2>&1
kill $hold8 $hold9

test_summary
