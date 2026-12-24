#!/bin/sh
# 609-sysctl-save-verify: slinit-sysctl --save, --revert and --verify
# (since 4.24.0), against the real /proc/sys.

_printk=$(cat /proc/sys/kernel/printk)
_swap=$(cat /proc/sys/vm/swappiness)

slinit-sysctl --save=99-zz609 --inline "vm.swappiness = 33"
assert_eq "$?" "0" "--save"
assert_eq "$(cat /proc/sys/vm/swappiness)" "33" "--save applies the settings too"
assert_eq "$(grep -v '^#' /run/sysctl.d/99-zz609.conf)" "vm/swappiness = 33" "the file saved"

echo 44 > /proc/sys/vm/swappiness
slinit-sysctl > /dev/null 2>&1
assert_eq "$(cat /proc/sys/vm/swappiness)" "33" "a later run applies the saved file"

slinit-sysctl --revert=99-zz609 --inline "vm.swappiness = 44"
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -e /run/sysctl.d/99-zz609.conf ]; then
    echo "FAIL: --revert left the file"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# The kernel gives printk back with tabs, and a hexadecimal number as a
# decimal one: the first is the value written, the second is not.
slinit-sysctl --verify --inline "kernel.printk = 3 3 1 6"
assert_eq "$?" "0" "--verify does not mind the tabs"
_out=$(slinit-sysctl --verify --inline "vm.swappiness = 0x10" 2>&1)
assert_eq "$?" "1" "--verify fails for a value that reads back as another"
assert_contains "$_out" 'reads "16"' "and says what it reads"
assert_eq "$(cat /proc/sys/vm/swappiness)" "44" "the value from before is back"

echo "$_printk" > /proc/sys/kernel/printk
echo "$_swap" > /proc/sys/vm/swappiness
test_summary
