#!/bin/sh
# 367-user-manager: a templated service runs each instance as the user
# its name gives (run-as = $1, since 4.8.0), which is how a system
# provides user-manager@<uid>, the per-user service manager
# slinit-logind starts for a user's first session. user-manager@65534
# runs `slinit --user` as uid 65534, with its socket in /run/user/65534
# and its boot from /etc/slinit.d/user; a service it starts runs as that
# user too; stopping user-manager@65534 takes them all down. An instance
# whose name would choose the group (user-manager@65534:0) is refused,
# and so is one with no argument, which would run as root.

uid_of() {
    awk '/^Uid:/ { print $2; exit }' "/proc/$1/status" 2>/dev/null
}

# The user's manager reads its system services from /etc/slinit.d/user,
# where a system that provides user-manager ships its boot.
mkdir -p /etc/slinit.d/user
printf 'type = internal\n' > /etc/slinit.d/user/boot
printf 'type = process\ncommand = /bin/sleep 3600\n' > /etc/slinit.d/user/hello
mkdir -p /run/user/65534
chown 65534:65534 /run/user/65534
chmod 700 /run/user/65534

slinitctl --system start user-manager@65534 > /dev/null 2>&1
wait_for_service "user-manager@65534" "STARTED" 10
assert_service_state "user-manager@65534" "STARTED" "user-manager@65534 started"

pid=$(slinitctl --system status user-manager@65534 2>/dev/null | awk '/PID:/ { print $2; exit }')
assert_eq "$(uid_of "$pid")" "65534" "the user's manager runs as uid 65534"

n=0
while [ ! -S /run/user/65534/slinitctl ] && [ "$n" -lt 50 ]; do
    sleep 0.1; n=$((n + 1))
done
assert_eq "$(stat -c %u /run/user/65534/slinitctl 2>/dev/null)" "65534" \
    "its control socket is in the user's runtime directory, the user's"

slinitctl --socket-path /run/user/65534/slinitctl start hello > /dev/null 2>&1
hpid=$(slinitctl --socket-path /run/user/65534/slinitctl status hello 2>/dev/null | awk '/PID:/ { print $2; exit }')
assert_eq "$(uid_of "$hpid")" "65534" "a service of the user's manager runs as the user"

slinitctl --system stop user-manager@65534 > /dev/null 2>&1
wait_for_service "user-manager@65534" "STOPPED" 10
assert_service_state "user-manager@65534" "STOPPED" "user-manager@65534 stopped"
sleep 0.5
if [ -n "$hpid" ] && kill -0 "$hpid" 2>/dev/null; then
    assert_eq "running" "gone" "the user's services went with their manager"
else
    assert_eq "gone" "gone" "the user's services went with their manager"
fi

for inst in "user-manager@65534:0" "user-manager@"; do
    timeout 10 slinitctl --system start "$inst" > /dev/null 2>&1
    rc=$?
    if [ "$rc" -ne 0 ]; then
        assert_eq "refused" "refused" "$inst is refused"
    else
        assert_eq "started" "refused" "$inst is refused"
        slinitctl --system stop "$inst" > /dev/null 2>&1
    fi
done

test_summary
