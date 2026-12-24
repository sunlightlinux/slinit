#!/bin/sh
# 610-journalctl-identifier-glob: slinit-journalctl -t and -T take shell
# patterns (since 4.24.0), here against PID 1's journal.

for t in zz610/one zz610/two zz610-other; do
    logger -t "$t" "message of $t"
done
_n=0
while [ $_n -lt 50 ] && ! slinit-journalctl -t zz610-other -o cat 2>/dev/null | grep "message of" > /dev/null; do
    sleep 0.1; _n=$((_n + 1))
done

# _msgs ARGS...: the identifiers found, sorted, on one line.
_msgs() { slinit-journalctl "$@" -o cat 2>&1 | sed -n 's/^message of //p' | sort | tr '\n' ' '; }
assert_eq "$(_msgs -t 'zz610*')" "zz610-other zz610/one zz610/two " "a wildcard takes the slash too"
assert_eq "$(_msgs -t 'zz610/???')" "zz610/one zz610/two " "question marks"
assert_eq "$(_msgs -t 'zz610*' -T '*/t*')" "zz610-other zz610/one " "-T leaves out what it matches"
assert_eq "$(_msgs -t zz610/one)" "zz610/one " "a plain name is itself"
assert_eq "$(_msgs -t 'zz61')" "" "and no prefix"

test_summary
