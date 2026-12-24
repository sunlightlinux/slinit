#!/bin/sh
# 608-socket-modes: each listener has its own mode, owner and directory mode
# (since 4.24.0; before, the first socket unit's were for all of them, and
# test-608-admin.socket's SocketMode=0600 was opened with 0666).

slinitctl --system start test-608 >/dev/null 2>&1
wait_for_service test-608 "STARTED" 10
assert_service_state test-608 "STARTED" "the service of two socket units started"
sleep 1
assert_eq "$(cat /run/test-608.fds 2>/dev/null)" "2 test-608.socket:test-608-admin.socket" "both sockets were handed over, in order"
assert_eq "$(stat -c '%a %u:%g' /run/test-608/public.sock 2>/dev/null)" "666 0:0" "the unit without SocketMode= has systemd's default"
assert_eq "$(stat -c '%a %u:%g' /run/test-608-admin/admin.sock 2>/dev/null)" "600 0:1" "the other has its own mode and group"
assert_eq "$(stat -c %a /run/test-608 2>/dev/null)" "755" "the first one's directory"
assert_eq "$(stat -c %a /run/test-608-admin 2>/dev/null)" "700" "the second one's DirectoryMode="
assert_contains "$(slinitctl --system show test-608 2>/dev/null)" "SocketMode=0666 0600" "show has them in order"
slinitctl --system stop test-608 >/dev/null 2>&1

# The native form, and a reload while the sockets are open.
f=/etc/slinit.d/test-608n
native() {
	cat > "$f" <<END
type = process
command = /bin/sleep 1000
socket-listen = /run/608n-a.sock
socket-listen += fifo:/run/608n-b
socket-permissions = $1
socket-permissions += $2
END
}
native 0660 0620
slinitctl --system start test-608n >/dev/null 2>&1
wait_for_service test-608n "STARTED" 10
assert_eq "$(stat -c %a /run/608n-a.sock /run/608n-b 2>/dev/null | tr '\n' ' ')" "660 620 " "socket-permissions with += is one per listener"
native 0600 0620
slinitctl --system reload test-608n >/dev/null 2>&1
assert_eq "$(stat -c %a /run/608n-a.sock 2>/dev/null)" "660" "an open socket keeps its mode over a reload"
slinitctl --system restart test-608n >/dev/null 2>&1
wait_for_service test-608n "STARTED" 10
assert_eq "$(stat -c %a /run/608n-a.sock 2>/dev/null)" "660" "and over a restart, which leaves it open"
slinitctl --system stop test-608n >/dev/null 2>&1
wait_for_service test-608n "STOPPED" 10
slinitctl --system start test-608n >/dev/null 2>&1
wait_for_service test-608n "STARTED" 10
assert_eq "$(stat -c %a /run/608n-a.sock 2>/dev/null)" "600" "the next one has the new mode"
slinitctl --system stop test-608n >/dev/null 2>&1

# One value too few for the listeners does not load.
printf 'socket-listen += /run/608n-c.sock\n' >> "$f"
assert_exit_code "slinit-check -d /etc/slinit.d test-608n" 1 "two modes for three listeners are refused"
rm -f "$f"

test_summary
