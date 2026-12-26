#!/bin/sh
# Test: what a systemd unit's process gets, where slinit gave it something
# else than systemd without saying so, or failed the start (4.22.0). Found
# with systemd's own test-execute units.

mkdir -p /run/t468/bin /var/lib/t468 /var/lib/t468-other /root/t468
echo content >/root/t468/file
echo other >/root/t468/other
printf '#!/bin/sh\n{ echo "arg $1"; echo "run $RUNTIME_DIRECTORY"; sed -n "s/^Groups:[^0-9]*/groups /p" /proc/self/status; } >/run/t468/env.out\n' >/run/t468/bin/t468-probe
chmod 755 /run/t468/bin/t468-probe
for s in late binds env filter; do
    slinitctl --system start test-468-$s >/run/t468/$s.ctl 2>&1
done

assert_eq "$(cat /run/t468/late.out 2>&1)" "read-only" \
    "ReadOnlyPaths=-PATH protects a path that appeared after the unit was read"
assert_eq "$(cat /run/t468/binds.out 2>&1 | tr '\n' ' ')" "t468 content file rw ro kmsg " \
    "binds from below TemporaryFileSystem=, ProtectHome=tmpfs and PrivateDevices= show the host's"
assert_eq "$(cat /run/t468/env.out 2>&1 | sed 's/ *$//' | tr '\n' ';')" \
    "arg /var/lib/t468a/x:/var/lib/t468b;run /run/t468-rt;groups 4242;" \
    "a bare command is found in the service's PATH, with its directories and groups"
assert_contains "$(cat /run/t468/filter.out 2>&1)" "Illegal byte sequence" \
    "a filter that takes a call away with an errno of its own answers it with that errno"
assert_eq "$([ -d /run/t468/made ] && echo made)" "" "and does not let the call through"
[ -s /run/t468/binds.out ] || cat /run/t468/*.ctl

for s in late binds env maker; do
    slinitctl --system --force stop test-468-$s >/dev/null 2>&1
done
test_summary
