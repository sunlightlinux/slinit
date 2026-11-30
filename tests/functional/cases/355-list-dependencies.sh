#!/bin/sh
# 355-list-dependencies: systemctl's dependency tree (since 4.6.0).
# zz355top waits for zz355mid, which depends on zz355leaf, and is ordered
# after zz355late (ordering only). The tree shows mid and leaf with their
# state marks and leaves late out; --reverse from leaf climbs to top.

cat > /etc/slinit.d/zz355leaf <<'SVC'
type = process
command = /bin/sleep 1000
SVC
cat > /etc/slinit.d/zz355mid <<'SVC'
type = internal
depends-on: zz355leaf
SVC
cat > /etc/slinit.d/zz355late <<'SVC'
type = internal
SVC
cat > /etc/slinit.d/zz355top <<'SVC'
type = internal
waits-for: zz355mid
after: zz355late
SVC
slinitctl --system start zz355top > /dev/null 2>&1
wait_for_service zz355top STARTED 10

_TESTS_RUN=$((_TESTS_RUN + 3))
out=$(NO_COLOR=1 slinitctl --system list-dependencies zz355top 2>&1)
want="zz355top
● └─zz355mid
●   └─zz355leaf"
if [ "$out" = "$want" ]; then
    echo "OK: the tree shows what top needs, started, without the after: edge"
else
    echo "FAIL: list-dependencies zz355top:"
    echo "$out"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system stop zz355leaf > /dev/null 2>&1
sleep 1
out=$(NO_COLOR=1 slinitctl --system list-dependencies zz355mid 2>&1)
case "$out" in
    *"○ └─zz355leaf"*|*"× └─zz355leaf"*)
        echo "OK: a stopped dependency is marked as not running" ;;
    *)
        echo "FAIL: after stopping leaf:"
        echo "$out"
        _TESTS_FAILED=$((_TESTS_FAILED + 1)) ;;
esac

out=$(NO_COLOR=1 slinitctl --system list-dependencies --reverse zz355leaf 2>&1)
case "$out" in
    *"zz355mid"*"zz355top"*)
        echo "OK: --reverse climbs from leaf to top" ;;
    *)
        echo "FAIL: list-dependencies --reverse zz355leaf:"
        echo "$out"
        _TESTS_FAILED=$((_TESTS_FAILED + 1)) ;;
esac

for n in top mid late leaf; do
    slinitctl --system stop zz355$n > /dev/null 2>&1
done
for n in top mid late leaf; do
    rm -f /etc/slinit.d/zz355$n
done
test_summary
