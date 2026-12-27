#!/bin/sh
# 697-list-sorted-tree: list prints by name, and list --tree draws the
# services as trees.
# zz697top waits for zz697Mid and depends on zz697leaf; zz697Mid depends
# on zz697leaf too and is ordered after zz697late (ordering only).

cat > /etc/slinit.d/zz697leaf <<'SVC'
type = process
command = /bin/sleep 1000
SVC
cat > /etc/slinit.d/zz697Mid <<'SVC'
type = internal
depends-on: zz697leaf
after: zz697late
SVC
cat > /etc/slinit.d/zz697late <<'SVC'
type = internal
SVC
cat > /etc/slinit.d/zz697sub <<'SVC'
type = internal
SVC
cat > /etc/slinit.d/zz697top <<'SVC'
type = internal
waits-for: zz697Mid
depends-on: zz697leaf
depends-on: zz697sub
SVC
slinitctl --system start zz697late > /dev/null 2>&1
slinitctl --system start zz697top > /dev/null 2>&1
wait_for_service zz697top STARTED 10

_TESTS_RUN=$((_TESTS_RUN + 5))

# The whole list, names only: the same twice, and in order without case.
# A line is "[" and eight characters of state, "] ", then the name.
names() { NO_COLOR=1 slinitctl --system list 2>&1 | cut -c12- | sed 's/ (.*//'; }
first=$(names)
second=$(names)
if [ -n "$first" ] && [ "$first" = "$second" ]; then
    echo "OK: list prints the same order twice"
else
    echo "FAIL: two lists differ:"
    echo "$first"; echo "--"; echo "$second"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi
sorted=$(echo "$first" | awk '{ print tolower($0) "\t" $0 }' | LC_ALL=C sort | cut -f2)
if [ "$first" = "$sorted" ]; then
    echo "OK: list is by name, letters without their case"
else
    echo "FAIL: list is not in order:"
    echo "$first"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# The tree below top: Mid between leaf and sub, leaf in full once, the
# after: edge left out.
out=$(NO_COLOR=1 slinitctl --system list --tree zz697top 2>&1 | sed 's/ (pid: [0-9]*)//')
want="[[+]     ] zz697top
[{+}     ] ├─zz697leaf
[{+}     ] ├─zz697Mid
[{+}     ] │ └─zz697leaf
[{+}     ] └─zz697sub"
if [ "$out" = "$want" ]; then
    echo "OK: list --tree draws what top depends on, by name"
else
    echo "FAIL: list --tree zz697top:"
    echo "$out"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# The whole tree: top and late are roots (nothing depends on them), Mid
# and leaf are not.
all=$(NO_COLOR=1 slinitctl --system list --tree 2>&1)
roots=$(echo "$all" | cut -c12-)
if echo "$roots" | grep -q '^zz697top$' && echo "$roots" | grep -q '^zz697late$' &&
   ! echo "$roots" | grep -q '^zz697Mid$' && ! echo "$roots" | grep -q '^zz697leaf'; then
    echo "OK: the trees start at the services nothing depends on"
else
    echo "FAIL: roots of list --tree:"
    echo "$all"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

slinitctl --system list --tree --failed > /dev/null 2> /tmp/697.err
rc=$?
if [ "$rc" = 2 ] && grep -q 'takes patterns only' /tmp/697.err; then
    echo "OK: --tree with --failed is a usage error"
else
    echo "FAIL: list --tree --failed: rc=$rc: $(cat /tmp/697.err)"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

for n in top Mid late sub leaf; do
    slinitctl --system stop zz697$n > /dev/null 2>&1
done
for n in top Mid late sub leaf; do
    rm -f /etc/slinit.d/zz697$n
done
rm -f /tmp/697.err
test_summary
