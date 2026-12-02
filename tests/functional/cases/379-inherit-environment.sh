#!/bin/sh
# Test: inherit-environment, and systemd's PassEnvironment= (4.14.0).
#
# The kernel puts SL379_A=one and SL379_B=two (from .d/kernel-args) in
# PID 1's own environment. inherit-environment names the ones of those
# a service inherits; environment= and env-file variables always arrive,
# and so does PATH. A unit's PassEnvironment= maps to it, and an empty
# PassEnvironment= passes none. Before 4.14.0 there was no
# inherit-environment, and PassEnvironment= was dropped, so every
# service inherited all of slinit's environment.

# The premise: the variables are in PID 1's environment.
penv=$(tr '\0' '\n' < /proc/1/environ)
assert_contains "$penv" "SL379_A=one" "SL379_A is in PID 1's environment"
assert_contains "$penv" "SL379_B=two" "SL379_B is in PID 1's environment"

cat > /run/test-379-rec <<'SH'
#!/bin/sh
printf 'A=%s B=%s C=%s D=%s path=%s\n' "$SL379_A" "$SL379_B" "$SL379_C" "$SL379_D" \
    "${PATH:+set}" > "$1.tmp"
mv "$1.tmp" "$1"
exec sleep 1000
SH
chmod +x /run/test-379-rec
echo 'SL379_D=four' > /run/test-379.env
rm -f /run/test-379.all /run/test-379.n /run/test-379.u /run/test-379.e

# Control: without the setting, both are inherited.
cat > /etc/slinit.d/test-379all <<'SVC'
type = process
command = /run/test-379-rec /run/test-379.all
SVC
cat > /etc/slinit.d/test-379n <<'SVC'
type = process
command = /run/test-379-rec /run/test-379.n
inherit-environment = SL379_B
environment = SL379_C=three
env-file = /run/test-379.env
SVC

# run SVC FILE: start SVC, wait up to 5 s for it to write FILE, print it.
run() {
    slinitctl --system start "$1" >/dev/null 2>&1
    wait_for_service "$1" "STARTED" 10
    _i=0
    while [ ! -s "$2" ] && [ $_i -lt 25 ]; do sleep 0.2; _i=$((_i + 1)); done
    cat "$2" 2>/dev/null
}

assert_eq "$(run test-379all /run/test-379.all)" "A=one B=two C= D= path=set" \
    "without inherit-environment the service inherits both"
assert_eq "$(run test-379n /run/test-379.n)" "A= B=two C=three D=four path=set" \
    "inherit-environment = SL379_B: only B of slinit's own; environment, env-file and PATH kept"
out=$(slinitctl --system show test-379n 2>&1)
assert_contains "$out" "InheritEnvironment=SL379_B" "show prints InheritEnvironment"
assert_eq "$(run test-379u /run/test-379.u)" "A=one B= C=three D=four path=set" \
    "PassEnvironment=SL379_A: only A; Environment= and EnvironmentFile= kept"
assert_eq "$(run test-379e /run/test-379.e)" "A= B= C=three D= path=set" \
    "an empty PassEnvironment= passes none of slinit's own"

for s in test-379all test-379n test-379u test-379e; do
    slinitctl --system stop "$s" >/dev/null 2>&1
done
rm -f /etc/slinit.d/test-379all /etc/slinit.d/test-379n /run/test-379-rec /run/test-379.env \
    /run/test-379.all /run/test-379.n /run/test-379.u /run/test-379.e

test_summary
