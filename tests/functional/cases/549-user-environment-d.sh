#!/bin/sh
# 549-user-environment-d: the services of a user instance have the
# variables environment.d sets (since 4.23.0), as under systemd --user: a
# file in /etc hides the one of its name in /usr/lib, a value may refer to
# what was set before it, and the system instance does not read them.

mkdir -p /etc/slinit.d/user /etc/environment.d /usr/lib/environment.d
printf 'type = internal\n' > /etc/slinit.d/user/boot
printf 'type = scripted\ncommand = /bin/sh -c "env > /run/user/65534/env.tmp; mv /run/user/65534/env.tmp /run/user/65534/env"\n' \
    > /etc/slinit.d/user/showenv
printf 'E549_A=lib\n' > /usr/lib/environment.d/10-a.conf
printf 'E549_A=etc\n' > /etc/environment.d/10-a.conf
printf 'E549_B=${E549_A}:${E549_NONE:-default}\n' > /usr/lib/environment.d/20-b.conf
printf 'E549_MASKED=1\n' > /usr/lib/environment.d/30-c.conf
ln -s /dev/null /etc/environment.d/30-c.conf
mkdir -p /run/user/65534
chown 65534:65534 /run/user/65534
chmod 700 /run/user/65534

slinitctl --system start user-manager@65534 > /dev/null 2>&1
wait_for_service "user-manager@65534" "STARTED" 10
n=0
while [ ! -S /run/user/65534/slinitctl ] && [ "$n" -lt 100 ]; do
    sleep 0.1; n=$((n + 1))
done
slinitctl --socket-path /run/user/65534/slinitctl start showenv > /dev/null 2>&1

val() { sed -n "s/^$1=//p" /run/user/65534/env 2>/dev/null; }
assert_eq "$(val E549_A)" "etc" "the file in /etc hides the one in /usr/lib"
assert_eq "$(val E549_B)" "etc:default" "a value refers to the variables before it"
assert_eq "$(val E549_MASKED)" "" "a link to /dev/null takes a file away"

sys=$(slinitctl --system getallenv-global 2>/dev/null | grep -c E549_)
assert_eq "$sys" "0" "the system instance has none of them"

slinitctl --system stop user-manager@65534 > /dev/null 2>&1
wait_for_service "user-manager@65534" "STOPPED" 10
rm -f /etc/environment.d/10-a.conf /etc/environment.d/30-c.conf \
    /usr/lib/environment.d/10-a.conf /usr/lib/environment.d/20-b.conf /usr/lib/environment.d/30-c.conf

test_summary
