#!/bin/sh
# Test: the credentials the machine was started with (SMBIOS OEM strings,
# kernel command line) are slinit's own, and load-credential = NAME,
# import-credential and condition-credential find them.

for s in byname-svc import-svc cond-yes; do
    wait_for_service "$s" "STARTED" 15
done
i=0
while [ $i -lt 20 ]; do
    [ -s /tmp/659-bin ] && [ -s /tmp/659-env ] &&
        grep -q '^with-default=' /tmp/659-byname 2>/dev/null && break
    i=$((i + 1))
    sleep 1
done

val() { sed -n "s/^$1=//p" /tmp/659-byname 2>/dev/null; }
assert_eq "$(val from-smbios)" "smbios=secret" "a credential by name, from SMBIOS"
assert_eq "$(val renamed)" "cmdline-secret" "one from the kernel command line, under another name"
assert_eq "$(val with-default)" "given" "the machine's value replaces the set-credential"
assert_eq "$(val own-default)" "default" "without one the set-credential stays"
assert_eq "$(grep -c nowhere /tmp/659-byname)" "0" "a credential that is nowhere is left out"

assert_eq "$(tr '\n' ' ' < /tmp/659-import)" "bin from-cmdline from-smbios " "import-credential takes them"
assert_eq "$(tr -d ' \n' < /tmp/659-bin)" "0001" "a binary credential"
[ -e /tmp/659-cond-no ] && ran=yes || ran=no
assert_eq "$ran" "no" "condition-credential of one that is nowhere"

assert_eq "$(stat -c '%a %u' /run/credentials/@system)" "700 0" "/run/credentials/@system is root's alone"
assert_eq "$(stat -c '%a' /run/credentials/@system/from-smbios)" "400" "its files are 0400"
grep -q ' /run/credentials/@system tmpfs ro,' /proc/mounts && ro=yes || ro=no
assert_eq "$ro" "yes" "a read-only tmpfs"
assert_eq "$(grep -c CREDENTIALS_DIRECTORY /tmp/659-env)" "0" "a service without credentials is not pointed at them"

test_summary
