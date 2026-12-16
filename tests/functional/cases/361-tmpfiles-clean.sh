#!/bin/sh
# 361-tmpfiles-clean: slinit-tmpfiles --clean as root (since 4.6.0; before,
# --clean was refused with exit 2). The line ages by mtime only (m:), as
# a test cannot set a file's ctime or btime back:
# - what was last written before the Age goes, what is newer stays;
# - an old directory goes once emptied, a new one stays;
# - ~ keeps the first level; an x path stays however old;
# - the directory itself stays, its mtime put back;
# - of two d lines for one path only the first counts, as systemd ignores
#   the duplicate: a shorter Age on the second does not clean;
# - a link root owns is not followed, by a glob or a literal path, and a C
#   line without its source cleans nothing (both since 4.21.0).

T=/tmp/361
rm -rf "$T"
mkdir -p "$T/conf" "$T/c/olddir" "$T/c/newdir" "$T/c/keep" "$T/k/sub" "$T/dup" \
    "$T/data" "$T/srv" "$T/copy"
echo x > "$T/dup/f"
touch -m -t 202001010000 "$T/dup/f"
for f in data/f copy/f; do
    echo x > "$T/$f"
    touch -m -t 202001010000 "$T/$f"
done
ln -s "$T/data" "$T/srv/cur"
ln -s "$T/data" "$T/moved"
echo x > "$T/c/old"
echo x > "$T/c/new"
echo x > "$T/c/olddir/f"
echo x > "$T/c/newdir/f"
echo x > "$T/c/keep/f"
echo x > "$T/k/top"
echo x > "$T/k/sub/deep"
old=202001010000
for p in c/old c/olddir/f c/olddir c/newdir/f c/keep/f c/keep k/top k/sub/deep k/sub; do
    touch -m -t $old "$T/$p"
done
touch -m -t 202101010000 "$T/c" "$T/k"
before=$(stat -c %Y "$T/c")

cat > "$T/conf/t.conf" <<CONF
d $T/c 0755 - - mM:1d
x $T/c/keep
d $T/k 0755 - - ~mM:1d
d $T/dup 0755 - - mM:36500d
d $T/dup 0755 - - mM:1d
e $T/srv/* - - - mM:1d
d $T/moved 0755 - - mM:1d
C $T/copy - - - mM:1d $T/nosuch
CONF

# The dry run first: it lists what would go and removes nothing.
dry=$(slinit-tmpfiles --dirs="$T/conf" --clean --dry-run 2>&1)
dryleft=$(cd "$T/c" && find . | sort | tr '\n' ' ')

out=$(slinit-tmpfiles --dirs="$T/conf" --clean 2>&1); rc=$?

_TESTS_RUN=$((_TESTS_RUN + 9))
if [ -f "$T/dup/f" ]; then
    echo "OK: the second d line for a path was ignored (its shorter Age did not clean)"
else
    echo "FAIL: the duplicate line's 1d Age cleaned $T/dup"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -f "$T/data/f" ] && echo "$out" | grep -q "$T/srv/cur: a symbolic link" \
    && echo "$out" | grep -q "$T/moved: a symbolic link"; then
    echo "OK: root's links were not followed, and named"
else
    echo "FAIL: links: $(ls "$T/data") ($out)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -f "$T/copy/f" ]; then
    echo "OK: a C line without its source cleaned nothing"
else
    echo "FAIL: the C line cleaned $T/copy"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
left=$(cd "$T/c" && find . | sort | tr '\n' ' ')
if [ "$left" = ". ./keep ./keep/f ./new ./newdir " ]; then
    echo "OK: the old file and old directory went, the new ones and the x path stayed"
else
    echo "FAIL: left in c: '$left' (rc $rc: $out)"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ "$(stat -c %Y "$T/c")" = "$before" ]; then
    echo "OK: the directory's mtime was put back"
else
    echo "FAIL: c's mtime $(stat -c %Y "$T/c"), was $before"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ -f "$T/k/top" ] && [ -d "$T/k/sub" ] && [ ! -e "$T/k/sub/deep" ]; then
    echo "OK: ~ kept the first level and cleaned below it"
else
    echo "FAIL: ~: $(cd "$T/k" && find . | sort | tr '\n' ' ')"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
if [ $rc -eq 0 ]; then
    echo "OK: --clean exit status 0"
else
    echo "FAIL: --clean rc $rc: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
case "$dry" in
    *"would remove $T/c/old"*"would remove directory $T/c/olddir"*)
        if [ "$dryleft" = ". ./keep ./keep/f ./new ./newdir ./newdir/f ./old ./olddir ./olddir/f " ]; then
            echo "OK: --dry-run listed what would go and removed nothing"
        else
            echo "FAIL: --dry-run removed something: '$dryleft'"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
        fi ;;
    *) echo "FAIL: --dry-run: $dry"; _TESTS_FAILED=$((_TESTS_FAILED + 1)) ;;
esac
out=$(slinit-tmpfiles --dirs="$T/conf" --boot 2>&1); rc=$?
if [ $rc -eq 2 ]; then
    echo "OK: --boot alone is refused"
else
    echo "FAIL: --boot alone rc $rc: $out"; _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

rm -rf "$T"
test_summary
