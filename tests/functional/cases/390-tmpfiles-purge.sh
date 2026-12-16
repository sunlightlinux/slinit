#!/bin/sh
# 390-tmpfiles-purge: slinit-tmpfiles --purge as root (since 4.21.0; before,
# $ was accepted and did nothing).
# - the path of a line marked $ goes, with what is in it, and only that;
# - what another line names stays, with its parents: an x path and a
#   nested d line; a nested line with a $ of its own goes first;
# - so do a file with the sticky bit and a filesystem mounted inside;
# - a line that conflicts with an earlier one for its path is ignored;
# - a line that does not parse (a relative path, an unclosed quote)
#   refuses the whole purge, and without a file named nothing runs;
# - --dry-run removes nothing;
# - --purge --create makes anew what it purged.

T=/tmp/390
umount "$T/p/mnt" 2>/dev/null
rm -rf "$T"
mkdir -p "$T/conf" "$T/p/state/keep" "$T/p/state/sub" "$T/p/nested" "$T/p/mnt" \
    "$T/all/deep/er" "$T/dup" "$T/plain" "$T/cwd/data" "$T/new" "$T/bad/keep"
for f in p/state/keep/db p/state/sub/log p/nested/n p/junk p/sticky \
    all/deep/er/f all/f dup/f plain/f cwd/data/f new/old bad/keep/f; do
    echo x > "$T/$f"
done
chmod 1644 "$T/p/sticky"
mount -t tmpfs tmpfs "$T/p/mnt" && echo x > "$T/p/mnt/inside"

cat > "$T/conf/a.conf" <<CONF
d\$ $T/p 0755 root root -
x $T/p/state/keep
d $T/p/nested 0700 - - -
d\$ $T/all 0755 - - -
d\$ $T/all/deep 0755 - - -
d $T/dup 0700 - - -
d $T/plain 0755 - - -
CONF
echo "d\$ $T/dup 0755 - - -" > "$T/conf/b.conf"
echo "d\$ data 0755 - - -" > "$T/conf/rel.conf"
printf '%s\n' "d\$ $T/bad" "x \"$T/bad/keep" > "$T/conf/bad.conf"
echo "d\$ $T/new 0750 - - -" > "$T/conf/new.conf"

_TESTS_RUN=$((_TESTS_RUN + 9))

before=$(cd "$T" && find . | sort)
out=$(slinit-tmpfiles --purge --dry-run "$T/conf/a.conf" "$T/conf/b.conf" 2>&1); rc=$?
if [ $rc -eq 0 ] && [ "$(cd "$T" && find . | sort)" = "$before" ] \
    && echo "$out" | grep -qx "would remove $T/p/state/sub/log" \
    && ! echo "$out" | grep -q "$T/p/state/keep"; then
    echo "OK: --dry-run lists what would go and removes nothing"
else
    echo "FAIL: --dry-run rc $rc: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

out=$(slinit-tmpfiles --purge "$T/conf/a.conf" "$T/conf/b.conf" 2>&1); rc=$?
left=$(cd "$T/p" && find . | sort | tr '\n' ' ')
if [ "$left" = ". ./mnt ./mnt/inside ./nested ./nested/n ./state ./state/keep ./state/keep/db ./sticky " ]; then
    echo "OK: below the purged directory only what others name, the sticky file and the mount stay"
else
    echo "FAIL: left below p: '$left' (rc $rc: $out)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ ! -e "$T/all" ]; then
    echo "OK: a nested \$ line went before its parent, which went too"
else
    echo "FAIL: left of all: $(find "$T/all")"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -f "$T/dup/f" ] && echo "$out" | grep -q "conflicts with an earlier d line"; then
    echo "OK: a \$ line that conflicts with an earlier line is ignored"
else
    echo "FAIL: dup purged or not reported: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ $rc -eq 0 ] && [ -f "$T/plain/f" ]; then
    echo "OK: a line without \$ is left alone, exit status 0"
else
    echo "FAIL: --purge rc $rc, plain: $(ls -A "$T/plain" 2>&1)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

out=$(cd "$T/cwd" && slinit-tmpfiles --purge "$T/conf/rel.conf" 2>&1); rc=$?
if [ $rc -eq 1 ] && [ -f "$T/cwd/data/f" ]; then
    echo "OK: a relative path fails its line"
else
    echo "FAIL: relative path rc $rc: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

out=$(slinit-tmpfiles --purge "$T/conf/bad.conf" 2>&1); rc=$?
if [ $rc -eq 1 ] && [ -f "$T/bad/keep/f" ] && echo "$out" | grep -q "not purging"; then
    echo "OK: a line that does not parse refuses the purge"
else
    echo "FAIL: bad line rc $rc: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

out=$(slinit-tmpfiles --dirs="$T/conf" --purge 2>&1); rc=$?
if [ $rc -eq 2 ] && [ -d "$T/new" ]; then
    echo "OK: --purge without a configuration file is refused"
else
    echo "FAIL: --purge alone rc $rc: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

out=$(slinit-tmpfiles --purge --create "$T/conf/new.conf" 2>&1); rc=$?
if [ $rc -eq 0 ] && [ ! -e "$T/new/old" ] && [ "$(stat -c '%u %a' "$T/new")" = "0 750" ]; then
    echo "OK: --purge --create purged, then created"
else
    echo "FAIL: --purge --create rc $rc: $out; $(ls -la "$T/new" 2>&1)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

umount "$T/p/mnt" 2>/dev/null
rm -rf "$T"
test_summary
