#!/bin/sh
# Test: slinitctl list-paths (4.14.0).
#
# test-382 has start-on-path-exists on /run/test-382.ready and
# test-382d start-on-directory-not-empty on /run/test-382.d. list-paths
# prints each watch by path, with systemd's condition name, the service
# and its state; once the path exists the service is STARTED there.

rm -rf /run/test-382.ready /run/test-382.d
mkdir /run/test-382.d
cat > /etc/slinit.d/test-382 <<'SVC'
type = process
command = /bin/sleep 1000
start-on-path-exists = /run/test-382.ready
manual = yes
SVC
cat > /etc/slinit.d/test-382d <<'SVC'
type = process
command = /bin/sleep 1000
start-on-directory-not-empty = /run/test-382.d
manual = yes
SVC
slinitctl --system status test-382 >/dev/null 2>&1
slinitctl --system status test-382d >/dev/null 2>&1

# row PATH: list-paths' row for PATH, its fields joined by single spaces.
row() {
    timeout 10 slinitctl --system list-paths 2>&1 | awk -v p="$1" '$1 == p {$1=$1; print}'
}

out=$(timeout 10 slinitctl --system list-paths 2>&1); rc=$?
assert_eq "$rc" "0" "list-paths exits 0"
assert_contains "$out" "PATH" "a header"
assert_eq "$(row /run/test-382.ready)" "/run/test-382.ready PathExists test-382 stopped" \
    "the start-on-path-exists watch, PathExists, stopped"
assert_eq "$(row /run/test-382.d)" "/run/test-382.d DirectoryNotEmpty test-382d stopped" \
    "the start-on-directory-not-empty watch, DirectoryNotEmpty"

touch /run/test-382.ready
wait_for_service test-382 "STARTED" 10
assert_eq "$(row /run/test-382.ready)" "/run/test-382.ready PathExists test-382 started" \
    "once the path exists the row shows the service started"

slinitctl --system stop test-382 >/dev/null 2>&1
slinitctl --system unload test-382 >/dev/null 2>&1
slinitctl --system unload test-382d >/dev/null 2>&1
rm -f /etc/slinit.d/test-382 /etc/slinit.d/test-382d /run/test-382.ready
rm -rf /run/test-382.d
test_summary
