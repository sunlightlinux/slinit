#!/bin/sh
# Test: the pins of --persist-intent are found where the boot itself
# brings their directory, as with a /var that is a file system of its own.
# A service of the boot puts the directory in place, as a mount would.

NEST_ROOT=/tmp/functional-latepins
NEST_SOCK="$NEST_ROOT/sock"
NEST_SVCS="$NEST_ROOT/svcs"

sl() {
    timeout 5 slinitctl --socket-path "$NEST_SOCK" "$@"
}

mkdir -p "$NEST_SVCS" "$NEST_ROOT/disk/intent"
echo pinned-stopped > "$NEST_ROOT/disk/intent/victim"
cat > "$NEST_SVCS/boot" <<'EOF2'
type = internal
depends-on: var
waits-for: victim
EOF2
cat > "$NEST_SVCS/var" <<EOF2
type = scripted
command = /bin/sh -c 'sleep 1; mv $NEST_ROOT/disk $NEST_ROOT/var'
EOF2
cat > "$NEST_SVCS/victim" <<'EOF2'
type = process
command = /bin/sh -c 'while :; do sleep 60; done'
restart = false
EOF2

setsid /sbin/slinit --user \
    --socket-path "$NEST_SOCK" \
    --services-dir "$NEST_SVCS" \
    --persist-intent "$NEST_ROOT/var/intent" \
    </dev/null >"$NEST_ROOT/log" 2>&1 &
NEST_PID=$!

_e=0
while [ "$_e" -lt 20 ]; do
    [ "$(sl status boot 2>/dev/null | awk '/State:/ {print $2}')" = "STARTED" ] && break
    sleep 1; _e=$((_e + 1))
done
assert_eq "$(sl status boot 2>/dev/null | awk '/State:/ {print $2}')" "STARTED" "the nested boot is over"

# The pin is replayed just after that. It keeps a stopped service down.
_e=0
_refused=no
while [ "$_e" -lt 10 ]; do
    sl stop victim >/dev/null 2>&1
    if ! sl start victim >/dev/null 2>&1; then
        _refused=yes
        break
    fi
    sleep 1; _e=$((_e + 1))
done
assert_eq "$_refused" "yes" "a start of the service pinned stopped is refused"
assert_eq "$(sl status victim 2>/dev/null | awk '/State:/ {print $2}')" "STOPPED" "it stays down"
[ "$_refused" = yes ] || cat "$NEST_ROOT/log"

kill "$NEST_PID" 2>/dev/null
rm -rf "$NEST_ROOT"
test_summary
