#!/bin/sh
# 353-tmpfiles-modifiers: slinit-tmpfiles as root (since 4.6.0).
# - type modifiers after the letter (L+, d-, z-, r!) apply; before 4.6.0
#   each such line failed as an unsupported type;
# - a d line without mode/owner leaves an existing directory's owner and
#   mode (it used to chown it to root and chmod it to 0755 every run);
# - one bad line does not drop the rest of its file;
# - slinit-sysusers plans a u! user once (dry run: no shadow-utils here).

T=/tmp/353
rm -rf "$T"
mkdir -p "$T/conf" "$T/svc" "$T/sysusers"
chown 65534:65534 "$T/svc"
chmod 0700 "$T/svc"
ln -s /nowhere "$T/link"

cat > "$T/conf/t.conf" <<CONF
d- $T/made 0750 - - -
L+ $T/link - - - - /etc/hostname
d $T/svc
z- $T/missing 0600
d? $T/bad
r! $T/gone
d $T/after 0700 - - -
c! $T/dev/null2 0666 - - - 1:3
p $T/fifo 0600 - - -
k $T/capfile - - - - cap_net_raw+ep
CONF
touch "$T/gone"
: > "$T/capfile"

out=$(slinit-tmpfiles --dirs="$T/conf" 2>&1); rc=$?

_TESTS_RUN=$((_TESTS_RUN + 6))
if [ -d "$T/made" ] && [ "$(stat -c %a "$T/made")" = 750 ]; then
    echo "OK: d- created the directory"
else
    echo "FAIL: d- line: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ "$(readlink "$T/link")" = /etc/hostname ]; then
    echo "OK: L+ replaced the old symlink"
else
    echo "FAIL: L+ left $(readlink "$T/link")"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ "$(stat -c '%u %a' "$T/svc")" = "65534 700" ]; then
    echo "OK: d without mode/owner left the existing directory's owner and mode"
else
    echo "FAIL: existing directory is now $(stat -c '%u %a' "$T/svc")"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ ! -e "$T/gone" ]; then
    echo "OK: r! removed the file"
else
    echo "FAIL: r! line not applied"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -d "$T/after" ]; then
    echo "OK: the line after a bad one still applied"
else
    echo "FAIL: the line after a bad one was dropped: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
_TESTS_RUN=$((_TESTS_RUN + 2))
if [ -c "$T/dev/null2" ] && [ "$(stat -c '%t:%T %a' "$T/dev/null2")" = "1:3 666" ]; then
    echo "OK: c! made the character device (and its parent)"
else
    echo "FAIL: c! line: $(stat -c '%F %t:%T %a' "$T/dev/null2" 2>&1)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -p "$T/fifo" ]; then
    echo "OK: p made the FIFO"
else
    echo "FAIL: p line"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
_TESTS_RUN=$((_TESTS_RUN + 1))
if echo "$out" | grep "capfile" | grep -cv "skipped" > /dev/null; then
    echo "FAIL: k line: $(echo "$out" | grep capfile)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
else
    echo "OK: k set file capabilities (or the file system took none: $(echo "$out" | grep -c capfile) message)"
fi
# One bad line (d?) is a failure: exit 1, and z- on a missing path is not.
if [ $rc -eq 1 ] && echo "$out" | grep -c "1 failed" > /dev/null; then
    echo "OK: exactly the bad line counted as a failure (rc 1)"
else
    echo "FAIL: rc=$rc, output: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

cat > "$T/sysusers/u.conf" <<'CONF'
u! zz353 - "locked user"
m zz353 zz353grp
CONF
sout=$(slinit-sysusers --dirs="$T/sysusers" --dry-run 2>&1)
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ "$(echo "$sout" | grep -c '^would u zz353$')" = 1 ] && ! echo "$sout" | grep -c 'u!' > /dev/null; then
    echo "OK: u! is planned once, as a user"
else
    echo "FAIL: sysusers plan: $sout"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

rm -rf "$T"
test_summary
