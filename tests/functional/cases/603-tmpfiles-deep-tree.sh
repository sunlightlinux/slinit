#!/bin/sh
# 603-tmpfiles-deep-tree: Z on a tree with more levels than a path can have
# (since 4.24.0; before, slinit-tmpfiles went down as far as the tree did,
# with a descriptor and the whole path for each level). The line fails, says
# why, and what is beside the deep directory still gets its mode. An x glob
# keeps what it names from --clean, one with another number of components
# does not.

T=/tmp/603
mkdir -p "$T/t" "$T/c/keepme" "$T/c/other"
echo x > "$T/t/z"
chmod 600 "$T/t/z"
part=a
for i in 1 2 3 4 5 6 7 8 9; do part=$part/$part; done # 512 levels
# From the bottom up: no command here can name a path that long.
mkdir -p "$T/tree"
for i in 1 2 3 4 5; do
    mkdir -p "$T/new/$part" && mv "$T/tree" "$T/new/$part/a" && mv "$T/new" "$T/tree"
done
mv "$T/tree" "$T/t/a"

out=$(slinit-tmpfiles --inline --create "Z $T/t 0755 0 0 -" 2>&1); rc=$?
assert_eq "$rc" "1" "a tree without end fails the line"
assert_contains "$out" "nested too deep" "and it says why"
assert_eq "$(stat -c %a "$T/t/z")" "755" "the file beside it has the mode"
assert_eq "$(stat -c %a "$T/t/$part")" "755" "and so has what is not too deep"

for f in keepme/f other/f; do
    echo x > "$T/c/$f"
    touch -m -t 202001010000 "$T/c/$f"
done
out=$(slinit-tmpfiles --inline --clean "e $T/c - - - mM:1d
x $T/*/keep*
x $T/*/*/f/none*" 2>&1); rc=$?
assert_eq "$rc" "0" "clean runs"
[ -e "$T/c/keepme/f" ] && k=kept || k=gone
[ -e "$T/c/other/f" ] && o=kept || o=gone
assert_eq "$k $o" "kept gone" "the glob keeps what it names, and only that"

test_summary
