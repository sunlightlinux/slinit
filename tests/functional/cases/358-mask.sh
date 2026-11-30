#!/bin/sh
# 358-mask: systemctl's mask/unmask (since 4.6.0). zz358 is described in
# /lib/slinit.d; slinitctl mask links /etc/slinit.d/zz358 to /dev/null,
# which the loader finds first: the start is refused and nothing runs,
# is-enabled says masked. unmask removes the link and the start works.

mkdir -p /lib/slinit.d
cat > /lib/slinit.d/zz358 <<'SVC'
type = process
command = /bin/sh -c "touch /run/358-ran; exec sleep 1000"
SVC
rm -f /run/358-ran /etc/slinit.d/zz358

_TESTS_RUN=$((_TESTS_RUN + 4))
slinitctl --system mask zz358 > /dev/null 2>&1
if [ -L /etc/slinit.d/zz358 ] && [ "$(slinitctl --system is-enabled zz358 2>/dev/null)" = "masked" ]; then
    echo "OK: mask links the service to /dev/null and is-enabled says masked"
else
    echo "FAIL: mask: link=$(readlink /etc/slinit.d/zz358) is-enabled=$(slinitctl --system is-enabled zz358 2>&1)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

out=$(slinitctl --system start zz358 2>&1); rc=$?
sleep 1
if [ $rc -ne 0 ] && [ ! -e /run/358-ran ]; then
    echo "OK: a masked service is refused ($out)"
else
    echo "FAIL: masked zz358 started: rc=$rc ran=$( [ -e /run/358-ran ] && echo yes) out=$out"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system unmask zz358 > /dev/null 2>&1
if [ ! -e /etc/slinit.d/zz358 ] && [ -f /lib/slinit.d/zz358 ]; then
    echo "OK: unmask removes the link and leaves the description"
else
    echo "FAIL: unmask: $(ls -l /etc/slinit.d/zz358 /lib/slinit.d/zz358 2>&1)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system start zz358 > /dev/null 2>&1
wait_for_service zz358 STARTED 10
if [ -e /run/358-ran ]; then
    echo "OK: the unmasked service starts"
else
    echo "FAIL: zz358 did not start after unmask: $(slinitctl --system status zz358 2>&1 | tail -3)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system stop zz358 > /dev/null 2>&1
rm -f /lib/slinit.d/zz358 /etc/slinit.d/zz358 /run/358-ran
test_summary
