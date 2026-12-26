#!/bin/sh
# 453-systemd-unit-edges — slinit-systemd-convert on units that are odd in
# the way they are written or that slinit cannot confine (4.22.0).
#
#   - a unit with \r between its lines (read_line ends a line at \n, \r and
#     \0) is read: it was one long line, and converted to a service without
#     a command and without a word;
#   - an empty Sockets= and an empty Wants= name nothing away (systemd's
#     dependencies cannot be reset), and a name in Sockets= that is no
#     socket unit costs only itself;
#   - RuntimeDirectory=./a///./b/. is a/b, as path_simplify makes it: the
#     converted file was refused by the loader;
#   - a system call filter slinit cannot read (uname:EWHAT), and
#     RootDirectory= beside Type=oneshot, refuse the unit at conversion
#     instead of leaving a file that does not load;
#   - SystemCallArchitectures=native s390x keeps native and says s390x is
#     left out, and one with only s390x refuses the unit;
#   - %z, which systemd has no specifier for, is not said to be one slinit
#     lacks.

WORK=/tmp/sue453
rm -rf "$WORK"
mkdir -p "$WORK"

printf '[Unit]\rDescription=cr lines\r[Service]\rExecStart=/bin/true \\\r  --x\rRestart=always\r' > "$WORK/cr.service"
_out=$(slinit-systemd-convert "$WORK/cr.service" 2>/dev/null)
assert_contains "$_out" "command = /bin/true --x" "CR line ends: the continued ExecStart= is read"
assert_contains "$_out" "restart = yes" "CR line ends: Restart=always is read"
assert_contains "$_out" "description = cr lines" "CR line ends: Description= is read"

mkdir -p "$WORK/u"
printf '[Socket]\nListenStream=/run/sue453-other\n' > "$WORK/u/other.socket"
printf '[Socket]\nService=sk.service\nListenStream=/run/sue453-extra\n' > "$WORK/u/sk-extra.socket"
printf '[Unit]\nWants=sk-extra.socket\nWants=\n[Service]\nExecStart=/bin/true\nSockets=bad.service other.socket\nSockets=\n' > "$WORK/u/sk.service"
_out=$(slinit-systemd-convert -unit-dir "$WORK/u" "$WORK/u/sk.service" 2>/dev/null)
assert_contains "$_out" "/run/sue453-other" "Sockets= survives an empty Sockets= and a bad name before it"
assert_contains "$_out" "/run/sue453-extra" "a socket pulled in by Wants= stays after an empty Wants="

printf '[Service]\nExecStart=/bin/true\nRuntimeDirectory=./a///./b/.\n' > "$WORK/rd.service"
_out=$(slinit-systemd-convert "$WORK/rd.service" 2>/dev/null)
assert_contains "$_out" "runtime-directory = a/b" "RuntimeDirectory=./a///./b/. is a/b"

printf '[Service]\nExecStart=/bin/true\nSystemCallFilter=~uname:EWHAT\n' > "$WORK/sc.service"
_err=$(slinit-systemd-convert "$WORK/sc.service" 2>&1 >/dev/null)
assert_contains "$_err" "SystemCallFilter" "an errno that does not exist refuses the unit"

printf '[Service]\nType=oneshot\nExecStart=/bin/true\nRootDirectory=/srv/jail\n' > "$WORK/ch.service"
_err=$(slinit-systemd-convert "$WORK/ch.service" 2>&1 >/dev/null)
assert_contains "$_err" "RootDirectory=/srv/jail" "RootDirectory= with Type=oneshot refuses the unit"

printf '[Service]\nExecStart=/bin/true\nSystemCallArchitectures=native s390x\n' > "$WORK/ar.service"
_out=$(slinit-systemd-convert "$WORK/ar.service" 2>/dev/null)
assert_contains "$_out" "system-call-architectures = native" "SystemCallArchitectures= keeps the architecture slinit filters"
assert_not_contains "$_out" "s390x" "SystemCallArchitectures= leaves s390x out"
printf '[Service]\nExecStart=/bin/true\nSystemCallArchitectures=s390x\n' > "$WORK/ar2.service"
_err=$(slinit-systemd-convert "$WORK/ar2.service" 2>&1 >/dev/null)
assert_contains "$_err" "SystemCallArchitectures=s390x" "SystemCallArchitectures= with none known refuses the unit"

printf '[Service]\nExecStart=/bin/echo %%z\n' > "$WORK/sp.service"
_err=$(slinit-systemd-convert -verbose "$WORK/sp.service" 2>&1 >/dev/null)
assert_contains "$_err" "no specifier of systemd" "an unknown specifier is not blamed on slinit"
assert_not_contains "$_err" "slinit has no equivalent" "an unknown specifier is not blamed on slinit (2)"

rm -rf "$WORK"
test_summary
