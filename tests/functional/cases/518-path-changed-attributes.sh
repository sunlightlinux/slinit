#!/bin/sh
# Test: start-on-path-changed fires for a change of the metadata alone, as
# systemd's PathChanged= does (4.23.0): chmod of a file, and of an entry of
# a watched directory. Reading fires nothing.

mkdir -p /run/t518.d
echo a > /run/t518.f
echo a > /run/t518.d/entry
for n in f d; do
	printf '%s\n' 'type = process' "command = /bin/sh -c \"echo run >> /run/t518.$n.runs; exec sleep 600\"" \
		'manual = yes' "start-on-path-changed = /run/t518.$n" > /etc/slinit.d/test-518$n
	slinitctl --system status test-518$n >/dev/null 2>&1
done
cat /run/t518.f /run/t518.d/entry >/dev/null
ls /run/t518.d >/dev/null
sleep 1
assert_service_state test-518f "STOPPED" "reading the file starts nothing"
assert_service_state test-518d "STOPPED" "reading the directory starts nothing"
chmod 600 /run/t518.f
chmod 600 /run/t518.d/entry
wait_for_service test-518f STARTED 10
assert_service_state test-518f "STARTED" "chmod of the file starts its service"
wait_for_service test-518d STARTED 10
assert_service_state test-518d "STARTED" "chmod of an entry starts the directory's service"

slinitctl --system stop test-518f >/dev/null 2>&1
slinitctl --system stop test-518d >/dev/null 2>&1
rm -rf /etc/slinit.d/test-518f /etc/slinit.d/test-518d /run/t518.*

test_summary
