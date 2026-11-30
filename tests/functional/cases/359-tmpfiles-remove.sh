#!/bin/sh
# 359-tmpfiles-remove: slinit-tmpfiles --remove as root (since 4.6.0;
# before, --remove was refused with exit 2).
# - --remove alone empties a D directory (keeping the directory, its
#   owner and mode), removes R and r paths, and creates nothing;
# - what systemd's cleanup keeps stays: a path an x line names, a file
#   with the sticky bit, and a filesystem mounted inside (not entered);
# - a ! line needs --boot;
# - --create --remove empties first, then creates.

T=/tmp/359
umount "$T/D/mnt" 2>/dev/null
rm -rf "$T"
mkdir -p "$T/conf" "$T/D/sub/deep" "$T/D/keep" "$T/D/mnt" "$T/R/x" "$T/src"
echo data > "$T/src/precious"
echo x > "$T/D/junk"
echo x > "$T/D/sub/deep/f"
echo x > "$T/D/keep/k"
echo x > "$T/D/sticky"
chmod 1644 "$T/D/sticky"
echo x > "$T/r1"
echo x > "$T/bootonly"
chown 65534:65534 "$T/D"
chmod 0750 "$T/D"
mount -t tmpfs tmpfs "$T/D/mnt" && echo x > "$T/D/mnt/inside"

cat > "$T/conf/t.conf" <<CONF
D $T/D 0755 root root -
x $T/D/keep
R $T/R
r $T/r1
r! $T/bootonly
d $T/new 0700 - - -
CONF

out=$(slinit-tmpfiles --dirs="$T/conf" --remove 2>&1); rc=$?

_TESTS_RUN=$((_TESTS_RUN + 7))
left=$(cd "$T/D" && ls -A | sort | tr '\n' ' ')
if [ "$left" = "keep mnt sticky " ]; then
    echo "OK: D emptied, keeping the x path, the sticky file and the mount point"
else
    echo "FAIL: left in D: '$left' (rc $rc: $out)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ "$(stat -c '%u %a' "$T/D")" = "65534 750" ]; then
    echo "OK: --remove left the D directory's owner and mode"
else
    echo "FAIL: D directory is now $(stat -c '%u %a' "$T/D")"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -f "$T/D/keep/k" ] && [ -f "$T/D/mnt/inside" ]; then
    echo "OK: what is below the x path and inside the mount was not touched"
else
    echo "FAIL: keep/k or mnt/inside went"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ ! -e "$T/R" ] && [ ! -e "$T/r1" ]; then
    echo "OK: R and r removed"
else
    echo "FAIL: R or r left: $(ls -d "$T/R" "$T/r1" 2>&1)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -e "$T/bootonly" ] && [ ! -e "$T/new" ]; then
    echo "OK: the ! line waited for --boot, and nothing was created"
else
    echo "FAIL: bootonly gone or new created"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ $rc -eq 0 ]; then
    echo "OK: --remove exit status 0"
else
    echo "FAIL: --remove rc $rc: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

echo x > "$T/D/again"
out=$(slinit-tmpfiles --dirs="$T/conf" --create --remove --boot 2>&1); rc=$?
if [ $rc -eq 0 ] && [ ! -e "$T/D/again" ] && [ ! -e "$T/bootonly" ] && [ -d "$T/new" ] \
    && [ "$(stat -c '%u %a' "$T/D")" = "0 755" ]; then
    echo "OK: --create --remove --boot emptied, removed the ! path, then created and adjusted"
else
    echo "FAIL: --create --remove --boot rc $rc: $out; D $(stat -c '%u %a' "$T/D"), $(ls -A "$T/D" | tr '\n' ' ')"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

umount "$T/D/mnt" 2>/dev/null
rm -rf "$T"
test_summary
