#!/bin/sh
# 360-detect-virt-cvm: systemd-detect-virt --cvm and ConditionSecurity=cvm
# (since 4.6.0). The test VM is plain QEMU, not a confidential guest:
# --cvm prints none with exit 1, --list-cvm prints systemd's table, and
# a service with condition-security = cvm is skipped while one with
# condition-security = !cvm runs.

rm -f /run/360-cvm /run/360-notcvm
cat > /etc/slinit.d/zz360cvm <<'SVC'
type = scripted
command = /bin/sh -c "touch /run/360-cvm"
condition-security = cvm
SVC
cat > /etc/slinit.d/zz360not <<'SVC'
type = scripted
command = /bin/sh -c "touch /run/360-notcvm"
condition-security = !cvm
SVC
slinitctl --system start zz360cvm > /dev/null 2>&1
slinitctl --system start zz360not > /dev/null 2>&1
sleep 1

_TESTS_RUN=$((_TESTS_RUN + 4))
out=$(slinit-detect-virt --cvm 2>&1); rc=$?
if [ "$out" = none ] && [ $rc -eq 1 ]; then
    echo "OK: --cvm says none (exit 1) on a plain QEMU guest"
else
    echo "FAIL: --cvm printed '$out' rc $rc"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
list=$(slinit-detect-virt --list-cvm | tr '\n' ' ')
if [ "$list" = "none sev sev-es sev-snp tdx protvirt cca " ]; then
    echo "OK: --list-cvm prints systemd's table"
else
    echo "FAIL: --list-cvm: '$list'"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ ! -e /run/360-cvm ]; then
    echo "OK: condition-security = cvm skipped the service"
else
    echo "FAIL: the cvm service ran on a plain guest"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -e /run/360-notcvm ]; then
    echo "OK: condition-security = !cvm ran the service"
else
    echo "FAIL: the !cvm service did not run: $(slinitctl --system status zz360not 2>&1 | tail -3)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

for n in zz360cvm zz360not; do
    slinitctl --system stop $n > /dev/null 2>&1
    rm -f /etc/slinit.d/$n
done
rm -f /run/360-cvm /run/360-notcvm
test_summary
