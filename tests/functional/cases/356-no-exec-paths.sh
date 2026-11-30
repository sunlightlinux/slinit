#!/bin/sh
# 356-no-exec-paths: systemd's NoExecPaths=/ExecPaths= (since 4.6.0).
# /srv/356 is no-exec for zz356, /srv/356/ok below it is an exec hole:
# the script in /srv/356 cannot be executed (126), the one in ok can,
# and outside the service both run as before (the host is untouched).
# zz356x nests the other way, no-exec under exec: the deeper no-exec path
# must stay no-exec although the exec path above it is applied after.

mkdir -p /srv/356/ok
printf '#!/bin/sh\nexit 0\n' > /srv/356/a.sh
printf '#!/bin/sh\nexit 0\n' > /srv/356/ok/b.sh
chmod 755 /srv/356/a.sh /srv/356/ok/b.sh
rm -f /run/356-result

cat > /etc/slinit.d/zz356 <<'SVC'
type = scripted
command = /bin/sh -c "/srv/356/a.sh; a=$$?; /srv/356/ok/b.sh; b=$$?; echo $$a $$b > /run/356-result"
no-exec-paths = /srv/356
exec-paths = /srv/356/ok
SVC
mkdir -p /srv/356x/no
printf '#!/bin/sh\nexit 0\n' > /srv/356x/no/c.sh
chmod 755 /srv/356x/no/c.sh
cat > /etc/slinit.d/zz356x <<'SVC'
type = scripted
command = /bin/sh -c "/srv/356x/no/c.sh; echo $$? > /run/356x-result"
exec-paths = /srv/356x
no-exec-paths = /srv/356x/no
SVC
slinitctl --system start zz356 > /dev/null 2>&1
slinitctl --system start zz356x > /dev/null 2>&1
sleep 1

_TESTS_RUN=$((_TESTS_RUN + 4))
r=$(cat /run/356x-result 2>/dev/null)
if [ "$r" = "126" ]; then
    echo "OK: a no-exec path below an exec path stays no-exec (126)"
else
    echo "FAIL: zz356x result '$r' (want 126)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
r=$(cat /run/356-result 2>/dev/null)
case "$r" in
    "126 0") echo "OK: no-exec path refused execution (126), the exec hole below it ran (0)" ;;
    *)       echo "FAIL: zz356 result '$r' (want '126 0'): $(slinitctl --system status zz356 2>&1 | tail -3)"
             _TESTS_FAILED=$((_TESTS_FAILED + 1)) ;;
esac

if /srv/356/a.sh; then
    echo "OK: the host still executes /srv/356/a.sh"
else
    echo "FAIL: the host lost exec on /srv/356"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

if slinitctl --system show zz356 2>/dev/null | grep -q '^NoExecPaths=/srv/356$'; then
    echo "OK: show reports NoExecPaths"
else
    echo "FAIL: show: $(slinitctl --system show zz356 2>&1 | grep -i exec)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system stop zz356 > /dev/null 2>&1
slinitctl --system stop zz356x > /dev/null 2>&1
rm -rf /etc/slinit.d/zz356 /etc/slinit.d/zz356x /srv/356 /srv/356x /run/356-result /run/356x-result
test_summary
