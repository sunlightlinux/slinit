#!/bin/sh
# 358-mask: systemctl's mask/unmask (since 4.6.0). zz358 is described in
# /lib/slinit.d; slinitctl mask links /etc/slinit.d/zz358 to /dev/null,
# which the loader finds first: the start is refused and nothing runs,
# is-enabled says masked. unmask removes the link and the start works.
# zz358w names zz358 in an inline waits-for and still starts while it is
# masked (the edge is left out). A service loaded before its mask is
# refused once reload-all has seen the mask.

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

cat > /etc/slinit.d/zz358w <<'SVC'
type = internal
waits-for = zz358
SVC
slinitctl --system start zz358w > /dev/null 2>&1
_TESTS_RUN=$((_TESTS_RUN + 2))
if [ "$(slinitctl --system status zz358w 2>/dev/null | awk '/State:/ { print $2 }')" = "STARTED" ]; then
    echo "OK: a service with waits-for on a masked one still loads and starts"
else
    echo "FAIL: zz358w: $(slinitctl --system start zz358w 2>&1)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
slinitctl --system stop zz358w > /dev/null 2>&1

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

# Loaded (and stopped) before the mask: reload-all applies it.
slinitctl --system stop zz358 > /dev/null 2>&1
rm -f /run/358-ran
slinitctl --system mask zz358 > /dev/null 2>&1
slinitctl --system reload-all > /dev/null 2>&1; rrc=$?
slinitctl --system start zz358 > /dev/null 2>&1
sleep 1
if [ $rrc -eq 0 ] && [ ! -e /run/358-ran ]; then
    echo "OK: reload-all applies a mask to a loaded, stopped service"
else
    echo "FAIL: after mask + reload-all: reload rc=$rrc ran=$( [ -e /run/358-ran ] && echo yes)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# Named by a loaded service (the edge keeps it loaded): an explicit start
# is refused all the same, read from the disk, with no reload.
slinitctl --system unmask zz358 > /dev/null 2>&1
cat > /etc/slinit.d/zz358d <<'SVC'
type = internal
waits-for = zz358
SVC
slinitctl --system start zz358d > /dev/null 2>&1
slinitctl --system stop zz358 > /dev/null 2>&1
rm -f /run/358-ran
slinitctl --system mask zz358 > /dev/null 2>&1
out=$(slinitctl --system start zz358 2>&1); rc=$?
sleep 1
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ $rc -ne 0 ] && [ ! -e /run/358-ran ]; then
    echo "OK: a masked service another one names is refused too ($out)"
else
    echo "FAIL: masked zz358 named by zz358d started: rc=$rc out=$out"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
slinitctl --system stop zz358d > /dev/null 2>&1

slinitctl --system stop zz358 > /dev/null 2>&1
rm -f /lib/slinit.d/zz358 /etc/slinit.d/zz358 /etc/slinit.d/zz358w /etc/slinit.d/zz358d /run/358-ran
test_summary
